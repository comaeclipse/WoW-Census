#!/usr/bin/env python3
"""Install the compatible reader, then run one bounded archive recovery pass."""
import hashlib
import json
import os
from pathlib import Path
import shutil
import subprocess
import time
import urllib.request

ROOT = Path(__file__).resolve().parent
manifest = json.loads((ROOT / 'manifest.json').read_text())
for name, digest in manifest.items():
    if hashlib.sha256((ROOT / name).read_bytes()).hexdigest() != digest:
        raise SystemExit('Checksum mismatch: ' + name)
writer = Path('/srv/wcstaging/wcingest')
current = hashlib.sha256(writer.read_bytes()).hexdigest()
previous = '27e8aff15134b15ddb2d6edf44fe9cd9bc2432367cc08e62fe0d2a499ec7ad0f'
if current not in [previous, manifest['wcingest']]:
    raise SystemExit('Unexpected deployed writer; coordinate instead of overwriting it')
if current == previous:
    backup = ROOT / 'wcingest.previous'
    shutil.copy2(writer, backup)
    os.chmod(backup, 0o750)
    pid = subprocess.check_output(['systemctl', 'show', 'wcingest', '-p', 'MainPID', '--value']).decode().strip()
    host = subprocess.check_output(['hostname']).decode().strip()
    owner = host + ':' + pid
    subprocess.run(['systemctl', 'stop', 'wcingest'], check=True)
    try:
        target = writer.with_suffix('.next')
        shutil.copy2(ROOT / 'wcingest', target)
        shutil.chown(target, 'postgres', 'postgres')
        os.chmod(target, 0o755)
        os.replace(target, writer)
        subprocess.run(['sudo', '-u', 'postgres', 'psql', '-X', '-p', '5433', '-d', 'marketlens',
                        '-v', 'ON_ERROR_STOP=1', '-v', 'owner=' + owner], input=b"UPDATE wc.job SET lease_owner=NULL,lease_until=NULL,next_run=now() WHERE lease_owner=:'owner';\n", check=True)
    finally:
        subprocess.run(['systemctl', 'start', 'wcingest'], check=True)
for _ in range(30):
    try:
        with urllib.request.urlopen('http://127.0.0.1:8093/metrics', timeout=2) as response:
            if response.status == 200:
                break
    except OSError:
        time.sleep(.5)
else:
    raise SystemExit('Writer telemetry failed; inspect service before compression')
shutil.copy2(ROOT / 'wcspool', '/srv/wcstaging/wcspool')
shutil.chown('/srv/wcstaging/wcspool', 'postgres', 'postgres')
os.chmod('/srv/wcstaging/wcspool', 0o755)
subprocess.run(['systemd-run', '--unit=wcspool-recovery', '--wait', '--pipe', '--collect',
                '--property=User=postgres', '--property=EnvironmentFile=/srv/wcstaging/wcingest.env',
                '--setenv=GOMEMLIMIT=128MiB', '--property=MemoryHigh=256M', '--property=MemoryMax=384M',
                '--property=CPUQuota=35%', '--property=RuntimeMaxSec=10min',
                '/srv/wcstaging/wcspool', '-production', '-spool', '/srv/wcstaging/spool', '-limit', '200'], check=True)
print('Retained archives compressed with receipt and byte verification. No source bytes, receipts, acknowledgements or retention ages deleted/changed.')
print('Before binary rollback: expand every retained done/*.json.gz to its exact .json bytes, fsync, preserve mtime; ensure enough disk headroom first. Never revert to the old reader while compressed-only archives remain.')
