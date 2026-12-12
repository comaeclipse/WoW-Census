#!/usr/bin/env python3
"""Install migration 3012 and the wcworker that folds wc.serve_fresh_change.

Applies only 3012 (draft migrations stay unapplied), replaces only a worker
whose hash is the expected one, keeps the rollback binary, and restores it if
the new worker does not come up. Run as root on the Go server from the
directory holding this script, 3012_serve_fresh_incremental.sql, wcworker-serve-fresh
and manifest.json (sha256 of both).
"""
import hashlib
import json
import os
from pathlib import Path
import shutil
import subprocess
import time
import urllib.request

ROOT = Path(__file__).resolve().parent
EXPECTED_LIVE = 'fa95d152d3c5fef24d1b6c347a35689f9dda33045fa68f5c9e0dd2c0f3f2f379'
MIGRATION = '3012_serve_fresh_incremental.sql'
PSQL = ['sudo', '-u', 'postgres', 'psql', '-X', '-p', '5433', '-d', 'marketlens', '-v', 'ON_ERROR_STOP=1', '-At']
target = Path('/srv/wcstaging/wcworker')
candidate = ROOT / 'wcworker-serve-fresh'
backup = ROOT / 'wcworker.before-serve-fresh'


def sha(p):
    return hashlib.sha256(Path(p).read_bytes()).hexdigest()


def sql(statement):
    return subprocess.run(PSQL, input=statement.encode(), check=True, capture_output=True).stdout.decode().strip()


manifest = json.loads((ROOT / 'manifest.json').read_text())
for name, digest in manifest.items():
    if sha(ROOT / name) != digest:
        raise SystemExit('Checksum mismatch: ' + name)
if sha(target) != EXPECTED_LIVE:
    raise SystemExit('Unexpected deployed worker; coordinate before changing it')

def free():
    st = os.statvfs('/var/lib/postgresql')
    return st.f_bavail * st.f_frsize


# Wait (up to 30 minutes) for free space at the 12 GiB start guard rather than
# lowering it; free space moves with other jobs' temporary files.
deadline = time.time() + 1800
while free() < 12 * 2**30:
    if time.time() > deadline:
        raise SystemExit('12 GiB start guard never satisfied in 30 minutes')
    time.sleep(5)

pid = subprocess.check_output(['systemctl', 'show', 'wcstaging-worker', '-p', 'MainPID', '--value']).decode().strip()
owner = subprocess.check_output(['hostname']).decode().strip() + ':' + pid
shutil.copy2(target, backup)
subprocess.run(['systemctl', 'stop', 'wcstaging-worker'], check=True)
ok = False
try:
    # Checked after the worker stops, so its cancelled queries have released
    # their temporary files (as install-cursor-bound.py does).
    space = os.statvfs('/var/lib/postgresql')
    if space.f_bavail * space.f_frsize < 12 * 2**30:
        raise SystemExit('12 GiB start guard refuses deployment')
    sql(f"BEGIN; UPDATE wc.job SET lease_owner=NULL,lease_until=NULL,next_run=now() WHERE lease_owner='{owner}';"
        f" UPDATE wc.feed_pending SET lease_owner=NULL,lease_until=NULL,claimed_version=NULL WHERE lease_owner='{owner}'; COMMIT;")
    version, mname = MIGRATION[:-4].split('_', 1)
    digest = manifest[MIGRATION]
    previous = sql(f'SELECT checksum FROM wc.schema_migrations WHERE version={int(version)};')
    if previous and previous != digest:
        raise SystemExit('Existing migration differs: ' + MIGRATION)
    if not previous:
        body = (ROOT / MIGRATION).read_text()
        for attempt in range(20):
            try:
                # Trigger creation needs brief table locks; never queue behind
                # ingest for long, retry instead.
                sql("BEGIN; SET LOCAL lock_timeout='1500ms'; SET LOCAL statement_timeout='120s';"
                    "SELECT pg_advisory_xact_lock(hashtextextended('wc:migrate',0));" + body +
                    f"\nINSERT INTO wc.schema_migrations(version,name,checksum) VALUES({int(version)},'{mname}','{digest}'); COMMIT;")
                print('Applied', MIGRATION, 'attempt', attempt + 1)
                break
            except subprocess.CalledProcessError as e:
                err = e.stderr.decode()
                if 'lock timeout' not in err:
                    raise SystemExit('Migration failed: ' + err)
                time.sleep(3)
        else:
            raise SystemExit('Migration could not take its locks')
    nxt = target.with_suffix('.next')
    shutil.copy2(candidate, nxt)
    shutil.chown(nxt, 'postgres', 'postgres')
    os.chmod(nxt, 0o755)
    os.replace(nxt, target)
    ok = True
finally:
    if not ok:
        shutil.copy2(backup, target)
        shutil.chown(target, 'postgres', 'postgres')
    subprocess.run(['systemctl', 'start', 'wcstaging-worker'], check=True)
for _ in range(30):
    try:
        with urllib.request.urlopen('http://127.0.0.1:8094/metrics', timeout=2) as r:
            if r.status == 200:
                print('Installed. worker sha256', sha(target), 'rollback', backup)
                break
    except OSError:
        time.sleep(.5)
else:
    subprocess.run(['systemctl', 'stop', 'wcstaging-worker'], check=True)
    shutil.copy2(backup, target)
    shutil.chown(target, 'postgres', 'postgres')
    subprocess.run(['systemctl', 'start', 'wcstaging-worker'], check=True)
    raise SystemExit('New worker failed its metrics check; previous binary restored (migration 3012 stays; the old binary ignores it)')
