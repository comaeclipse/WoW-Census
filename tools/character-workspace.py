#!/usr/bin/env python3
"""Lean local character inventory, offline collectors, and acknowledged production pushes."""
from __future__ import annotations

import argparse
from concurrent.futures import ThreadPoolExecutor
from datetime import datetime, timezone, timedelta
import hashlib
import json
import os
from pathlib import Path
import runpy
import sqlite3
import time
import urllib.parse
from types import SimpleNamespace

import psycopg2
from psycopg2.extras import Json

TOOLS = Path(__file__).resolve().parent
S = runpy.run_path(str(TOOLS / 'sync-character-armory.py'))
F = runpy.run_path(str(TOOLS / 'sync-forever-armory.py'))
G = runpy.run_path(str(TOOLS / 'sync-guild-activity.py'))
C = runpy.run_path(str(TOOLS / 'character-cleanup.py'))
DEFAULT_DB = Path.home() / 'Documents/MarketLensData/characters/characters.sqlite'
LOCAL_DSN = 'host=127.0.0.1 port=5433 dbname=marketlens_local user=skarz'


def stamp(value=None):
    return (value or datetime.now(timezone.utc)).astimezone(timezone.utc).isoformat()


def open_db(path):
    path = Path(path)
    path.parent.mkdir(parents=True, exist_ok=True)
    db = sqlite3.connect(path, timeout=30)
    db.execute('PRAGMA journal_mode=WAL')
    db.execute('PRAGMA synchronous=FULL')
    db.executescript('''
      CREATE TABLE IF NOT EXISTS characters (
        source TEXT NOT NULL, region TEXT NOT NULL, realm_key TEXT NOT NULL, name_key TEXT NOT NULL,
        realm TEXT NOT NULL, name TEXT NOT NULL, character_id INTEGER, level INTEGER, guild TEXT,
        census_at INTEGER, login_at INTEGER, profile_at TEXT, next_attempt TEXT,
        status INTEGER, origin TEXT NOT NULL,
        PRIMARY KEY(source,region,realm_key,name_key)
      ) WITHOUT ROWID;
      CREATE TABLE IF NOT EXISTS checkpoints(key TEXT PRIMARY KEY,value TEXT NOT NULL);
      CREATE TABLE IF NOT EXISTS outbox (
        sha256 TEXT PRIMARY KEY, source TEXT NOT NULL, payload TEXT, collected_at TEXT NOT NULL,
        delivered_at TEXT
      );
      CREATE INDEX IF NOT EXISTS pending_outbox ON outbox(collected_at) WHERE payload IS NOT NULL;
      CREATE TABLE IF NOT EXISTS discoveries (
        source TEXT,region TEXT,realm_key TEXT,name_key TEXT,ref TEXT,discovered_at TEXT,
        PRIMARY KEY(source,region,realm_key,name_key,ref)
      ) WITHOUT ROWID;
      CREATE TABLE IF NOT EXISTS unresolved (
        game TEXT,source TEXT,character_key TEXT,realm TEXT,name TEXT,last_seen INTEGER,
        PRIMARY KEY(game,source,character_key)
      ) WITHOUT ROWID;
    ''')
    C['schema'](db)
    return db


def command_lock(args):
    """Prevent competing workers for the same collection/checkpoint; OS releases on exit."""
    mode = args.mode + ('-remote' if args.mode=='seed-census' and args.remote else '')
    if args.mode=='fetch':
        mode += '-'+args.source
    args.db.parent.mkdir(parents=True,exist_ok=True)
    lock = open(args.db.with_suffix('.'+mode+'.lock'),'a+b')
    lock.seek(0,2)
    if not lock.tell():
        lock.write(b'0')
        lock.flush()
    lock.seek(0)
    try:
        if os.name=='nt':
            import msvcrt
            msvcrt.locking(lock.fileno(),msvcrt.LK_NBLCK,1)
        else:
            import fcntl
            fcntl.flock(lock.fileno(),fcntl.LOCK_EX|fcntl.LOCK_NB)
    except OSError:
        lock.close()
        raise RuntimeError(f'Another {mode} worker is running for this workspace') from None
    return lock


