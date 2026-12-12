#!/usr/bin/env python3
"""Selective collection rollout/rollback; invoke under MCP data-refresh lock.

The manifest pins the currently deployed worker and every candidate artifact.
Only 1034/2041 are applied. Source/aggregate writers are briefly stopped during
queue handoff; receipts, input spools and pending versions remain durable.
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
TARGET = Path('/srv/wcstaging/wcworker')
BACKUP = ROOT / 'wcworker.before-collection'
PSQL = ['sudo','-u','postgres','psql','-XqAt','-p','5433','-d','marketlens','-v','ON_ERROR_STOP=1']
UNITS = ['wcstaging-worker','wcingest']
START_FLOOR = 12 * 2**30
EXTRA_RESERVE = 128 * 2**20

def sha(path):
    return hashlib.sha256(Path(path).read_bytes()).hexdigest()

def sql(body):
    return subprocess.run(PSQL,input=body,text=True,capture_output=True,check=True).stdout.strip()

def free():
    stat=os.statvfs('/var/lib/postgresql')
    return stat.f_bavail*stat.f_frsize

def quote(value):
    return "'"+value.replace("'","''")+"'"

def replace(source):
    nxt=TARGET.with_suffix('.next')
    shutil.copy2(source,nxt)
    shutil.chown(nxt,'postgres','postgres')
    os.chmod(nxt,0o755)
    os.replace(nxt,TARGET)

def rollback_queue():
    sql((ROOT/'rollback-collection-reconcile.sql').read_text())

def main():
    parser=argparse.ArgumentParser()
    parser.add_argument('--rollback',action='store_true')
    args=parser.parse_args()
    manifest=json.loads((ROOT/'manifest.json').read_text())
    for name,digest in manifest['files'].items():
        if sha(ROOT/name)!=digest:
            raise SystemExit('Artifact checksum mismatch: '+name)
    expected=manifest['files']['wcworker-collection'] if args.rollback else manifest['expected_live_worker']
    if sha(TARGET)!=expected:
        raise SystemExit('Deployed worker changed; refusing to replace unreviewed binary')
    if args.rollback and (not BACKUP.exists() or sha(BACKUP)!=manifest['expected_live_worker']):
        raise SystemExit('Verified rollback worker unavailable')
    active={unit:subprocess.run(['systemctl','is-active','--quiet',unit]).returncode==0 for unit in UNITS}
    owners=[]
    for unit in UNITS:
        pid=subprocess.check_output(['systemctl','show',unit,'-p','MainPID','--value'],text=True).strip()
        owners.append(socket.gethostname()+':'+pid)
    before={'at':time.time(),'free_bytes':free(),'worker_sha256':sha(TARGET),
            'queue':json.loads(sql("SELECT coalesce(json_agg(p),'[]') FROM wc.feed_pending p WHERE consumer='census' AND kind='collection'")),
            'cursor':json.loads(sql("SELECT coalesce(json_agg(c),'[]') FROM wc.census_collection_cursor c"))}
    (ROOT/('rollback-before.json' if args.rollback else 'deploy-before.json')).write_text(json.dumps(before,indent=2))
    changed=False
    try:
        # Stopping the old aggregate worker cancels its queries and releases any
        # temp files. The unchanged start guard is checked AFTER cancellation.
        subprocess.run(['systemctl','stop','wcstaging-worker'],check=True)
        if not args.rollback and free()<START_FLOOR+EXTRA_RESERVE:
            raise SystemExit('Start guard plus 128 MiB deployment reserve unavailable')
        subprocess.run(['systemctl','stop','wcingest'],check=True)
        sql("BEGIN; SET LOCAL lock_timeout='500ms'; SET LOCAL statement_timeout='3500ms';"
            "UPDATE wc.job SET lease_owner=NULL,lease_until=NULL,next_run=least(next_run,now()) WHERE lease_owner IN ("+','.join(map(quote,owners))+");"
            "UPDATE wc.feed_pending SET lease_owner=NULL,lease_until=NULL,claimed_version=NULL WHERE lease_owner IN ("+','.join(map(quote,owners))+");COMMIT;")
        if args.rollback:
            rollback_queue()
            replace(BACKUP)
        else:
            if BACKUP.exists():
                if sha(BACKUP)!=expected: raise RuntimeError('Existing rollback artifact differs')
            else:
                os.link(TARGET,BACKUP) # same filesystem; rollback bytes already exist
            for name in ['1034_collection_reconcile.sql','2041_collection_scope_feed.sql']:
                version,label=name[:-4].split('_',1)
                checksum=manifest['files'][name]
                previous=sql('SELECT checksum FROM wc.schema_migrations WHERE version='+version)
                if previous and previous!=checksum: raise RuntimeError('Installed migration differs: '+name)
                if not previous:
                    sql("BEGIN; SET LOCAL lock_timeout='500ms'; SET LOCAL statement_timeout='3500ms';"
                        "SELECT pg_advisory_xact_lock(hashtextextended('wc:migrate',0));"+
                        (ROOT/name).read_text()+
                        "\nINSERT INTO wc.schema_migrations(version,name,checksum) VALUES("+version+','+quote(label)+','+quote(checksum)+');COMMIT;')
                    changed=True
            # A previous rollback deliberately restores the old subscription.
            # Re-activation is an explicit atomic queue handoff, not a schema
            # reapply or a deletion of pending changes.
            if sql("SELECT 'collection'=ANY(kinds) FROM wc.feed_consumer WHERE name='census'")=='t':
                sql("BEGIN; SET LOCAL lock_timeout='500ms'; SET LOCAL statement_timeout='3500ms';"
                    "LOCK TABLE wc.feed_pending IN SHARE ROW EXCLUSIVE MODE NOWAIT;"
                    "UPDATE wc.feed_consumer SET enabled=(SELECT enabled FROM wc.feed_consumer WHERE name='census') WHERE name='census_collections';"
                    "UPDATE wc.feed_consumer SET kinds=array_remove(kinds,'collection') WHERE name='census';"
                    "INSERT INTO wc.feed_pending AS p(consumer,kind,edition,key,version,changed_at) SELECT 'census_collections',kind,edition,key,version,changed_at FROM wc.feed_pending WHERE consumer='census' AND kind='collection' "
                    "ON CONFLICT(consumer,kind,edition,key) DO UPDATE SET version=greatest(p.version,excluded.version)+1,changed_at=least(p.changed_at,excluded.changed_at),lease_owner=NULL,lease_until=NULL,claimed_version=NULL;"
                    "DELETE FROM wc.feed_pending WHERE consumer='census' AND kind='collection';"
                    "UPDATE wc.census_collection_cursor SET phase='legacy',after_key=NULL,after=0,definition=NULL,started_at=clock_timestamp();COMMIT;")
            replace(ROOT/'wcworker-collection')
        changed=True
    except BaseException:
        if changed and not args.rollback:
            rollback_queue()
            replace(BACKUP)
        raise
    finally:
        for unit in reversed(UNITS):
            if active[unit]: subprocess.run(['systemctl','start',unit],check=True)
    for _ in range(30):
        try:
            with urllib.request.urlopen('http://127.0.0.1:8094/metrics',timeout=2) as response:
                if response.status==200: break
        except OSError:
            time.sleep(.5)
    else:
        if not args.rollback:
            # Queue schema rollback requires BOTH writers stopped again.
            subprocess.run(['systemctl','stop',*UNITS],check=True)
            try:
                rollback_queue();replace(BACKUP)
            finally:
                for unit in reversed(UNITS):
                    if active[unit]:subprocess.run(['systemctl','start',unit],check=True)
        raise SystemExit('Worker readiness failed; original worker/queue restored')
    print(json.dumps({'rollback':args.rollback,'source_commit':manifest['source_commit'],
                      'worker_sha256':sha(TARGET),'free_bytes':free(),'backup':str(BACKUP)}))

if __name__=='__main__':main()
