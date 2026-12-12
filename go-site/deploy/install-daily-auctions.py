#!/usr/bin/env python3
"""Deploy (or roll back) the bounded, resumable daily_auctions release.

Replaces wcingest only and applies migration 2042 only, by version and
checksum. Run under the data-refresh lock. The manifest pins every artifact
and the wcingest binary it expects to replace. Rollback restores the previous
binary and the job's daily cadence; the 2042 tables stay (additive, unread by
the old binary).
"""
import argparse
import hashlib
import json
import os
from pathlib import Path
import shutil
import socket
import subprocess
import time
import urllib.request

ROOT = Path(__file__).resolve().parent
PSQL = ['sudo', '-u', 'postgres', 'psql', '-XqAt', '-p', '5433', '-d', 'marketlens', '-v', 'ON_ERROR_STOP=1']
TARGET, UNIT, PORT = '/srv/wcstaging/wcingest', 'wcingest', 8093
START_FLOOR = 12 * 2**30
RESERVE = 128 * 2**20
MIGRATION = '2042_auction_house_cursor.sql'


def sha(path):
    return hashlib.sha256(Path(path).read_bytes()).hexdigest()


def sql(body):
    return subprocess.run(PSQL, input=body, text=True, capture_output=True, check=True).stdout.strip()


def free():
    st = os.statvfs('/var/lib/postgresql')
    return st.f_bavail * st.f_frsize


def quote(v):
    return "'" + v.replace("'", "''") + "'"


def install(src, target):
    nxt = target + '.next'
    shutil.copy2(src, nxt)
    shutil.chown(nxt, 'postgres', 'postgres')
    os.chmod(nxt, 0o755)
    os.replace(nxt, target)


def ready():
    for _ in range(40):
        try:
            with urllib.request.urlopen(f'http://127.0.0.1:{PORT}/metrics', timeout=2) as r:
                if r.status == 200:
                    return True
        except OSError:
            time.sleep(.5)
    return False


def main():
    ap = argparse.ArgumentParser()
    ap.add_argument('--rollback', action='store_true')
    args = ap.parse_args()
    m = json.loads((ROOT / 'manifest.json').read_text())
    for name, digest in m['files'].items():
        if sha(ROOT / name) != digest:
            raise SystemExit('artifact checksum mismatch: ' + name)
    backup = ROOT / 'wcingest.before'
    want = m['files']['wcingest'] if args.rollback else m['expected_live']['wcingest']
    if sha(TARGET) != want:
        raise SystemExit(f'{TARGET} is not the expected binary; refusing')
    if args.rollback and (not backup.exists() or sha(backup) != m['expected_live']['wcingest']):
        raise SystemExit('verified rollback binary missing')
    if not args.rollback and free() < START_FLOOR + RESERVE:
        raise SystemExit('start guard plus 128 MiB reserve unavailable')
    active = subprocess.run(['systemctl', 'is-active', '--quiet', UNIT]).returncode == 0
    owner = socket.gethostname() + ':' + subprocess.check_output(['systemctl', 'show', UNIT, '-p', 'MainPID', '--value'], text=True).strip()
    replaced = False
    try:
        subprocess.run(['systemctl', 'stop', UNIT], check=True)
        sql("BEGIN; SET LOCAL lock_timeout='500ms'; SET LOCAL statement_timeout='3500ms';"
            "UPDATE wc.job SET lease_owner=NULL,lease_until=NULL,next_run=least(next_run,now()) WHERE lease_owner=" + quote(owner) + ";"
            "UPDATE wc.feed_pending SET lease_owner=NULL,lease_until=NULL,claimed_version=NULL WHERE lease_owner=" + quote(owner) + ";COMMIT;")
        if args.rollback:
            sql("BEGIN; SET LOCAL lock_timeout='500ms'; SET LOCAL statement_timeout='3500ms';"
                "UPDATE wc.job SET every='1 day' WHERE name='daily_auctions' AND every IS DISTINCT FROM '1 day'::interval;COMMIT;")
            install(backup, TARGET)
        else:
            version, label = MIGRATION[:-4].split('_', 1)
            checksum = m['files'][MIGRATION]
            prev = sql('SELECT checksum FROM wc.schema_migrations WHERE version=' + version)
            if prev and prev != checksum:
                raise RuntimeError('installed ' + version + ' differs')
            if not prev:
                sql("BEGIN; SET LOCAL lock_timeout='500ms'; SET LOCAL statement_timeout='3500ms';"
                    "SELECT pg_advisory_xact_lock(hashtextextended('wc:migrate',0));" + (ROOT / MIGRATION).read_text() +
                    "\nINSERT INTO wc.schema_migrations(version,name,checksum) VALUES(" + version + ',' + quote(label) + ',' + quote(checksum) + ');COMMIT;')
            if not backup.exists():
                shutil.copy2(TARGET, backup)
            if sha(backup) != m['expected_live']['wcingest']:
                raise RuntimeError('backup differs')
            install(ROOT / 'wcingest', TARGET)
            replaced = True
    except BaseException:
        if replaced:
            install(backup, TARGET)
        raise
    finally:
        if active:
            subprocess.run(['systemctl', 'start', UNIT], check=True)
    if active and not ready() and not args.rollback:
        subprocess.run(['systemctl', 'stop', UNIT], check=True)
        try:
            install(backup, TARGET)
            sql("UPDATE wc.job SET every='1 day' WHERE name='daily_auctions'")
        finally:
            subprocess.run(['systemctl', 'start', UNIT], check=True)
        raise SystemExit('not ready: wcingest; previous binary restored')
    print(json.dumps({'rollback': args.rollback, 'source_commit': m['source_commit'],
                      'live': sha(TARGET), 'free_bytes': free(),
                      'job': sql("SELECT every||' '||next_run FROM wc.job WHERE name='daily_auctions'")}))


if __name__ == '__main__':
    main()
