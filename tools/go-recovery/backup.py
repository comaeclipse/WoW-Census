"""PC scheduled task. Keep a known-good generation until its successor passes."""
import datetime as dt
import hashlib
import msvcrt
import os
from pathlib import Path
import re
import shutil
import subprocess
import sys
import traceback

from capture import ROOT, SYSTEM, OID, GIB, capture, sql

HERE=Path(__file__).resolve().parent
ID=re.compile(r'\d{8}T\d{6}Z')
FILES={'config.tgz','source.txt','pg/backup_manifest','pg/pg_wal.tar',
       'pg/base.tar.zst','pg/'+OID+'.tar.zst'}

def checked_generation(d):
    if not ID.fullmatch(d.name) or d.resolve()!=ROOT/d.name:
        return False
    if not all((d/n).is_file() for n in ['VERIFIED','check.log','SHA256SUMS','source.txt']):
        return False
    if not (d/'source.txt').read_text().startswith(SYSTEM+'|16|f|'+OID+'|'):
        return False
    lines=(d/'SHA256SUMS').read_text().splitlines()
    return (len(lines)==len(FILES) and {line[66:] for line in lines}==FILES and
            all(re.fullmatch('[a-f0-9]{64}  .+',line) for line in lines) and
            all((d/n).resolve()==d/n and (d/n).is_file() and (d/n).stat().st_size for n in FILES))

def rotate(current):
    # Only this task's explicitly enrolled PC copies. Preserve audit logs.
    if not checked_generation(current):
        raise RuntimeError('unverified replacement')
    prior=sorted(d for d in ROOT.iterdir() if d.name<current.name and
                 (d/'managed').is_file() and checked_generation(d))
    if not prior:
        return
    # Keep two when there is room for the next capture. Always keep the latest.
    if shutil.disk_usage(ROOT).free>=32*GIB:
        prior=prior[:-1]
    for d in prior:
        if (d/'managed').read_text()!=SYSTEM+' '+d.name:
            raise RuntimeError('unexpected retention marker')
        for n in sorted(FILES):
            (d/n).unlink()
        (d/'managed').rename(d/'rotated')

def alert():
    message='Go PG16 capture or restore failed. Inspect the private PC backup log. Preserve last verified recovery point.'
    (ROOT/'FAILED').write_text(dt.datetime.now(dt.timezone.utc).isoformat()+' '+message)
    try:
        if sql('SELECT system_identifier FROM pg_control_system();')==SYSTEM:
            sql("INSERT INTO wc.alert_event(source,entity,summary) VALUES ('backup','go-pg16','"+message+"');")
    except Exception:
        traceback.print_exc()

def wsl(*args):
    # Keep one writer for the append-only log. Native Windows subprocesses
    # can seek an inherited handle back to the beginning of the file.
    with subprocess.Popen(['wsl.exe','-d','WoWCensus-Recovery','-u','root','--cd',str(HERE),
                          '--','bash',*args],stdout=subprocess.PIPE,stderr=subprocess.STDOUT,
                          text=True,encoding='utf-8',errors='replace') as child:
        for line in child.stdout:
            print(line.rstrip(),flush=True)
        if child.wait():
            raise subprocess.CalledProcessError(child.returncode,child.args)

def verify_files(dest):
    checks=(dest/'SHA256SUMS').read_bytes()
    entries=checks.decode('ascii').splitlines()
    if len(entries)!=len(FILES) or {line[66:] for line in entries}!=FILES:
        raise RuntimeError('unexpected archive inventory')
    for line in entries:
        name=line[66:]
        path=dest/name
        if path.resolve()!=path or not path.is_file() or not path.stat().st_size:
            raise RuntimeError('missing or redirected archive')
        with path.open('rb') as f:
            if line[:66]!=hashlib.file_digest(f,'sha256').hexdigest()+'  ':
                raise RuntimeError('checksum mismatch '+name)
        print(name,'SHA-256 OK',flush=True)
    return hashlib.sha256(checks).hexdigest()

def run():
    if len(sys.argv)==1:
        stamp=capture()
    elif len(sys.argv)==3 and sys.argv[1]=='--verify' and ID.fullmatch(sys.argv[2]):
        stamp=sys.argv[2]
    else:
        raise ValueError('use --verify YYYYMMDDTHHMMSSZ or no arguments')
    dest=ROOT/stamp
    digest=verify_files(dest)
    # PostgreSQL startup fsync can copy the full WAL into the writable
    # overlay in the WSL disk image. Keep the PC reserve during recovery.
    if shutil.disk_usage(ROOT).free < (dest/'pg/pg_wal.tar').stat().st_size + 6*GIB:
        raise RuntimeError('insufficient reserve for restore WAL overlay')
    wsl('restore.sh',stamp,'verify',digest)
    if not checked_generation(dest):
        raise RuntimeError('no complete verification evidence')
    (dest/'managed').write_text(SYSTEM+' '+stamp)
    if digest!=hashlib.sha256((dest/'SHA256SUMS').read_bytes()).hexdigest():
        raise RuntimeError('checksum inventory changed')
    when=dt.datetime.strptime(stamp,'%Y%m%dT%H%M%SZ').replace(tzinfo=dt.timezone.utc).isoformat()
    if sql('SELECT system_identifier FROM pg_control_system();')!=SYSTEM:
        raise RuntimeError('unexpected receipt host')
    if sql(f"""UPDATE wc_capacity.backup_status SET generation='{stamp}',captured='{when}',
             verified=clock_timestamp(),digest='{digest}' WHERE singleton AND
             (generation IS NULL OR generation<='{stamp}') RETURNING generation;""")!=stamp:
        raise RuntimeError('backup receipt not acknowledged')
    wsl('release.sh',stamp)
    rotate(dest)
    (ROOT/'LATEST').write_text(stamp)
    if (ROOT/'FAILED').exists():
        (ROOT/'FAILED').replace(dest/'previous-failure.txt')
    print('verified',stamp,flush=True)

if __name__=='__main__':
    with (ROOT/'scheduled.lock').open('a+b') as lock:
        msvcrt.locking(lock.fileno(),msvcrt.LK_NBLCK,1)
        with (ROOT/'scheduled.log').open('a',buffering=1) as log:
            os.dup2(log.fileno(),1)
            os.dup2(log.fileno(),2)
            print('started',dt.datetime.now(dt.timezone.utc),flush=True)
            try:
                run()
            except BaseException:
                traceback.print_exc()
                alert()
                raise