UPSERT = '''INSERT INTO characters(source,region,realm_key,name_key,realm,name,character_id,
  level,guild,census_at,login_at,profile_at,origin) VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?)
  ON CONFLICT(source,region,realm_key,name_key) DO UPDATE SET
    character_id=CASE WHEN excluded.profile_at IS NOT NULL AND
      (characters.profile_at IS NULL OR excluded.profile_at>=characters.profile_at)
      THEN excluded.character_id ELSE characters.character_id END,
    level=CASE WHEN excluded.profile_at IS NOT NULL AND
      (characters.profile_at IS NULL OR excluded.profile_at>=characters.profile_at)
      THEN excluded.level WHEN characters.profile_at IS NULL AND
      coalesce(excluded.census_at,0)>=coalesce(characters.census_at,0)
      THEN excluded.level ELSE characters.level END,
    guild=CASE WHEN excluded.profile_at IS NOT NULL AND
      (characters.profile_at IS NULL OR excluded.profile_at>=characters.profile_at)
      THEN excluded.guild WHEN characters.profile_at IS NULL AND
      coalesce(excluded.census_at,0)>=coalesce(characters.census_at,0)
      THEN excluded.guild ELSE characters.guild END,
    census_at=max(coalesce(characters.census_at,0),coalesce(excluded.census_at,0)),
    login_at=max(coalesce(characters.login_at,0),coalesce(excluded.login_at,0)),
    profile_at=CASE WHEN excluded.profile_at IS NOT NULL AND
      (characters.profile_at IS NULL OR excluded.profile_at>=characters.profile_at)
      THEN excluded.profile_at ELSE characters.profile_at END
  WHERE (excluded.profile_at IS NOT NULL AND
    (characters.profile_at IS NULL OR excluded.profile_at>characters.profile_at))
    OR coalesce(excluded.census_at,0)>coalesce(characters.census_at,0)
    OR (characters.profile_at IS NULL AND characters.level IS NULL AND excluded.level IS NOT NULL)
'''


def identity(source, region, realm, name):
    return source,region,('' if source == 'forever' else S['slugify'](realm)),name.casefold()


def put(db, source, region, realm, name, *, cid=None, level=None, guild=None,
        census=None, login=None, fetched=None, origin='manual',track_cleanup=True):
    if region not in F['REGIONS']:
        raise ValueError(f'Unresolved or unsupported region: {region!r}')
    if not name or (source != 'forever' and not realm):
        raise ValueError('Character name and standard-edition realm are required')
    key = identity(source,region,realm,name)
    db.execute(UPSERT,(*key,realm,name,cid,level,guild,census,login,fetched,origin))
    if source=='forever' and track_cleanup and (level==1 or db.execute(
            'SELECT 1 FROM cleanup_evidence WHERE (source,region,realm_key,name_key)=(?,?,?,?)',key).fetchone()):
        C['local_record'](db,key,name,C['inventory'](level,cid,census,login,fetched))
    return key


def live_connection():
    helper = runpy.run_path(str(TOOLS / 'import-live.py'))
    live = helper['DaemonLive']()
    conn = psycopg2.connect(f'host=127.0.0.1 port={live.port} dbname=marketlens user=wowcensus',
                            password=live.password,connect_timeout=20,
                            application_name='wowcensus-character-workspace')
    return conn


def checkpoint(db,key):
    row = db.execute('SELECT value FROM checkpoints WHERE key=?',(key,)).fetchone()
    return json.loads(row[0]) if row else None


def set_checkpoint(db,key,value):
    db.execute('INSERT INTO checkpoints VALUES (?,?) ON CONFLICT(key) DO UPDATE SET value=excluded.value',
               (key,json.dumps(value)))


