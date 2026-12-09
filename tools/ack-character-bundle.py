#!/usr/bin/env python3
"""Clear local payloads only after a completed merge and matching production receipts."""
import argparse
from datetime import datetime,timezone
import gzip
import hashlib
import json
from pathlib import Path
import runpy
import shlex
from types import SimpleNamespace

import psycopg2


def main():
    p=argparse.ArgumentParser(description=__doc__)
    p.add_argument('manifest',type=Path)
    p.add_argument('--remote-state',required=True)
    args=p.parse_args()
    tools=Path(__file__).resolve().parent
    w=runpy.run_path(str(tools/'character-workspace.py'))
    il=runpy.run_path(str(tools/'import-live.py'));live=il['DaemonLive']()
    result=live.call('POST','/live/run',{'command':'cat '+shlex.quote(args.remote_state),'timeout_s':15})
    if result['code']!=0:raise RuntimeError('Cannot read completed merge state')
    remote=json.loads(result['output'])
    manifest=json.loads(args.manifest.read_text());root=Path(manifest['run_dir'])
    if hashlib.sha256((root/'responses.jsonl.gz').read_bytes()).hexdigest()!=manifest['bundle_sha256']:
        raise RuntimeError('Local bundle checksum changed; payloads retained')
    if remote.get('phase')!='complete' or remote.get('processed')!=manifest['records']:
        raise RuntimeError('Remote merge/reconciliation has not completed')
    keys=[]
    with gzip.open(root/'responses.jsonl.gz','rt',encoding='utf-8') as stream:
        for line in stream:keys.append(json.loads(line)['sha256'])
    conn=psycopg2.connect(f'host=127.0.0.1 port={live.port} dbname=marketlens user=wowcensus',password=live.password)
    conn.set_session(readonly=True)
    received=set()
    with conn,conn.cursor() as cur:
        for index in range(0,len(keys),1000):
            cur.execute('SELECT sha256 FROM marketlens_import.character_pull_receipts WHERE sha256=ANY(%s)',(keys[index:index+1000],))
            received.update(row[0] for row in cur)
    conn.close()
    if received!=set(keys):raise RuntimeError('Missing remote receipts; local payloads retained')
    lock=w['command_lock'](SimpleNamespace(mode='push',source='forever',db=w['DEFAULT_DB']))
    db=w['open_db'](w['DEFAULT_DB'])
    try:
        db.execute('BEGIN IMMEDIATE')
        now=datetime.now(timezone.utc).isoformat()
        db.executemany('UPDATE outbox SET payload=NULL,delivered_at=coalesce(delivered_at,?) WHERE sha256=?',[(now,key) for key in keys])
        dirty=set(w['checkpoint'](db,'needs-reconcile') or [])
        dirty-=set(remote['sources']);w['set_checkpoint'](db,'needs-reconcile',sorted(dirty))
        db.commit()
        db.execute('PRAGMA wal_checkpoint(TRUNCATE)')
    finally:db.close();lock.close()
    report=dict(phase='complete',acknowledged=len(keys),sources=manifest['counts'],finished_at=now,remote=remote)
    (root/'acknowledgement.json').write_text(json.dumps(report,indent=2))
    base=w['DEFAULT_DB'].parent
    for pointer,source in [('latest-burst.json','forever'),('latest-hardcore-burst.json','hardcore'),('latest-all-editions-burst.json','all')]:
        if source=='all' and manifest.get('source_scope')!='all':continue
        if source!='all' and source not in manifest['counts']:continue
        path=base/pointer
        if not path.exists():continue
        statepath=Path(json.loads(path.read_text())['run_dir'])/'state.json'
        state=json.loads(statepath.read_text())
        # Live runners publish and mark their own completion after this child exits.
        if state.get('phase') not in ('needs-attention','recovering-via-server-bundle'):continue
        if manifest.get('created_at') and state.get('started_at','')>manifest['created_at']:continue
        state.update(phase='complete',push_exit=0,finished_at=now,recovery_acknowledgement=str(root/'acknowledgement.json'))
        statepath.write_text(json.dumps(state,indent=2))
    print(json.dumps(report,indent=2))


if __name__=='__main__':main()
