#!/usr/bin/env python3
"""Merge locally fetched response bundles next to PostgreSQL, without API calls."""
import argparse
from collections import Counter
from datetime import datetime,timezone
import gzip
import hashlib
import json
from pathlib import Path
import runpy
import time

import psycopg2
from psycopg2.extras import Json


def wait_for_ingestion(conn, progress, batch=()):
    """Yield between committed historical batches on Go. Hold no row locks."""
    if str(conn.info.port) != '5433':
        return
    # Throttle only historical bursts when arrivals have outrun the change
    # worker for an hour. The indexed oldest ticket avoids counting the queue.
    # Leave live API work, R2, and mixed batches on their normal schedule.
    now = datetime.now(timezone.utc)
    historical = batch and all(
        (now - datetime.fromisoformat(row['fetched_at'])).total_seconds() >= 86400
        for _, row in batch)
    if historical:
        with conn, conn.cursor() as cur:
            cur.execute("""SELECT coalesce((SELECT queued_at<now()-interval '1 hour'
                FROM wc.binding_review WHERE reason='pending'
                ORDER BY queued_at,src LIMIT 1),false)""")
            behind = cur.fetchone()[0]
        if behind:
            # Eight-key pages sustained about 20 decisions/s including timer
            # waits. Cap each historical uploader at 16 responses/s under pressure.
            time.sleep(len(batch)/16)
    while True:
        with conn, conn.cursor() as cur:
            cur.execute("""SELECT EXISTS (SELECT 1 FROM wc.feed_pending OFFSET 511 LIMIT 1)
               OR EXISTS (SELECT FROM wc.feed_consumer c WHERE c.enabled AND
                 (SELECT changed_at FROM wc.feed_pending WHERE consumer=c.name
                  ORDER BY changed_at LIMIT 1)<now()-interval '2 minutes')
               OR EXISTS (SELECT FROM wc.job WHERE name='ingest_submissions' AND enabled
                  AND last_error LIKE 'deferred by resource guard:%')""")
            busy = cur.fetchone()[0]
        if not busy:
            return
        print('DEFER historical bundle for foreground ingestion', flush=True)
        progress()
        time.sleep(20)