def seed_census(args,db):
    """Initial copy from retained local census; resume by the existing PostgreSQL primary key."""
    conn = live_connection() if args.remote else psycopg2.connect(args.dsn or LOCAL_DSN)
    conn.set_session(readonly=True,autocommit=True)
    key = 'remote-census-primary-key' if args.remote else 'census-primary-key'
    last = checkpoint(db,key) if not args.restart else None
    last = last or ['', '', '']
    count = 0
    # Each bounded query releases production table locks before local SQLite writes.
    with conn.cursor() as cur:
        cur.execute("SET lock_timeout='3s'; SET statement_timeout='60s'")
        while True:
            cur.execute('''SELECT game,source_game,character_key,
                CASE WHEN game ~ '^realm:(us|eu|kr|tw):' THEN split_part(game,':',2)
                     ELSE marketlens_import.collection_region_at(game,last_seen) END,
                realm,name,level,guild,last_seen
              FROM marketlens_import.characters
              WHERE (game,source_game,character_key)>(%s,%s,%s)
              ORDER BY game,source_game,character_key LIMIT 10000''',last)
            rows = cur.fetchall()
            if not rows:
                break
            with db:
                for game,source,ckey,region,realm,name,level,guild,seen in rows:
                    if region not in F['REGIONS']:
                        db.execute('INSERT OR REPLACE INTO unresolved VALUES (?,?,?,?,?,?)',
                                   (game,source,ckey,realm,name,seen))
                    else:
                        put(db,source,region,realm,name,level=level,guild=guild,census=seen,origin='census')
                last = list(rows[-1][:3])
                set_checkpoint(db,key,last)
            count += len(rows)
            if count % 100000 == 0:
                print(f'Census seed: {count:,} source rows committed',flush=True)
    conn.close()
    print(f'Census seed complete: {count:,} source rows this run',flush=True)


def sync_profiles(args,db):
    """Incremental compact freshness inventory; never downloads profile JSON or history."""
    conn = psycopg2.connect(args.dsn) if args.dsn else live_connection()
    conn.set_session(readonly=True)
    through = datetime.now(timezone.utc)
    watermark = 'local-profile-watermark' if args.dsn else 'remote-profile-watermark'
    since = checkpoint(db,watermark) or '1970-01-01T00:00:00+00:00'
    since = datetime.fromisoformat(since) - timedelta(minutes=5)
    queries = (
      '''SELECT source_game,region,realm_name,name,character_id,level,guild_name,
           extract(epoch FROM last_login_at)::bigint,fetched_at
         FROM marketlens_import.character_armory_profiles WHERE fetched_at>=%s AND fetched_at<=%s''',
      '''SELECT 'forever',region,'',full_name,character_id,level,guild_name,
           extract(epoch FROM last_login_at)::bigint,fetched_at
         FROM marketlens_import.forever_armory_profiles WHERE fetched_at>=%s AND fetched_at<=%s''',
    )
    with conn.cursor() as cur:
        cur.execute("SELECT to_regclass('marketlens_import.character_pull_receipts') IS NOT NULL")
        receipts = cur.fetchone()[0]
    if receipts:
        # Offline pulls may arrive hours after their fetch timestamp. Receipt time
        # catches these late writes rather than losing them behind the watermark.
        queries = tuple(query.replace('WHERE fetched_at>=%s AND fetched_at<=%s',
            '''WHERE (fetched_at>=%s OR (source_game,region,character_id) IN
               (SELECT source_game,region,character_id FROM marketlens_import.character_pull_receipts
                WHERE received_at>=%s AND received_at<=%s)) AND fetched_at<=%s''')
            if index==0 else query.replace('WHERE fetched_at>=%s AND fetched_at<=%s',
            '''WHERE (fetched_at>=%s OR (region,character_id) IN
               (SELECT region,character_id FROM marketlens_import.character_pull_receipts
                WHERE source_game='forever' AND received_at>=%s AND received_at<=%s)) AND fetched_at<=%s''')
            for index,query in enumerate(queries))
    count = 0
    for index,query in enumerate(queries):
        with conn.cursor(name=f'compact_profiles_{index}') as cur:
            cur.itersize = 5000
            cur.execute(query,(since,since,through,through) if receipts else (since,through))
            while rows := cur.fetchmany(5000):
                with db:
                    for source,region,realm,name,cid,level,guild,login,fetched in rows:
                        put(db,source,region,realm or '',name,cid=cid,level=level,guild=guild,
                            login=login,fetched=stamp(fetched),origin='production-profile')
                count += len(rows)
                if count % 100000 == 0:
                    print(f'Production freshness: {count:,} profiles committed',flush=True)
    with db:
        set_checkpoint(db,watermark,stamp(through))
    conn.close()
    print(f'{"Local" if args.dsn else "Production"} freshness complete: {count:,} profiles',flush=True)


