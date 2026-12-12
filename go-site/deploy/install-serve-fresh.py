#!/usr/bin/env python3
"""Deploy (or roll back) incremental freshness: migration 3012 + wcworker.

Run as root on the Go server, under the data-refresh lock, from the directory
holding this script, manifest.json and every file it pins. The manifest pins
the new wcworker, 3012, rollback-serve-fresh.sql and the worker it expects to
replace. Only 3012 is applied (draft migrations stay unapplied); wcingest is
unchanged but is stopped while 3012 takes its brief trigger locks.

Rollback restores the previous worker and runs rollback-serve-fresh.sql, the
exact inverse of 3012 (the old worker must not run with 3012's triggers: it
would never drain the change log).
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
TARGET = '/srv/wcstaging/wcworker'
UNITS = ['wcstaging-worker', 'wcingest']
START_FLOOR = 12 * 2**30
RESERVE = 512 * 2**20
MIGRATION = '3012_serve_fresh_incremental.sql'
ROLLBACK_SQL = 'rollback-serve-fresh.sql'
BACKUP = ROOT / 'wcworker.before'


def sha(path):
    return hashlib.sha256(Path(path).read_bytes()).hexdigest()


def sql(body):
    return subprocess.run(PSQL, input=body, text=True, capture_output=True, check=True).stdout.strip()


def locked_sql(body, attempts=20):
    """Runs body in one transaction with a short lock wait, retrying, so DDL
    never holds web queries queued behind it for long."""
    for _ in range(attempts):
        try:
            return sql("BEGIN; SET LOCAL lock_timeout='1500ms'; SET LOCAL statement_timeout='120s';"
                       "SELECT pg_advisory_xact_lock(hashtextextended('wc:migrate',0));\n" + body + "\nCOMMIT;")
        except subprocess.CalledProcessError as e:
            if 'lock timeout' not in e.stderr:
                raise RuntimeError(e.stderr)
            time.sleep(3)
    raise RuntimeError('could not take table locks')


def free():
    st = os.statvfs('/var/lib/postgresql')
    return st.f_bavail * st.f_frsize


def quote(v):
    return "'" + v.replace("'", "''") + "'"


def install(src):
    nxt = TARGET + '.next'
    shutil.copy2(src, nxt)
    shutil.chown(nxt, 'postgres', 'postgres')
    os.chmod(nxt, 0o755)
    os.replace(nxt, TARGET)


def ready():
    for _ in range(40):
        try:
            with urllib.request.urlopen('http://127.0.0.1:8094/metrics', timeout=2) as r:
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
    want = m['files']['wcworker'] if args.rollback else m['expected_live']['wcworker']
    if sha(TARGET) != want:
        raise SystemExit(f'{TARGET} is not the expected binary; refusing')
    if args.rollback and (not BACKUP.exists() or sha(BACKUP) != m['expected_live']['wcworker']):
        raise SystemExit('verified rollback binary missing')
    active = {u: subprocess.run(['systemctl', 'is-active', '--quiet', u]).returncode == 0 for u in UNITS}
    owners = [socket.gethostname() + ':' + subprocess.check_output(['systemctl', 'show', u, '-p', 'MainPID', '--value'], text=True).strip() for u in UNITS]
    swapped = False
    prev = None
    try:
        subprocess.run(['systemctl', 'stop', 'wcstaging-worker'], check=True)
        # Checked after the worker stops, so its cancelled queries have
        # released their temporary files.
        if not args.rollback and free() < START_FLOOR + RESERVE:
            raise SystemExit('start guard plus 512 MiB reserve unavailable')
        subprocess.run(['systemctl', 'stop', 'wcingest'], check=True)
        sql("BEGIN; SET LOCAL lock_timeout='500ms'; SET LOCAL statement_timeout='3500ms';"
            "UPDATE wc.job SET lease_owner=NULL,lease_until=NULL,next_run=least(next_run,now()) WHERE lease_owner IN (" + ','.join(map(quote, owners)) + ");"
            "UPDATE wc.feed_pending SET lease_owner=NULL,lease_until=NULL,claimed_version=NULL WHERE lease_owner IN (" + ','.join(map(quote, owners)) + ");COMMIT;")
        prev = sql('SELECT checksum FROM wc.schema_migrations WHERE version=3012')
        if args.rollback:
            if prev:
                locked_sql((ROOT / ROLLBACK_SQL).read_text())
            install(BACKUP)
        else:
            checksum = m['files'][MIGRATION]
            if prev and prev != checksum:
                raise RuntimeError('installed 3012 differs')
            if not prev:
                locked_sql((ROOT / MIGRATION).read_text() +
                           "\nINSERT INTO wc.schema_migrations(version,name,checksum) VALUES(3012,'serve_fresh_incremental'," + quote(checksum) + ');')
            if not BACKUP.exists():
                shutil.copy2(TARGET, BACKUP)
            if sha(BACKUP) != m['expected_live']['wcworker']:
                raise RuntimeError('backup differs')
            install(ROOT / 'wcworker')
            swapped = True
    except BaseException:
        if not args.rollback:
            if swapped:
                install(BACKUP)
            if sql('SELECT checksum FROM wc.schema_migrations WHERE version=3012') and not prev:
                locked_sql((ROOT / ROLLBACK_SQL).read_text())
        raise
    finally:
        for u in reversed(UNITS):
            if active[u]:
                subprocess.run(['systemctl', 'start', u], check=True)
    if active['wcstaging-worker'] and not ready() and not args.rollback:
        subprocess.run(['systemctl', 'stop', 'wcstaging-worker'], check=True)
        try:
            install(BACKUP)
            locked_sql((ROOT / ROLLBACK_SQL).read_text())
        finally:
            subprocess.run(['systemctl', 'start', 'wcstaging-worker'], check=True)
        raise SystemExit('new worker not ready; previous worker and pre-3012 schema restored')
    print(json.dumps({'rollback': args.rollback, 'source_commit': m['source_commit'],
                      'worker': sha(TARGET), 'migration_3012': sql('SELECT checksum FROM wc.schema_migrations WHERE version=3012'),
                      'free_bytes': free()}))


if __name__ == '__main__':
    main()
