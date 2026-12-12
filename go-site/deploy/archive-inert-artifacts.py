#!/usr/bin/env python3
"""Prepare a checksummed archive of inactive artifacts; never deletes anything.

Keep the live release's external resources/public dependency. Candidate operator
binaries exclude this integration directory and every live service executable.
The separate removal step requires a verified PC archive and this manifest.
"""
import gzip
import hashlib
import json
import os
from pathlib import Path
import tarfile

OLD=Path('/srv/wowcensus/releases/20261209220044')
MAINT=Path('/var/lib/wowcensus-maintenance/architecture-recovery')
OUT=MAINT/'production-integration'

def sha(path):return hashlib.file_digest(path.open('rb'),'sha256').hexdigest()

if Path('/srv/wowcensus/current').resolve()==OLD:
    raise SystemExit('Old release is current')
files=[]
for path in OLD.rglob('*'):
    if path.is_symlink() or not path.is_file() or path.is_relative_to(OLD/'resources'):continue
    if path.name.startswith('.env') or path.suffix in ('.key','.pem') or 'secret' in path.name.lower():
        raise SystemExit('Sensitive artifact refused')
    files.append(path)
for path in MAINT.rglob('*'):
    if path.is_relative_to(OUT) or path.is_symlink() or not path.is_file():continue
    with path.open('rb') as source:header=source.read(4)
    if header==b'\x7fELF':files.append(path)
names=set(map(str,files))
for proc in Path('/proc').iterdir():
    if not proc.name.isdigit():continue
    try:
        maps=(proc/'maps').read_text()
        if any(name in maps for name in names):raise SystemExit('Artifact mapped by active process '+proc.name)
    except (OSError,UnicodeError):pass
size=sum(p.stat().st_size for p in files)
stat=os.statvfs(OUT)
if stat.f_bavail*stat.f_frsize < (6<<30)+size:
    raise SystemExit('Hard-floor archive headroom unavailable')
manifest={str(p):{'bytes':p.stat().st_size,'sha256':sha(p)} for p in files}
target=OUT/'inert-artifacts.tar.gz'
with target.open('wb') as output:
    with gzip.GzipFile(fileobj=output,mode='wb',compresslevel=1,mtime=0) as compressed:
        with tarfile.open(fileobj=compressed,mode='w|') as archive:
            for path in files:archive.add(path,arcname=str(path).lstrip('/'),recursive=False)
    output.flush();os.fsync(output.fileno())
(OUT/'inert-artifacts.manifest.json').write_text(json.dumps(manifest,indent=2))
print(json.dumps({'files':len(files),'source_bytes':size,'archive_bytes':target.stat().st_size,'archive_sha256':sha(target),'preserved_resources':str(OLD/'resources')}))