def credentials(source):
    # Explicit runner credentials are complete; dotenv must not add a third client.
    if not any(v.strip() for k,v in os.environ.items() if k.startswith('BLIZZARD_CLIENT_ID')):
        G['load_dotenv'](TOOLS.parent / '.env')
    if not any(v.strip() for k,v in os.environ.items() if k.startswith('BLIZZARD_CLIENT_ID')):
        # Use the edition's own regional clients. Values never enter the workspace or logs.
        edition = {'classic-progression':'TBC','classic':'CLASSIC_ERA','sod':'CLASSIC_ERA',
                   'hardcore':'CLASSIC_ERA','mop-classic':'MOP'}.get(source,source.upper())
        for suffix in ('US','EU',''):
            prefix = 'WOWCENSUS_'+edition+('_'+suffix if suffix else '')
            cid,secret = os.getenv(prefix+'_CLIENT_ID'),os.getenv(prefix+'_CLIENT_SECRET')
            if cid and secret:
                out = '_'+suffix if suffix else ''
                os.environ['BLIZZARD_CLIENT_ID'+out] = cid
                os.environ['BLIZZARD_CLIENT_SECRET'+out] = secret
    return G['KeepAliveBlizzard']


def save_response(db,result):
    key = identity(result['source'],result['region'],result.get('realm',''),result['name'])
    result['discovery_refs'] = [r[0] for r in db.execute(
        'SELECT ref FROM discoveries WHERE (source,region,realm_key,name_key)=(?,?,?,?)',key)]
    source,region,realm,name = result['source'],result['region'],result.get('realm',''),result['name']
    p = result.get('profile') or {}
    when = result['fetched_at']
    key = identity(source,region,realm,name)
    with db:
        evidence=C['record_response'](db,result)
        if evidence is not None:result['cleanup_evidence']=evidence
        raw = json.dumps(result,ensure_ascii=False,sort_keys=True,separators=(',',':'))
        digest = hashlib.sha256(raw.encode()).hexdigest()
        db.execute('INSERT OR IGNORE INTO outbox VALUES (?,?,?,?,NULL)',(digest,source,raw,when))
        if result['status']==200:
            put(db,source,region,realm,name,cid=p['id'],level=p.get('level'),
                guild=(p.get('guild') or {}).get('name'),
                login=int(p['last_login_timestamp']/1000) if p.get('last_login_timestamp') else None,
                fetched=when,origin='local-profile',track_cleanup=False)
        delay = 24 if result['status']==200 else (168 if result['status'] in (403,404,409) else 1)
        due = stamp(datetime.fromisoformat(when)+timedelta(hours=delay))
        db.execute('UPDATE characters SET status=?,next_attempt=? WHERE (source,region,realm_key,name_key)=(?,?,?,?)',
                   (result['status'],due,*key))
    return digest


def collect(args,db):
    deadline = time.monotonic()+args.seconds if getattr(args,'seconds',None) else None
    api = credentials(args.source)(args.rate)
    cutoff = stamp(datetime.now(timezone.utc)-timedelta(hours=args.max_age))
    if getattr(args,'cleanup_verification',False):
        if args.source!='forever':raise ValueError('Cleanup verification currently supports Forever only')
        rows=db.execute('''SELECT region,realm,name FROM characters WHERE source='forever'
          AND (level=1 OR status=404) AND (next_attempt IS NULL OR next_attempt<=?)
          ORDER BY coalesce(next_attempt,''),name_key LIMIT ?''',(stamp(),args.limit)).fetchall()
    elif args.url:
        # Start with the small discovery set rather than probing it for every known character.
        rows = db.execute('''SELECT c.region,c.realm,c.name FROM discoveries d CROSS JOIN characters c
          WHERE d.ref=? AND (c.source,c.region,c.realm_key,c.name_key)=(d.source,d.region,d.realm_key,d.name_key)
            AND c.source=? AND (c.profile_at IS NULL OR c.profile_at<?)
            AND (c.level IS NULL OR c.level>=?)
            AND (c.next_attempt IS NULL OR c.next_attempt<=?) ORDER BY c.profile_at LIMIT ?''',
                          (args.url,args.source,cutoff,args.min_level,stamp(),args.limit)).fetchall()
    else:
        order = 'profile_at IS NULL,profile_at' if getattr(args,'known_first',False) else 'profile_at'
        clauses = ['source=?','(profile_at IS NULL OR profile_at<?)','(level IS NULL OR level>=?)']
        params = [args.source,cutoff,args.min_level]
        if getattr(args,'known_only',False):
            clauses.append('profile_at IS NOT NULL')
        if not getattr(args,'ignore_cooldown',False):
            clauses.append('(next_attempt IS NULL OR next_attempt<=?)')
            params.append(stamp())
        rows = db.execute('SELECT region,realm,name FROM characters WHERE ' + ' AND '.join(clauses)
                          + ' ORDER BY ' + order + ' LIMIT ?',(*params,args.limit)).fetchall()
    def fetch(row):
        region,realm,name = row
        if args.source=='forever':
            class Adapter:
                def get(self,url):
                    status,body = api.get(url)
                    return status,body,None
            result = F['fetch_character'](Adapter(),(region,name,F['slugify'](name)),{'all'} if args.full else set())
            result.update(source='forever',realm='')
            full = (result.get('profile') or {}).get('name_search') or ' '.join(
                str((result.get('profile') or {}).get(k) or '') for k in ('name','surname')).strip()
            matches = full.casefold()==name.casefold()
        else:
            candidate = dict(source=args.source,region=region,realm=realm,name=name,
                             realm_slug=S['slugify'](realm),name_slug=S['slugify'](name))
            result = S['fetch_one'](api,candidate,None if args.full else ())
            profile = result.get('profile') or {}
            matches = (profile.get('name') or '').casefold()==name.casefold() and (profile.get('realm') or {}).get('slug')==candidate['realm_slug']
        if result['status']==200 and (not (result.get('profile') or {}).get('id') or not matches):
            result.update(status=409,profile=None,endpoints={},endpoint_status={})
        result['fetched_at'] = stamp()
        return result
    done = 0
    with ThreadPoolExecutor(max_workers=args.workers) as pool:
        # Bounded chunks prevent losing an entire long run's responses on interruption.
        for start in range(0,len(rows),args.workers):
            if deadline is not None and time.monotonic()>=deadline:
                print('Collection deadline reached; saved responses ready for push',flush=True)
                break
            for result in pool.map(fetch,rows[start:start+args.workers]):
                save_response(db,result)
                done += 1
                print(f'{done}/{len(rows)} {result["region"]} {result["name"]}: {result["status"]}',flush=True)


