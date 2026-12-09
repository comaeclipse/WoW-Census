#!/usr/bin/env python3
"""Export targets, fetch into a durable local archive, then import without API calls."""
import argparse
from concurrent.futures import ThreadPoolExecutor, wait, FIRST_COMPLETED
from datetime import datetime, timezone
import hashlib
import json
from pathlib import Path
import runpy
import sqlite3
import time

import psycopg2
from psycopg2.extras import Json

A = runpy.run_path(str(Path(__file__).with_name('sync-forever-armory.py')))


def archive(path):
    db = sqlite3.connect(path)
    db.execute('PRAGMA journal_mode=WAL')
    db.execute('CREATE TABLE IF NOT EXISTS targets(region TEXT, name TEXT, slug TEXT, result TEXT, PRIMARY KEY(region,name))')
    return db


def export_targets(args):
    # Read only: exporting must neither reserve nor mutate the production queue.
    db = archive(args.file)
    with psycopg2.connect(args.dsn) as conn:
        conn.set_session(readonly=True)
        with conn.cursor() as cur:
            cur.execute("SET LOCAL statement_timeout='2min'")
            cur.execute("SET LOCAL work_mem='16MB'")
            sources = (
                "SELECT region,name,slug FROM marketlens_import.forever_armory_candidates WHERE region=%s",
                "SELECT region,full_name AS name,slug FROM marketlens_import.forever_armory_profiles WHERE region=%s",
                "SELECT region,name,lower(replace(name,' ','-')) AS slug FROM marketlens_import.external_verified_characters WHERE region=%s AND level>=10",
                "SELECT lower(substring(realm from '^CAMWOW (US|EU|KR|TW)')) AS region,name,lower(replace(name,' ','-')) AS slug FROM marketlens_import.characters WHERE source_game='forever' AND realm LIKE 'CAMWOW '||upper(%s)||'%%%%' AND name LIKE '%%%% %%%%' AND level>=10",
            )
            rows = []
            for index,region in enumerate(A['REGIONS']):
                share = args.limit // 4 + (index < args.limit % 4)
                seen = set()
                for source in sources:
                    if len(seen) >= share:
                        break
                    # LIMIT is inside each source query: do not sort the entire multi-million-name inventory.
                    cur.execute("SELECT i.region,i.name,i.slug FROM (" + source + """
                      ) i WHERE i.name<>'' AND i.slug<>''
                        AND NOT EXISTS (SELECT 1 FROM marketlens_import.forever_armory_profiles p
                          WHERE p.region=i.region AND lower(p.full_name)=lower(i.name)
                            AND p.fetched_at>=now()-(%s * interval '1 hour'))
                        AND NOT EXISTS (SELECT 1 FROM marketlens_import.forever_armory_candidates c
                          WHERE c.region=i.region AND lower(c.name)=lower(i.name) AND c.next_attempt_at>now())
                      LIMIT %s""", (region,args.max_age,share))
                    for row in cur.fetchall():
                        key = row[1].casefold()
                        if key not in seen and len(seen) < share:
                            rows.append(row)
                            seen.add(key)
    with db:
        db.executemany('INSERT OR IGNORE INTO targets(region,name,slug) VALUES (?,?,?)', rows)
    print(f'Exported {len(rows)} eligible targets to {args.file}')
    db.close()


def fetch(args):
    db = archive(args.file)
    api = A['Blizzard'](args.rate)
    deadline = time.monotonic() + args.hours * 3600
    # Bounded futures; each completed response is committed before submitting more work.
    rows = iter(db.execute('SELECT region,name,slug FROM targets WHERE result IS NULL ORDER BY name,region').fetchall())
    def get(row):
        result = A['fetch_character'](api, row, {'all'})
        result['fetched_at'] = datetime.now(timezone.utc).isoformat()
        return result
    with ThreadPoolExecutor(max_workers=args.workers) as pool:
        pending = {}
        def submit():
            row = next(rows, None)
            if row is not None:
                pending[pool.submit(get,row)] = row
        for _ in range(args.workers):
            submit()
        while pending:
            done,_ = wait(pending,return_when=FIRST_COMPLETED)
            for future in done:
                row = pending.pop(future)
                result = future.result()
                with db:
                    db.execute('UPDATE targets SET result=? WHERE region=? AND name=?',
                               (json.dumps(result,ensure_ascii=False),row[0],row[1]))
                print(f'{row[0]} {row[1]}: {result["status"]}',flush=True)
                if time.monotonic() < deadline:
                    submit()
    db.execute('PRAGMA wal_checkpoint(TRUNCATE)')
    db.close()


