"""Capture the Go PG16 cluster through the existing wowcensus-mcp forward."""
import base64
import datetime as dt
import hashlib
import hmac
import json
import os
from pathlib import Path
import secrets
import shutil
import subprocess
import time
import re
import urllib.error
import urllib.request

ROOT = Path(r'C:\WoWCensusBackups\Go16')
BIN = Path(r'C:\Program Files\PostgreSQL\17\bin')
GIB = 1 << 30
SYSTEM = '7704766174289969549'
OID = '5867957'

def remote(cmd, stdin=None):
    token = (Path.home()/'.wowcensus-mcp/token').read_text().strip()
    req = urllib.request.Request('http://127.0.0.1:47615/live/run',
        data=json.dumps(dict(server='go', command=cmd, stdin=stdin, timeout_s=25)).encode(),
        headers={'Authorization':'Bearer '+token,'Content-Type':'application/json'})
    with urllib.request.build_opener(urllib.request.ProxyHandler({})).open(req,timeout=50) as r:
        result = json.load(r)
    if result['code']:
        raise RuntimeError('remote operation failed: '+cmd[:55])
    return result['output'].strip()

def sql(s):
    return remote('sudo -u postgres psql -XqAt -p5433 -v ON_ERROR_STOP=1 marketlens',s+'\n')

def verifier(password):
    salt = secrets.token_bytes(16)
    salted = hashlib.pbkdf2_hmac('sha256',password.encode(),salt,4096)
    client = hmac.digest(salted,b'Client Key','sha256')
    server = hmac.digest(salted,b'Server Key','sha256')
    b = lambda v: base64.b64encode(v).decode('ascii')
    return 'SCRAM-SHA-256$4096:'+b(salt)+'$'+b(hashlib.sha256(client).digest())+':'+b(server)

def space():
    for attempt in range(3):
        try:
            root,vol=map(int,remote("mountpoint -q /mnt/pgdata && df -B1 --output=avail / /mnt/pgdata | tail -2").split())
            break
        except (OSError,urllib.error.URLError):
            if attempt==2:
                raise
            time.sleep(3)
    if root<16*GIB or vol<10*GIB or shutil.disk_usage(ROOT).free<6*GIB:
        raise RuntimeError('capacity guard')

def capture():
    space()
    if shutil.disk_usage(ROOT).free<28*GIB:
        raise RuntimeError('insufficient capture reserve')
    stamp=dt.datetime.now(dt.timezone.utc).strftime('%Y%m%dT%H%M%SZ')
    dest=ROOT/stamp
    identity=sql("""SELECT system_identifier,current_setting('server_version_num')::int/10000,
      pg_is_in_recovery(),oid,pg_tablespace_location(oid) FROM pg_control_system(),pg_tablespace
      WHERE spcname='vol_pgdata';""")
    if identity != SYSTEM+'|16|f|'+OID+'|/mnt/pgdata/pg16_tblspc':
        raise RuntimeError('unexpected source '+identity)
    if sql("SELECT count(*) FROM pg_tablespace WHERE oid>=16384;")!='1':
        raise RuntimeError('review changed tablespace inventory')
    if sql("SELECT count(*) FROM pg_stat_progress_basebackup;")!='0':
        raise RuntimeError('another base backup is running')
    dest.mkdir()
    (dest/'source.txt').write_text(identity+'\n'+sql("""select oid,spcname,pg_tablespace_location(oid) from pg_tablespace;
        select datname,oid from pg_database;
        select clock_timestamp(),pg_current_wal_lsn(),pg_database_size('marketlens');
        select edition,tracked,seen_7d from wc.home_activity_stats order by edition;
        select src, sum(examined),sum(bound) from wc.binding_slice group by src order by src;""")+'\n')
    cfg=remote("set -eo pipefail; tar -C / -czf - etc/postgresql/16/replica etc/systemd/system/postgresql@16-replica.service.d etc/fstab | base64 -w0")
    (dest/'config.tgz').write_bytes(base64.b64decode(cfg,validate=True))
    account='wc_backup_'+secrets.token_hex(6)
    pwd=secrets.token_urlsafe(36)
    until=(dt.datetime.now(dt.timezone.utc)+dt.timedelta(hours=5)).isoformat()
    start=time.monotonic()
    lowered=False
    print(stamp,identity,account,flush=True)
    proc=None
    try:
        sql("CREATE ROLE "+account+" LOGIN REPLICATION CONNECTION LIMIT 2 PASSWORD '"+verifier(pwd)+"' VALID UNTIL '"+until+"';")
        env=dict(os.environ,PGPASSWORD=pwd,PGAPPNAME='wc-local-backup',PGCONNECT_TIMEOUT='15',PGSSLMODE='disable')
        args=['-h','127.0.0.1','-p','47616','-U',account,'-w']
        check=subprocess.check_output([BIN/'psql.exe',*args,'-XAt','-d','replication=1 dbname=replication','-c','IDENTIFY_SYSTEM'],env=env)
        if check.decode().split('|')[0]!=SYSTEM:
            raise RuntimeError('forward not pointing at production')
        print('source verified, starting spread checkpoint',flush=True)
        with (dest/'capture.log').open('xb') as log:
            proc=subprocess.Popen([BIN/'pg_basebackup.exe',*args,'-D',dest/'pg','-Ft','-Xstream',
                '-Z','server-zstd:1','--manifest-checksums=SHA256','--max-rate=24M',
                '--checkpoint=spread','--label=wc-go-'+stamp,'--verbose'],env=env,
                stdout=log,stderr=subprocess.STDOUT)
        while proc.poll() is None:
            try:
                proc.wait(30)
            except subprocess.TimeoutExpired:
                space()
                if time.monotonic()-start>5*3600:
                    raise RuntimeError('capture exceeded five hours')
                if not lowered:
                    pid=sql("SELECT pid FROM pg_stat_progress_basebackup JOIN pg_stat_activity USING(pid) WHERE usename='"+account+"';")
                    if re.fullmatch('[0-9]+',pid):
                        remote(f'test "$(cat /proc/{pid}/comm)" = postgres && renice 12 -p {pid} && ionice -c3 -p {pid}')
                        lowered=True
                print(dt.datetime.now(dt.timezone.utc).isoformat(),[(f.name,f.stat().st_size) for f in (dest/'pg').glob('*')],flush=True)
        if proc.returncode:
            raise RuntimeError('pg_basebackup failed')
    finally:
        if proc and proc.poll() is None:
            proc.terminate()
            proc.wait(30)
        for attempt in range(4):
            try:
                sql("DROP ROLE IF EXISTS "+account+';')
                break
            except (OSError,RuntimeError):
                if attempt==3:
                    raise
                time.sleep(5)
    for n in ['base.tar.zst',OID+'.tar.zst','pg_wal.tar','backup_manifest']:
        if not (dest/'pg'/n).stat().st_size:
            raise RuntimeError('empty '+n)
    with (dest/'SHA256SUMS').open('x') as out:
        for f in [dest/'config.tgz',dest/'source.txt',*sorted((dest/'pg').iterdir())]:
            with f.open('rb') as inp:
                print(hashlib.file_digest(inp,'sha256').hexdigest(),f.relative_to(dest).as_posix(),sep='  ',file=out)
    print(stamp,'captured, pending verification',flush=True)
    return stamp

if __name__=='__main__':
    capture()