def discover_guild(args,db):
    source,region,realm,guild = G['parse_guild_url'](args.url)
    api = credentials(source)(args.rate)
    status,body = api.get(G['guild_roster_url'](source,region,G['slugify_request'](realm),G['slugify_request'](guild)))
    if status!=200 or not body:
        raise RuntimeError(f'Blizzard guild roster returned HTTP {status}')
    count = 0
    with db:
        for entry in body.get('members',[]):
            char = entry.get('character') or {}
            if char.get('level',0)<args.min_level:
                continue
            name = char.get('name_search') or (' '.join(str(char.get(k) or '') for k in ('name','surname')).strip() if source=='forever' else char.get('name'))
            rm = char.get('realm') or {}
            rname = '' if source=='forever' else rm.get('name') or rm.get('slug') or realm
            if not name:
                continue
            key = put(db,source,region,rname,name,level=char.get('level'),guild=guild,origin=args.url)
            db.execute('INSERT OR IGNORE INTO discoveries VALUES (?,?,?,?,?,?)',(*key,args.url,stamp()))
            count += 1
    print(f'{source}/{region} {guild}: {count} roster members queued locally; no production writes',flush=True)


def discover_rio(args,db):
    rio = runpy.run_path(str(TOOLS / 'discover-raiderio-characters.py'))
    G['load_dotenv'](TOOLS.parent / '.env')
    api = rio['RaiderIO'](os.environ.get('RAIDERIO_API_KEY') or '')
    seasons = api.get('static-data',expansion_id=args.expansion_id)['seasons']
    for region in F['REGIONS']:
        season = rio['active_season'](seasons,region)
        if not season:
            raise RuntimeError(f'No active Raider.IO season for {region}')
        saved = checkpoint(db,'rio:'+region) or {}
        page = saved.get('page',0) if saved.get('season')==season else 0
        for _ in range(args.pages):
            rankings = api.get('runs',season=season,region=region,dungeon='all',affixes='all',page=page)['rankings']
            ref = f'https://raider.io/mythic-plus-rankings/{season}/{region}/all/leaderboards'
            with db:
                for member in rio['roster_members'](rankings,region):
                    key = put(db,'retail',region,member['realm'],member['name'],origin=ref)
                    db.execute('INSERT OR IGNORE INTO discoveries VALUES (?,?,?,?,?,?)',(*key,ref,stamp()))
                page = (page+1)%50 if rankings else 0
                set_checkpoint(db,'rio:'+region,dict(season=season,page=page))
            if not rankings:
                break
        print(f'{region}: Raider.IO cursor {season}/{page}; characters saved locally',flush=True)


