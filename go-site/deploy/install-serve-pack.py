#!/usr/bin/env python3
"""Deploy (or roll back) incremental talent/gear pack fold: migration 3013 + wcworker (+ optional wowcensus).

Run as root on the Go server, under the data-refresh lock, from the directory
holding this script, manifest.json and every file it pins. The manifest pins
the new wcworker, 3013_serve_pack_incremental.sql, rollback-serve-pack.sql and
the worker binary it expects to replace (plus optionally wowcensus if bundled).
Only 3013 is applied (draft migrations stay unapplied); wcingest is unchanged
but is stopped while 3013 takes its brief trigger locks.

Rollback restores the previous binary(ies) and runs rollback-serve-pack.sql,
the exact inverse of 3013.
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
WORKER_TARGET = '/srv/wcstaging/wcworker'
WEB_TARGET = '/srv/wowcensus/current/wowcensus'
UNITS = ['wcstaging-worker', 'wcingest']
START_FLOOR = 12 * 2**30
RESERVE = 512 * 2**20
MIGRATION = '3013_serve_pack_incremental.sql'
PUBLISH_SQL = 'publish-serve-pack.sql'
RETIRE_SQL = 'retire-serve-pack-pages.sql'
ROLLBACK_SQL = 'rollback-serve-pack.sql'
WORKER_BACKUP = ROOT / 'wcworker.before'
WEB_BACKUP = ROOT / 'wowcensus.before'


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


def install(src, target, owner='postgres'):
    nxt = target + '.next'
    shutil.copy2(src, nxt)
    if owner:
        shutil.chown(nxt, owner, owner)
    os.chmod(nxt, 0o755)
    os.replace(nxt, target)


def ready(url='http://127.0.0.1:8094/metrics'):
    for _ in range(40):
        try:
            with urllib.request.urlopen(url, timeout=2) as r:
                if r.status == 200:
                    return True
        except OSError:
            time.sleep(.5)
    return False


def main():
    ap = argparse.ArgumentParser()
    mode = ap.add_mutually_exclusive_group()
    mode.add_argument('--publish', action='store_true', help='Publish bootstrapped keyed pages after parity verification')
    mode.add_argument('--retire', action='store_true', help='Retire legacy serve_pack_pages after publication is verified')
    mode.add_argument('--rollback', action='store_true', help='Roll back 3013 and restore previous binaries')
    args = ap.parse_args()
    m = json.loads((ROOT / 'manifest.json').read_text())
    for name, digest in m['files'].items():
        if sha(ROOT / name) != digest:
            raise SystemExit('artifact checksum mismatch: ' + name)

    if args.publish:
        locked_sql((ROOT / PUBLISH_SQL).read_text())
        print(json.dumps({'action': 'publish', 'published': sql('SELECT count(*) FROM wc.serve_pack_state WHERE published')}))
        return
    if args.retire:
        locked_sql((ROOT / RETIRE_SQL).read_text())
        print(json.dumps({'action': 'retire', 'serve_pack_pages_enabled': sql("SELECT enabled FROM wc.job WHERE name='serve_pack_pages'")}))
        return

    has_web = 'wowcensus' in m['files']
    web_target = m.get('web_target', WEB_TARGET)
    want_worker = m['files']['wcworker'] if args.rollback else m['expected_live']['wcworker']
    if sha(WORKER_TARGET) != want_worker:
        raise SystemExit(f'{WORKER_TARGET} is not the expected binary; refusing')
    if args.rollback and (not WORKER_BACKUP.exists() or sha(WORKER_BACKUP) != m['expected_live']['wcworker']):
        raise SystemExit('verified worker rollback binary missing')
    if has_web:
        want_web = m['files']['wowcensus'] if args.rollback else m['expected_live']['wowcensus']
        if sha(web_target) != want_web:
            raise SystemExit(f'{web_target} is not the expected binary; refusing')
        if args.rollback and (not WEB_BACKUP.exists() or sha(WEB_BACKUP) != m['expected_live']['wowcensus']):
            raise SystemExit('verified web rollback binary missing')

    active = {u: subprocess.run(['systemctl', 'is-active', '--quiet', u]).returncode == 0 for u in UNITS}
    owners = [socket.gethostname() + ':' + subprocess.check_output(['systemctl', 'show', u, '-p', 'MainPID', '--value'], text=True).strip() for u in UNITS]
    swapped_worker = False
    swapped_web = False
    prev = None
    try:
        subprocess.run(['systemctl', 'stop', 'wcstaging-worker'], check=True)
        if not args.rollback and free() < START_FLOOR + RESERVE:
            raise SystemExit('start guard plus 512 MiB reserve unavailable')
        subprocess.run(['systemctl', 'stop', 'wcingest'], check=True)
        sql("BEGIN; SET LOCAL lock_timeout='500ms'; SET LOCAL statement_timeout='3500ms';"
            "UPDATE wc.job SET lease_owner=NULL,lease_until=NULL,next_run=least(next_run,now()) WHERE lease_owner IN (" + ','.join(map(quote, owners)) + ");"
            "UPDATE wc.feed_pending SET lease_owner=NULL,lease_until=NULL,claimed_version=NULL WHERE lease_owner IN (" + ','.join(map(quote, owners)) + ");COMMIT;")
        prev = sql('SELECT checksum FROM wc.schema_migrations WHERE version=3013')
        if args.rollback:
            if has_web:
                install(WEB_BACKUP, web_target, owner=None)
                subprocess.run(['systemctl', 'restart', 'wowcensus'], check=True)
            if prev:
                locked_sql((ROOT / ROLLBACK_SQL).read_text())
            install(WORKER_BACKUP, WORKER_TARGET)
        else:
            checksum = m['files'][MIGRATION]
            if prev and prev != checksum:
                raise RuntimeError('installed 3013 differs')
            if not prev:
                locked_sql((ROOT / MIGRATION).read_text() +
                           "\nINSERT INTO wc.schema_migrations(version,name,checksum) VALUES(3013,'serve_pack_incremental'," + quote(checksum) + ');')
            if not WORKER_BACKUP.exists():
                shutil.copy2(WORKER_TARGET, WORKER_BACKUP)
            if sha(WORKER_BACKUP) != m['expected_live']['wcworker']:
                raise RuntimeError('worker backup differs')
            install(ROOT / 'wcworker', WORKER_TARGET)
            swapped_worker = True
            if has_web:
                if not WEB_BACKUP.exists():
                    shutil.copy2(web_target, WEB_BACKUP)
                if sha(WEB_BACKUP) != m['expected_live']['wowcensus']:
                    raise RuntimeError('web backup differs')
                install(ROOT / 'wowcensus', web_target, owner=None)
                swapped_web = True
                subprocess.run(['systemctl', 'restart', 'wowcensus'], check=True)
    except BaseException:
        if not args.rollback:
            if swapped_web:
                install(WEB_BACKUP, web_target, owner=None)
                subprocess.run(['systemctl', 'restart', 'wowcensus'], check=False)
            if swapped_worker:
                install(WORKER_BACKUP, WORKER_TARGET)
            if sql('SELECT checksum FROM wc.schema_migrations WHERE version=3013') and not prev:
                locked_sql((ROOT / ROLLBACK_SQL).read_text())
        raise
    finally:
        for u in reversed(UNITS):
            if active[u]:
                subprocess.run(['systemctl', 'start', u], check=True)
    if active['wcstaging-worker'] and not ready() and not args.rollback:
        subprocess.run(['systemctl', 'stop', 'wcstaging-worker'], check=True)
        try:
            if swapped_web:
                install(WEB_BACKUP, web_target, owner=None)
                subprocess.run(['systemctl', 'restart', 'wowcensus'], check=False)
            install(WORKER_BACKUP, WORKER_TARGET)
            locked_sql((ROOT / ROLLBACK_SQL).read_text())
        finally:
            subprocess.run(['systemctl', 'start', 'wcstaging-worker'], check=True)
        raise SystemExit('new worker not ready; previous binary and pre-3013 schema restored')
    out = {'rollback': args.rollback, 'source_commit': m['source_commit'],
           'worker': sha(WORKER_TARGET), 'migration_3013': sql('SELECT checksum FROM wc.schema_migrations WHERE version=3013'),
           'free_bytes': free()}
    if has_web:
        out['web'] = sha(web_target)
    print(json.dumps(out))


if __name__ == '__main__':
    main()
