#!/usr/bin/env python3
"""Deploy (or roll back) checklist 5.1a: saved item names and census row order.

Run as root on the Go server, under the data-refresh lock, from the directory
holding this script, manifest.json and every file it pins.

  worker            migration 3020 (by version and checksum) + wcworker swap
  web               new release dir (hard-linked copy of current) with the new
                    wowcensus binary, symlink swap, restart of the web only
  worker --rollback previous wcworker, then rollback-saved-names.sql
  web --rollback    symlink back to the previous release

wcingest is not restarted: 3020's trigger DDL waits at most 1.5 s per try for
the table lock (writers queue behind it that long; readers never do).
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
WORKER = '/srv/wcstaging/wcworker'
WORKER_BACKUP = ROOT / 'wcworker.before'
CURRENT = Path('/srv/wowcensus/current')
RELEASES = Path('/srv/wowcensus/releases')
WEB_STATE = ROOT / 'web-previous.txt'
START_FLOOR = 12 * 2**30
RESERVE = 512 * 2**20
MIGRATION = '3020_saved_item_names.sql'
ROLLBACK_SQL = 'rollback-saved-names.sql'


def sha(path):
    return hashlib.sha256(Path(path).read_bytes()).hexdigest()


def sql(body):
    return subprocess.run(PSQL, input=body, text=True, capture_output=True, check=True).stdout.strip()


def locked_sql(body, attempts=60):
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


def put(src, dst, owner):
    nxt = str(dst) + '.next'
    shutil.copy2(src, nxt)
    shutil.chown(nxt, owner, owner)
    os.chmod(nxt, 0o755)
    os.replace(nxt, dst)


def ready(url):
    for _ in range(60):
        try:
            with urllib.request.urlopen(url, timeout=3) as r:
                if r.status == 200:
                    return True
        except OSError:
            pass
        time.sleep(.5)
    return False


def migration():
    return sql('SELECT checksum FROM wc.schema_migrations WHERE version=3020')


def worker(m, rollback):
    want = m['files']['wcworker'] if rollback else m['expected_live']['wcworker']
    if sha(WORKER) != want:
        raise SystemExit(f'{WORKER} is not the expected binary; refusing')
    if rollback and (not WORKER_BACKUP.exists() or sha(WORKER_BACKUP) != m['expected_live']['wcworker']):
        raise SystemExit('verified rollback binary missing')
    active = subprocess.run(['systemctl', 'is-active', '--quiet', 'wcstaging-worker']).returncode == 0
    owner = socket.gethostname() + ':' + subprocess.check_output(
        ['systemctl', 'show', 'wcstaging-worker', '-p', 'MainPID', '--value'], text=True).strip()
    swapped = False
    prev = None
    try:
        subprocess.run(['systemctl', 'stop', 'wcstaging-worker'], check=True)
        if not rollback and free() < START_FLOOR + RESERVE:
            raise SystemExit('start guard plus 512 MiB reserve unavailable')
        sql("BEGIN; SET LOCAL lock_timeout='500ms'; SET LOCAL statement_timeout='3500ms';"
            "UPDATE wc.job SET lease_owner=NULL,lease_until=NULL,next_run=least(next_run,now()) WHERE lease_owner=" + quote(owner) + ";"
            "UPDATE wc.feed_pending SET lease_owner=NULL,lease_until=NULL,claimed_version=NULL WHERE lease_owner=" + quote(owner) + ";COMMIT;")
        prev = migration()
        if rollback:
            put(WORKER_BACKUP, WORKER, 'postgres')
            if prev:
                locked_sql((ROOT / ROLLBACK_SQL).read_text())
        else:
            checksum = m['files'][MIGRATION]
            if prev and prev != checksum:
                raise RuntimeError('installed 3020 differs')
            if not prev:
                locked_sql((ROOT / MIGRATION).read_text() +
                           "\nINSERT INTO wc.schema_migrations(version,name,checksum) VALUES(3020,'saved_item_names'," + quote(checksum) + ');')
            if not WORKER_BACKUP.exists():
                shutil.copy2(WORKER, WORKER_BACKUP)
            if sha(WORKER_BACKUP) != m['expected_live']['wcworker']:
                raise RuntimeError('backup differs')
            put(ROOT / 'wcworker', WORKER, 'postgres')
            swapped = True
    except BaseException:
        if not rollback:
            if swapped:
                put(WORKER_BACKUP, WORKER, 'postgres')
            if migration() and not prev:
                locked_sql((ROOT / ROLLBACK_SQL).read_text())
        raise
    finally:
        if active:
            subprocess.run(['systemctl', 'start', 'wcstaging-worker'], check=True)
    if active and not rollback and not ready('http://127.0.0.1:8094/metrics'):
        subprocess.run(['systemctl', 'stop', 'wcstaging-worker'], check=True)
        try:
            put(WORKER_BACKUP, WORKER, 'postgres')
            locked_sql((ROOT / ROLLBACK_SQL).read_text())
        finally:
            subprocess.run(['systemctl', 'start', 'wcstaging-worker'], check=True)
        raise SystemExit('new worker not ready; previous worker and pre-3020 schema restored')
    return {'worker': sha(WORKER), 'migration_3020': migration()}


def swap_link(target):
    tmp = Path(str(CURRENT) + '.tmp')
    if tmp.is_symlink() or tmp.exists():
        tmp.unlink()
    tmp.symlink_to(target)
    os.replace(tmp, CURRENT)


def web(m, rollback):
    live = CURRENT.resolve()
    if rollback:
        prev = Path(WEB_STATE.read_text().strip())
        if sha(live / 'wowcensus') != m['files']['wowcensus'] or sha(prev / 'wowcensus') != m['expected_live']['wowcensus']:
            raise SystemExit('web rollback: binaries are not the expected ones; refusing')
        swap_link(prev)
        subprocess.run(['systemctl', 'restart', 'wowcensus'], check=True)
        if not ready('http://127.0.0.1:8090/'):
            raise SystemExit('previous web not ready after rollback')
        return {'web': sha(CURRENT / 'wowcensus'), 'release': str(CURRENT.resolve())}
    if sha(live / 'wowcensus') != m['expected_live']['wowcensus']:
        raise SystemExit('live web binary is not the expected one; refusing')
    rel = RELEASES / (time.strftime('%Y%m%dT%H%M%SZ', time.gmtime()) + '-saved-names')
    subprocess.run(['cp', '-al', str(live), str(rel)], check=True)
    (rel / 'wowcensus').unlink()
    shutil.copy2(ROOT / 'wowcensus', rel / 'wowcensus')
    os.chmod(rel / 'wowcensus', 0o755)
    if sha(rel / 'wowcensus') != m['files']['wowcensus']:
        raise RuntimeError('copied web binary differs')
    (rel / 'ROLLBACK.txt').unlink(missing_ok=True)
    (rel / 'ROLLBACK.txt').write_text(f'rollback: ln -sfn {live} /srv/wowcensus/current.tmp && mv -T /srv/wowcensus/current.tmp /srv/wowcensus/current\n')
    WEB_STATE.write_text(str(live) + '\n')
    swap_link(rel)
    subprocess.run(['systemctl', 'restart', 'wowcensus'], check=True)
    if not ready('http://127.0.0.1:8090/'):
        swap_link(live)
        subprocess.run(['systemctl', 'restart', 'wowcensus'], check=True)
        raise SystemExit('new web not ready; previous release restored')
    return {'web': sha(CURRENT / 'wowcensus'), 'release': str(rel)}


def main():
    ap = argparse.ArgumentParser()
    ap.add_argument('part', choices=['worker', 'web'])
    ap.add_argument('--rollback', action='store_true')
    args = ap.parse_args()
    m = json.loads((ROOT / 'manifest.json').read_text())
    for name, digest in m['files'].items():
        if sha(ROOT / name) != digest:
            raise SystemExit('artifact checksum mismatch: ' + name)
    out = worker(m, args.rollback) if args.part == 'worker' else web(m, args.rollback)
    out.update({'part': args.part, 'rollback': args.rollback, 'source': m['source'], 'free_bytes': free()})
    print(json.dumps(out))


if __name__ == '__main__':
    main()