def apply_response(cur,result,forever_run):
    source,region,when = result['source'],result['region'],datetime.fromisoformat(result['fetched_at'])
    profile = result.get('profile') or {}
    if source=='forever':
        C['remote_record'](cur,result)
        if result.get('kind')=='cleanup_evidence':return 'cleanup_updated'
    if source=='forever':
        cur.execute('''INSERT INTO marketlens_import.forever_armory_candidates(region,name,slug,discovery_source)
          VALUES (%s,%s,%s,'local-character-workspace') ON CONFLICT DO NOTHING''',
                    (region,result['name'],result['slug']))
        return F['store_result'](cur,forever_run,result,7,profile_only=not bool(result.get('endpoints')))[0]
    if result['status']!=200:
        cur.execute('''INSERT INTO marketlens_import.character_armory_misses
          (source_game,region,realm,name,status,checked_at) VALUES (%s,%s,%s,%s,%s,%s)
          ON CONFLICT(source_game,region,realm,name) DO UPDATE SET status=excluded.status,checked_at=excluded.checked_at
          WHERE excluded.checked_at>character_armory_misses.checked_at''',
                    (source,region,result['realm'],result['name'],result['status'],when))
        return 'not_found' if result['status']==404 else 'failed'
    changed = S['save'](cur,result,profile_only=not bool(result.get('endpoints')))
    if not changed:
        return 'superseded'
    # Verify the current row is at least as fresh before acknowledging the local response.
    cur.execute('''SELECT fetched_at FROM marketlens_import.character_armory_profiles
      WHERE source_game=%s AND region=%s AND character_id=%s''',(source,region,profile['id']))
    saved = cur.fetchone()
    if not saved or saved[0]<when:
        raise RuntimeError('Remote profile verification failed; retain local payload')
    if profile.get('last_login_timestamp'):
        cur.execute('''INSERT INTO marketlens_import.guild_roster_activity(source_game,region,character_id,last_login_at)
          VALUES (%s,%s,%s,%s) ON CONFLICT(source_game,region,character_id) DO UPDATE SET
          last_login_at=GREATEST(guild_roster_activity.last_login_at,excluded.last_login_at)''',
                    (source,region,profile['id'],G['dt_ms'](profile['last_login_timestamp'])))
    return 'ok'


