#!/usr/bin/env python3
"""Remove only manifest entries whose complete archive was verified on the PC.
No recursive deletion; preserve the live resources dependency and all services.
"""
import hashlib
import json
import os
from pathlib import Path
import subprocess

ROOT=Path('/var/lib/wowcensus-maintenance/architecture-recovery/production-integration')
OLD=Path('/srv/wowcensus/releases/20261209220044')
MAINT=ROOT.parent
proof=json.loads((ROOT/'inert-artifacts.pc-verified.json').read_text())
manifest=json.loads((ROOT/'inert-artifacts.manifest.json').read_text())
archive=ROOT/'inert-artifacts.tar.gz'
with archive.open('rb') as stream:digest=hashlib.file_digest(stream,'sha256').hexdigest()
if digest!=proof['archive_sha256'] or proof['verified_files']!=len(manifest):
    raise SystemExit('PC archive verification mismatch')
if Path('/srv/wowcensus/current').resolve()==OLD:raise SystemExit('Old release became current')
for name,expected in manifest.items():
    path=Path(name)
    if path.is_symlink() or not (path.is_relative_to(OLD) or path.is_relative_to(MAINT)) or path.is_relative_to(OLD/'resources') or path.is_relative_to(ROOT):
        raise SystemExit('Unsafe manifest target')
    with path.open('rb') as stream:actual=hashlib.file_digest(stream,'sha256').hexdigest()
    if actual!=expected['sha256'] or path.stat().st_size!=expected['bytes']:
        raise SystemExit('Artifact changed after backup')
for proc in Path('/proc').iterdir():
    if not proc.name.isdigit():continue
    try:
        maps=(proc/'maps').read_text()
        if any(name in maps for name in manifest):raise SystemExit('Artifact is active: '+proc.name)
    except (OSError,UnicodeError):pass
def free():
    st=os.statvfs(ROOT);return st.f_bavail*st.f_frsize
before=free()
for name in manifest:Path(name).unlink()
archive.unlink() # verified copy and per-file manifest retained on PC
subprocess.run(['apt-get','clean'],check=True)
after=free()
result={'free_before_bytes':before,'free_after_bytes':after,'physical_reclaimed_including_archive_bytes':after-before,
        'files_retired':len(manifest),'pc_archive_sha256':digest,'preserved_resources':str(OLD/'resources')}
(ROOT/'inert-artifact-retirement.json').write_text(json.dumps(result,indent=2))
print(json.dumps(result))
