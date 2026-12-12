#!/usr/bin/env python3
"""Deploy the PG16 collection-page query fix without applying draft migrations."""
import hashlib
import os
from pathlib import Path
import shutil
import subprocess
import time
import urllib.request

ROOT = Path(__file__).resolve().parent
target = Path('/srv/wcstaging/wcworker')
candidate = ROOT / 'wcworker-v5'
digest = (ROOT / 'wcworker-v5.sha256').read_text().strip()
if hashlib.sha256(candidate.read_bytes()).hexdigest() != digest:
    raise SystemExit('Candidate checksum mismatch')
if hashlib.sha256(target.read_bytes()).hexdigest() != '19141cb1d6178e6495d88ae0d2a8316c313fb8e5abd196daf6440794f8bf1eed':
    raise SystemExit('Unexpected deployed worker; coordinate before changing it')
backup = ROOT / 'wcworker.previous'
pid = subprocess.check_output(['systemctl', 'show', 'wcstaging-worker', '-p', 'MainPID', '--value']).decode().strip()
host = subprocess.check_output(['hostname']).decode().strip()
subprocess.run(['systemctl', 'stop', 'wcstaging-worker'], check=True)
try:
    # Quiesce the aggregate worker first so its cancelled query transactions
    # release temporary files. The start guard is checked before installation.
    space = os.statvfs('/var/lib/postgresql')
    if space.f_bavail * space.f_frsize < 12 * 2**30:
        raise SystemExit('Preserved 12 GiB maintenance start guard refuses deployment after quiescence')
    if backup.exists():
        if hashlib.sha256(backup.read_bytes()).hexdigest() != '19141cb1d6178e6495d88ae0d2a8316c313fb8e5abd196daf6440794f8bf1eed':
            raise SystemExit('Unexpected existing rollback binary')
    else:
        os.link(target, backup)
    nxt = target.with_suffix('.next')
    os.link(candidate, nxt)
    shutil.chown(nxt, 'postgres', 'postgres')
    os.chmod(nxt, 0o755)
    os.replace(nxt, target)
    subprocess.run(['sudo', '-u', 'postgres', 'psql', '-X', '-p', '5433', '-d', 'marketlens',
                    '-v', 'ON_ERROR_STOP=1', '-v', 'owner=' + host + ':' + pid],
                   input=b"BEGIN; UPDATE wc.job SET lease_owner=NULL,lease_until=NULL,next_run=now() WHERE lease_owner=:'owner'; UPDATE wc.feed_pending SET lease_owner=NULL,lease_until=NULL,claimed_version=NULL WHERE lease_owner=:'owner'; COMMIT;\n", check=True)
finally:
    subprocess.run(['systemctl', 'start', 'wcstaging-worker'], check=True)
for _ in range(30):
    try:
        with urllib.request.urlopen('http://127.0.0.1:8094/metrics', timeout=2) as response:
            if response.status == 200:
                print('Bounded collection and wearer-backfill discovery queries deployed. No migrations or website/writer changes. Rollback binary:', backup)
                break
    except OSError:
        time.sleep(.5)
else:
    subprocess.run(['systemctl', 'stop', 'wcstaging-worker'], check=True)
    shutil.copy2(backup, target)
    shutil.chown(target, 'postgres', 'postgres')
    os.chmod(target, 0o755)
    subprocess.run(['systemctl', 'start', 'wcstaging-worker'], check=True)
    raise SystemExit('New worker failed telemetry check; previous binary restored')