def push(args,db):
    if not args.dsn:
        raise ValueError('Use import-live.py character-workspace push --target live --skip-icons')
    conn = psycopg2.connect(args.dsn,application_name='wowcensus-character-workspace-push')
    def lock(connection):
        with connection.cursor() as cur:
            cur.execute("SELECT pg_try_advisory_lock(hashtext('character-workspace-push'))")
            if not cur.fetchone()[0]:
                raise RuntimeError('Another character workspace push is running')
        connection.commit()
    lock(conn)
    dirty = set(checkpoint(db,'needs-reconcile') or [])
    forever_run = None
    counts = {}
    forever_counts = {}
    forever_endpoint_failures = 0
    push_source = getattr(args,'push_source',None)
    collecting = set()
    if getattr(args,'db',None):
        for source in (*S['SOURCES'],'forever'):
            try:
                probe = command_lock(SimpleNamespace(mode='fetch',source=source,db=args.db))
                probe.close()
            except RuntimeError:
                collecting.add(source)
    if collecting:
        print('Keeping active collectors staged:',','.join(sorted(collecting)),flush=True)
    def create_run(cur):
        cur.execute('''INSERT INTO marketlens_import.forever_armory_runs(requested,options)
          VALUES (%s,%s) RETURNING run_id''',
                    (db.execute("SELECT count(*) FROM outbox WHERE source='forever' AND payload IS NOT NULL").fetchone()[0],
                     Json({'source':'local-character-workspace'})))
        return cur.fetchone()[0]
    if 'forever' not in collecting and push_source in (None,'forever') and db.execute("SELECT 1 FROM outbox WHERE source='forever' AND payload IS NOT NULL LIMIT 1").fetchone():
        conn,forever_run = F['transaction_retry'](conn,args.dsn,create_run,on_reconnect=lock)
    # No payload is removed locally until its receipt and data are committed remotely.
    exclude = ' AND source NOT IN ('+','.join('?' for _ in collecting)+')' if collecting else ''
    # Finish the read cursor before network I/O. A long-lived WAL snapshot cannot
    # upgrade to a writer after a concurrent collector commits (SQLITE_BUSY_SNAPSHOT).
    pending = db.execute('SELECT sha256 FROM outbox WHERE payload IS NOT NULL AND (? IS NULL OR source=?)'+exclude+' ORDER BY collected_at',
                         (push_source,push_source,*sorted(collecting))).fetchall()
    for (digest,) in pending:
        read = db.execute('SELECT source,payload FROM outbox WHERE sha256=?',(digest,))
        row = read.fetchone()
        read.close()
        if not row or row[1] is None:
            continue
        source,raw = row
        if hashlib.sha256(raw.encode()).hexdigest()!=digest:
            raise ValueError('Outbox payload checksum mismatch')
        result = json.loads(raw)
        if result['source'] not in (*S['SOURCES'],'forever') or result['region'] not in F['REGIONS']:
            raise ValueError('Outbox edition/region is invalid')
        if datetime.fromisoformat(result['fetched_at']).tzinfo is None:
            raise ValueError('Outbox timestamp requires a timezone')
        def save(cur):
            # Follow the Forever writer lock order before candidate/profile writes.
            if source=='forever':
                cur.execute("SELECT pg_advisory_xact_lock(hashtext('forever-armory-write'))")
            cur.execute('''INSERT INTO marketlens_import.character_pull_receipts(sha256,source_game,region,fetched_at,provenance,character_id)
              VALUES (%s,%s,%s,%s,%s,%s) ON CONFLICT DO NOTHING RETURNING sha256''',
                        (digest,source,result['region'],result['fetched_at'],Json(result.get('discovery_refs',[])),
                         (result.get('profile') or {}).get('id')))
            if not cur.fetchone():
                if source=='forever':C['remote_record'](cur,result)
                return 'already_received'
            state = apply_response(cur,result,forever_run)
            if source=='forever' and state=='ok':
                profile = result['profile']
                cur.execute('''SELECT fetched_at FROM marketlens_import.forever_armory_profiles
                  WHERE region=%s AND character_id=%s''',(result['region'],profile['id']))
                saved = cur.fetchone()
                if not saved or saved[0]<datetime.fromisoformat(result['fetched_at']):
                    raise RuntimeError('Remote Forever profile verification failed')
            return state
        conn,state = F['transaction_retry'](conn,args.dsn,save,on_reconnect=lock)
        counts[state] = counts.get(state,0)+1
        if source=='forever':
            forever_counts[state] = forever_counts.get(state,0)+1
            forever_endpoint_failures += sum(v.get('status')!=200 for v in result.get('endpoint_status',{}).values())
        dirty.add(source)
        with db:
            db.execute('UPDATE outbox SET payload=NULL,delivered_at=? WHERE sha256=?',(stamp(),digest))
            set_checkpoint(db,'needs-reconcile',sorted(dirty))
        if sum(counts.values())%100==0:
            print('Pushed',sum(counts.values()),counts,flush=True)
    if forever_run:
        def finish_run(cur):
            cur.execute('''UPDATE marketlens_import.forever_armory_runs SET finished_at=now(),
              fetched=%s,not_found=%s,failed=%s,endpoint_failures=%s,options=options||%s
              WHERE run_id=%s''',(forever_counts.get('ok',0),forever_counts.get('not_found',0),
                  forever_counts.get('failed',0),forever_endpoint_failures,Json({'results':forever_counts}),forever_run))
        conn,_ = F['transaction_retry'](conn,args.dsn,finish_run,on_reconnect=lock)
    selected_dirty = dirty.copy() if push_source is None else dirty.intersection({push_source})
    selected_dirty -= collecting
    changed = bool(selected_dirty)
    for source in sorted(selected_dirty):
        rec = runpy.run_path(str(TOOLS / ('reconcile-forever-characters-pg.py' if source=='forever' else 'reconcile-armory-characters-pg.py')))
        def reconcile(cur):
            return rec['reconcile'](cur.connection) if source=='forever' else rec['reconcile'](cur.connection,sources=(source,))
        conn,stats = F['transaction_retry'](conn,args.dsn,reconcile,on_reconnect=lock)
        print('RECONCILED',source,stats,flush=True)
        dirty.remove(source)
        with db:
            set_checkpoint(db,'needs-reconcile',sorted(dirty))
    conn.close()
    # Full receipt history belongs in production. Keep only a short local ack tail.
    with db:
        db.execute('DELETE FROM outbox WHERE payload IS NULL AND delivered_at<?',
                   (stamp(datetime.now(timezone.utc)-timedelta(days=1)),))
    print(json.dumps(counts),flush=True)
    print('CHANGED sources=characters' if changed else 'UNCHANGED',flush=True)