def main():
    p=argparse.ArgumentParser(description=__doc__)
    p.add_argument('bundle',type=Path)
    p.add_argument('--state',type=Path,required=True)
    p.add_argument('--dsn',default='dbname=marketlens user=postgres')
    p.add_argument('--no-reconcile',action='store_true')
    p.add_argument('--reconcile-sources',nargs='*',default=())
    args=p.parse_args()
    tools=Path(__file__).resolve().parent
    w=runpy.run_path(str(tools/'character-workspace.py'))
    conn=psycopg2.connect(args.dsn,application_name='wowcensus-character-bundle')
    counts=Counter();regions=Counter();sources=set();forever_run=None;processed=0
    state=dict(phase='merging',processed=0,results={})
    def progress():
        state.update(processed=processed,results=dict(counts),updated_at=datetime.now(timezone.utc).isoformat())
        temp=args.state.with_suffix('.tmp');temp.write_text(json.dumps(state,indent=2));temp.replace(args.state)
    try:
        with conn.cursor() as cur:
            cur.execute("SELECT pg_try_advisory_lock(hashtext('character-workspace-push'))")
            if not cur.fetchone()[0]:raise RuntimeError('Another character push holds the server lock')
        conn.commit();progress()
        with gzip.open(args.bundle,'rt',encoding='utf-8') as stream:
            while True:
                batch=[]
                for _ in range(100):
                    line=stream.readline()
                    if not line:break
                    item=json.loads(line);raw=item['payload']
                    if hashlib.sha256(raw.encode()).hexdigest()!=item['sha256']:raise ValueError('Bundle checksum mismatch')
                    result=json.loads(raw)
                    # Sidecar is transport metadata; the original response hash
                    # remains unchanged for existing outbox/receipt identities.
                    if item.get('cleanup_evidence') is not None:
                        result['cleanup_evidence']=w['C']['merge'](result.get('cleanup_evidence'),item['cleanup_evidence'])
                    if result['source'] not in (*w['S']['SOURCES'],'forever') or result['region'] not in w['F']['REGIONS']:
                        raise ValueError('Invalid edition or region')
                    if datetime.fromisoformat(result['fetched_at']).tzinfo is None:raise ValueError('Timestamp requires a timezone')
                    batch.append((item['sha256'],result))
                if not batch:break
                wait_for_ingestion(conn,progress,batch)
                for attempt in range(10):
                    local_counts=Counter();local_regions=Counter();local_sources=set()
                    batch_forever_run=forever_run
                    try:
                        with conn,conn.cursor() as cur:
                            cur.execute("SET LOCAL lock_timeout='45s'")
                            if any(r['source']=='forever' and r.get('kind')!='cleanup_evidence' for _,r in batch):
                                cur.execute("SELECT pg_advisory_xact_lock(hashtext('forever-armory-write'))")
                                if batch_forever_run is None:
                                    cur.execute('INSERT INTO marketlens_import.forever_armory_runs(requested,options) VALUES (0,%s) RETURNING run_id',
                                                (Json({'source':'local-character-bundle','file':args.bundle.name}),))
                                    batch_forever_run=cur.fetchone()[0]
                            for digest,result in batch:
                                source=result['source']
                                if result.get('kind')!='cleanup_evidence':local_sources.add(source)
                                cur.execute('''INSERT INTO marketlens_import.character_pull_receipts
                                  (sha256,source_game,region,fetched_at,provenance,character_id) VALUES (%s,%s,%s,%s,%s,%s)
                                  ON CONFLICT DO NOTHING RETURNING sha256''',
                                  (digest,source,result['region'],result['fetched_at'],Json(result.get('discovery_refs',[])),(result.get('profile') or {}).get('id')))
                                if not cur.fetchone():
                                    if source=='forever':w['C']['remote_record'](cur,result)
                                    outcome='already_received'
                                else:
                                    outcome=w['apply_response'](cur,result,batch_forever_run)
                                    if source=='forever' and outcome=='ok':
                                        cur.execute('SELECT fetched_at FROM marketlens_import.forever_armory_profiles WHERE region=%s AND character_id=%s',
                                                    (result['region'],result['profile']['id']))
                                        saved=cur.fetchone()
                                        if not saved or saved[0]<datetime.fromisoformat(result['fetched_at']):raise RuntimeError('Profile verification failed')
                                local_counts[outcome]+=1;local_regions[source]+=1
                        forever_run=batch_forever_run
                        break
                    except (psycopg2.errors.LockNotAvailable,psycopg2.errors.DeadlockDetected) as error:
                        if attempt==9:raise
                        wait_s=min(15,2*(attempt+1))
                        print(f'LOCK_RETRY batch@{processed} attempt={attempt+1} wait={wait_s}s: {type(error).__name__}',flush=True)
                        time.sleep(wait_s)
                counts.update(local_counts);regions.update(local_regions);sources.update(local_sources)
                processed+=len(batch);progress()
                if processed%1000==0:print('COMMITTED',processed,dict(counts),flush=True)
        if forever_run:
            with conn,conn.cursor() as cur:
                cur.execute('''UPDATE marketlens_import.forever_armory_runs SET finished_at=now(),
                  requested=%s,fetched=(SELECT count(*) FROM marketlens_import.forever_armory_profiles WHERE run_id=%s),options=options||%s
                  WHERE run_id=%s''',(regions['forever'],forever_run,Json({'bundle_results':dict(counts)}),forever_run))
        if args.no_reconcile:
            state.update(phase='complete',sources=[]);progress()
        else:
            reconcile_targets=sorted(set(sources)|set(args.reconcile_sources))
            state['phase']='reconciling';progress()
            for source in reconcile_targets:
                wait_for_ingestion(conn,progress)
                rec=runpy.run_path(str(tools/('reconcile-forever-characters-pg.py' if source=='forever' else 'reconcile-armory-characters-pg.py')))
                with conn:
                    result=rec['reconcile'](conn) if source=='forever' else rec['reconcile'](conn,sources=(source,))
                print('RECONCILED',source,result,flush=True)
            state.update(phase='complete',sources=reconcile_targets);progress()
    except Exception as error:
        if not conn.closed:
            conn.rollback()
        state.update(phase='failed',error=type(error).__name__+': '+str(error));progress();raise
    finally:conn.close()


if __name__=='__main__':main()
