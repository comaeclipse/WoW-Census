#!/usr/bin/env python3
"""Deploy (or roll back) the deferred-not-failed scheduler release.

Replaces wcworker and wcingest with binaries built from one reviewed commit and
applies migration 1036 only. Run under the data-refresh lock. The manifest pins
every artifact and both binaries it expects to replace. Rollback restores both
binaries; 1036 stays (an additive column and a trigger message the old binaries
never depend on).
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
BINARIES = {'wcworker': ('/srv/wcstaging/wcworker', 'wcstaging-worker', 8094),
            'wcingest': ('/srv/wcstaging/wcingest', 'wcingest', 8093)}
START_FLOOR = 12 * 2**30
RESERVE = 128 * 2**20
MIGRATION = '1036_job_pause_alert.sql'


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


def ready(port):
    for _ in range(40):
        try:
            with urllib.request.urlopen(f'http://127.0.0.1:{port}/metrics', timeout=2) as r:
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
    for name, (target, _, _) in BINARIES.items():
        want = m['files'][name] if args.rollback else m['expected_live'][name]
        if sha(target) != want:
            raise SystemExit(f'{target} is not the expected binary; refusing')
        backup = ROOT / (name + '.before')
        if args.rollback and (not backup.exists() or sha(backup) != m['expected_live'][name]):
            raise SystemExit('verified rollback binary missing: ' + name)
    units = [u for _, u, _ in BINARIES.values()]
    active = {u: subprocess.run(['systemctl', 'is-active', '--quiet', u]).returncode == 0 for u in units}
    owners = [socket.gethostname() + ':' + subprocess.check_output(['systemctl', 'show', u, '-p', 'MainPID', '--value'], text=True).strip() for u in units]
    replaced = []
    try:
        subprocess.run(['systemctl', 'stop', 'wcstaging-worker'], check=True)
        if not args.rollback and free() < START_FLOOR + RESERVE:
            raise SystemExit('start guard plus 128 MiB reserve unavailable')
        subprocess.run(['systemctl', 'stop', 'wcingest'], check=True)
        sql("BEGIN; SET LOCAL lock_timeout='500ms'; SET LOCAL statement_timeout='3500ms';"
            "UPDATE wc.job SET lease_owner=NULL,lease_until=NULL,next_run=least(next_run,now()) WHERE lease_owner IN (" + ','.join(map(quote, owners)) + ");"
            "UPDATE wc.feed_pending SET lease_owner=NULL,lease_until=NULL,claimed_version=NULL WHERE lease_owner IN (" + ','.join(map(quote, owners)) + ");COMMIT;")
        if not args.rollback:
            version, label = MIGRATION[:-4].split('_', 1)
            checksum = m['files'][MIGRATION]
            prev = sql('SELECT checksum FROM wc.schema_migrations WHERE version=' + version)
            if prev and prev != checksum:
                raise RuntimeError('installed 1036 differs')
            if not prev:
                sql("BEGIN; SET LOCAL lock_timeout='500ms'; SET LOCAL statement_timeout='3500ms';"
                    "SELECT pg_advisory_xact_lock(hashtextextended('wc:migrate',0));" + (ROOT / MIGRATION).read_text() +
                    "\nINSERT INTO wc.schema_migrations(version,name,checksum) VALUES(" + version + ',' + quote(label) + ',' + quote(checksum) + ');COMMIT;')
        for name, (target, _, _) in BINARIES.items():
            backup = ROOT / (name + '.before')
            if args.rollback:
                install(backup, target)
            else:
                if not backup.exists():
                    shutil.copy2(target, backup)
                if sha(backup) != m['expected_live'][name]:
                    raise RuntimeError('backup differs: ' + name)
                install(ROOT / name, target)
            replaced.append(name)
    except BaseException:
        if not args.rollback:
            for name in replaced:
                install(ROOT / (name + '.before'), BINARIES[name][0])
        raise
    finally:
        for u in reversed(units):
            if active[u]:
                subprocess.run(['systemctl', 'start', u], check=True)
    bad = [n for n, (_, u, port) in BINARIES.items() if active[u] and not ready(port)]
    if bad and not args.rollback:
        subprocess.run(['systemctl', 'stop', *units], check=True)
        try:
            for name in BINARIES:
                install(ROOT / (name + '.before'), BINARIES[name][0])
        finally:
            for u in reversed(units):
                if active[u]:
                    subprocess.run(['systemctl', 'start', u], check=True)
        raise SystemExit('not ready: ' + ','.join(bad) + '; previous binaries restored')
    print(json.dumps({'rollback': args.rollback, 'source_commit': m['source_commit'],
                      'live': {n: sha(t) for n, (t, _, _) in BINARIES.items()}, 'free_bytes': free()}))


if __name__ == '__main__':
    main()