def import_archive(args):
    db = archive(args.file)
    for (raw,) in db.execute('SELECT result FROM targets WHERE result IS NOT NULL'):
        result = json.loads(raw)
        observed = datetime.fromisoformat(result['fetched_at'])
        if observed.tzinfo is None or result['region'] not in A['REGIONS']:
            raise ValueError('Archive must contain timezone-aware fetch times and valid regions')
        if result['status'] == 200 and not (result.get('profile') or {}).get('id'):
            raise ValueError('Successful archive response is missing its character ID')
    conn = psycopg2.connect(args.dsn)
    # Reacquire the session lock after reconnecting as well.
    def lock_import(connection):
        with connection.cursor() as cur:
            cur.execute("SELECT pg_try_advisory_lock(hashtext('forever-armory-batch-import'))")
            if not cur.fetchone()[0]:
                raise RuntimeError('Another Forever archive import is running')
        connection.commit()
    lock_import(conn)
    with conn,conn.cursor() as cur:
        cur.execute("INSERT INTO marketlens_import.forever_armory_runs(requested,options) VALUES (%s,%s) RETURNING run_id",
                    (db.execute('SELECT count(*) FROM targets WHERE result IS NOT NULL').fetchone()[0],
                     Json({'source':'local-archive','file':Path(args.file).name})))
        run_id = cur.fetchone()[0]
    stats = dict(ok=0,not_found=0,failed=0,superseded=0,endpoint_failures=0,skipped=0)
    for (raw,) in db.execute('SELECT result FROM targets WHERE result IS NOT NULL ORDER BY region,name'):
        result = json.loads(raw)
        key = 'archive-result:' + hashlib.sha256(raw.encode()).hexdigest()
        def save(cur):
            cur.execute("SELECT pg_advisory_xact_lock(hashtext('forever-armory-write'))")
            cur.execute("INSERT INTO marketlens_import.forever_armory_state(key,value) VALUES (%s,%s) ON CONFLICT DO NOTHING RETURNING key",
                        (key,str(run_id)))
            if not cur.fetchone():
                return 'skipped',0
            cur.execute("""INSERT INTO marketlens_import.forever_armory_candidates(region,name,slug,discovery_source)
                VALUES (%s,%s,%s,'local-archive') ON CONFLICT DO NOTHING""",
                        (result['region'],result['name'],result['slug']))
            return A['store_result'](cur,run_id,result,7)
        conn,(state,failures) = A['transaction_retry'](conn,args.dsn,save,on_reconnect=lock_import)
        stats[state] += 1
        stats['endpoint_failures'] += failures
    with conn,conn.cursor() as cur:
        cur.execute("UPDATE marketlens_import.forever_armory_runs SET finished_at=now(),fetched=%s,not_found=%s,failed=%s,endpoint_failures=%s WHERE run_id=%s",
                    (stats['ok'],stats['not_found'],stats['failed'],stats['endpoint_failures'],run_id))
    if not args.no_reconcile:
        rec = runpy.run_path(str(Path(__file__).with_name('reconcile-forever-characters-pg.py')))
        with conn:
            reconciled = rec['reconcile'](conn)
            print('RECONCILED',reconciled)
            if reconciled.get('rowsUpdated') or reconciled.get('blizzardSightings'):
                stats['reconciled_changes'] = True
    conn.close()
    db.close()
    print(json.dumps(stats))
    print('CHANGED sources=forever' if sum(stats[k] for k in ('ok','not_found','failed')) or stats.get('reconciled_changes') else 'UNCHANGED')


def main():
    p = argparse.ArgumentParser(description=__doc__)
    p.add_argument('mode',choices=('export','fetch','import'))
    p.add_argument('file',help='SQLite batch archive; keep it to resume or retry')
    p.add_argument('--dsn',default=A['DEFAULT_DSN'])
    p.add_argument('--limit',type=int,default=100000)
    p.add_argument('--max-age',type=int,default=24)
    p.add_argument('--hours',type=float,default=8)
    p.add_argument('--rate',type=float,default=5,help='requests per second per Blizzard key')
    p.add_argument('--workers',type=int,default=10)
    p.add_argument('--no-reconcile',action='store_true')
    p.add_argument('--archive',help=argparse.SUPPRESS)
    args = p.parse_args()
    if min(args.limit,args.hours,args.rate,args.workers)<=0:
        p.error('limit, hours, rate and workers must be positive')
    {'export':export_targets,'fetch':fetch,'import':import_archive}[args.mode](args)


if __name__ == '__main__':
    main()