def status(db):
    print(json.dumps(dict(characters=db.execute('SELECT source,count(*) FROM characters GROUP BY source').fetchall(),
        unresolved=db.execute('SELECT count(*) FROM unresolved').fetchone()[0],
        pending=db.execute('SELECT count(*) FROM outbox WHERE payload IS NOT NULL').fetchone()[0],
        acknowledged=db.execute('SELECT count(*) FROM outbox WHERE delivered_at IS NOT NULL').fetchone()[0]),indent=2))


def main():
    p = argparse.ArgumentParser(description=__doc__)
    p.add_argument('mode',choices=('seed-census','sync-profiles','guild','raiderio','fetch','push','status','optimize','cleanup-review'))
    p.add_argument('--db',type=Path,default=DEFAULT_DB)
    p.add_argument('--dsn',help='source for seed-census; destination for push via import-live.py')
    p.add_argument('--remote',action='store_true',help='seed census identities from production through MCP')
    p.add_argument('--restart',action='store_true',help='restart a completed census inventory scan')
    p.add_argument('--source',choices=(*S['SOURCES'],'forever'),default='forever')
    p.add_argument('--push-source',choices=(*S['SOURCES'],'forever'),help='push only this edition; leave other collectors staged')
    p.add_argument('--url')
    p.add_argument('--limit',type=int,default=100)
    p.add_argument('--workers',type=int,default=6)
    p.add_argument('--rate',type=float,default=5)
    p.add_argument('--max-age',type=int,default=24)
    p.add_argument('--min-level',type=int,default=10)
    p.add_argument('--full',action='store_true')
    p.add_argument('--seconds',type=float,help='collection window; finish in-flight requests at the deadline')
    p.add_argument('--known-first',action='store_true',help='refresh existing profiles before unverified identities')
    p.add_argument('--known-only',action='store_true',help='restrict fetch to characters with an existing profile_at')
    p.add_argument('--ignore-cooldown',action='store_true',help='ignore next_attempt cooldown when selecting fetch candidates')
    p.add_argument('--cleanup-verification',action='store_true',help='fetch due Forever level-1/404 identities below normal level cutoff')
    p.add_argument('--report',type=Path,help='cleanup-review JSONL output')
    p.add_argument('--stage',action='store_true',help='stage changed cleanup evidence for the normal acknowledged push')
    p.add_argument('--pages',type=int,default=1)
    p.add_argument('--expansion-id',type=int,default=11)
    p.add_argument('--archive',help=argparse.SUPPRESS)
    args = p.parse_args()
    if args.seconds is not None and args.seconds<=0:
        p.error('seconds must be positive')
    if min(args.limit,args.workers,args.rate,args.pages)<=0:
        p.error('limits, workers, pages and rate must be positive')
    if args.mode=='guild' and not args.url:
        p.error('guild requires --url')
    lock = command_lock(args)
    db = open_db(args.db)
    try:
        if args.mode=='status': status(db)
        elif args.mode=='cleanup-review':
            report=args.report or args.db.with_name('cleanup-review.jsonl')
            report.parent.mkdir(parents=True,exist_ok=True)
            print('SEEDED',C['seed_inventory'](db),flush=True)
            print(json.dumps(C['review'](db,report,args.stage)),flush=True)
        elif args.mode=='optimize':
            db.execute('CREATE INDEX IF NOT EXISTS character_due ON characters(source,profile_at,next_attempt)')
            db.execute('CREATE INDEX IF NOT EXISTS discoveries_ref ON discoveries(ref)')
            db.execute('PRAGMA optimize')
            print('Character lookup indexes ready')
        elif args.mode=='push': push(args,db)
        else: {'seed-census':seed_census,'sync-profiles':sync_profiles,'guild':discover_guild,
               'raiderio':discover_rio,'fetch':collect}[args.mode](args,db)
        db.execute('PRAGMA wal_checkpoint(TRUNCATE)')
    finally:
        db.close()
        lock.close()


if __name__=='__main__':
    main()
