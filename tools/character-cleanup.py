#!/usr/bin/env python3
"""Conservative cleanup evidence. No archive/delete operations are implemented."""
from datetime import datetime, timezone
import hashlib
import json

DAY = 86400
KEY = ('source','region','realm_key','name_key')


def epoch(value):
    if not value:
        return 0
    if isinstance(value,(int,float)):
        return int(value)
    return int(datetime.fromisoformat(value.replace('Z','+00:00')).timestamp())


def schema(db):
    db.executescript('''CREATE TABLE IF NOT EXISTS cleanup_evidence (
      source TEXT NOT NULL,region TEXT NOT NULL,realm_key TEXT NOT NULL,name_key TEXT NOT NULL,
      name TEXT NOT NULL,data TEXT NOT NULL,updated_at INTEGER NOT NULL,
      staged_hash TEXT,PRIMARY KEY(source,region,realm_key,name_key)
    ) WITHOUT ROWID;
    CREATE INDEX IF NOT EXISTS cleanup_evidence_updated ON cleanup_evidence(updated_at);''')


def merge(a,b):
    """Commutative evidence merge: replay/order cannot manufacture confirmations."""
    out = dict(a or {})
    b = b or {}
    for field in ('max_level','last_activity','last_success','last_event','level1_last','legacy_miss_at'):
        out[field] = max(int(out.get(field) or 0),int(b.get(field) or 0))
    first = [int(v) for v in (out.get('level1_first'),b.get('level1_first')) if v]
    out['level1_first'] = min(first) if first else 0
    ids = sorted(set((out.get('character_ids') or [])+(b.get('character_ids') or [])))
    out['character_ids'] = ids
    out['identity_verified'] = bool(out.get('identity_verified') or b.get('identity_verified'))
    out['api_verified'] = bool(out.get('api_verified') or b.get('api_verified'))
    out['legacy_404'] = bool(out.get('legacy_404') or b.get('legacy_404'))
    cutoff = max(out['last_success'],out['last_activity'])
    # One confirmation per UTC date, retaining its actual timestamp. Retries and
    # receipt replays do not create independent failures.
    failures = {}
    for t in (out.get('failures') or [])+(b.get('failures') or []):
        if int(t)>cutoff:
            failures[int(t)//DAY] = max(int(t),failures.get(int(t)//DAY,0))
    out['failures'] = sorted(failures.values())[-64:]
    return out


def inventory(level=None,cid=None,census=None,login=None,fetched=None,status=None,next_attempt=None):
    evidence = dict(max_level=level or 0,last_activity=max(epoch(census),epoch(login)),
                    legacy_404=status==404,identity_verified=bool(census))
    if status==404 and next_attempt:
        # Scheduling time identifies a legacy suspect, never a confirmed 404.
        evidence['legacy_miss_at']=epoch(next_attempt)-7*DAY
    # A retained API profile is an observation at fetched_at; a census-only row
    # contributes exactly its retained sighting, never an invented first_seen.
    if fetched and cid:
        evidence.update(last_success=epoch(fetched),identity_verified=True,api_verified=True,character_ids=[int(cid)])
    if level==1:
        dates = [epoch(t) for t in (census,fetched if cid else None) if t]
        if dates:
            evidence.update(level1_first=min(dates),level1_last=max(dates))
    return merge({},evidence)


def response(result):
    t = epoch(result['fetched_at'])
    now = int(datetime.now(timezone.utc).timestamp())
    if t>now+300 or t<=0:
        raise ValueError('Cleanup evidence timestamp is invalid or in the future')
    evidence = dict(last_event=t)
    if result['status']==404:
        evidence['failures']=[t]
    elif result['status']==200:
        p = result.get('profile') or {}
        full = p.get('name_search') or ' '.join(str(p.get(k) or '') for k in ('name','surname')).strip()
        if not p.get('id') or full.casefold()!=result['name'].casefold():
            raise ValueError('Cleanup profile identity mismatch')
        evidence.update(last_success=t,identity_verified=True,api_verified=True,character_ids=[int(p['id'])],
                        max_level=int(p.get('level') or 0),
                        last_activity=int(p.get('last_login_timestamp') or 0)//1000)
        if p.get('level')==1:
            evidence.update(level1_first=t,level1_last=t)
    # Authentication, throttling, 5xx, privacy errors and identity mismatches
    # never count as missing-character confirmations.
    return merge({},evidence)


def evaluate(data,as_of=None):
    now = epoch(as_of) if as_of else int(datetime.now(timezone.utc).timestamp())
    data = merge({},data)
    failures = [t for t in data['failures'] if t<=now]
    eligible=[];watch=[];holds=[]
    if len(data['character_ids'])>1:
        holds.append('identity_changed')
    if not data.get('identity_verified'):
        holds.append('identity_unverified')
    if failures or data.get('legacy_miss_at',0)>max(data.get('last_success',0),data.get('last_activity',0)) or (data.get('legacy_404') and not data.get('last_success')):
        watch.append('repeated_404')
        if len(failures)>=3 and failures[-1]-failures[0]>=30*DAY and data.get('api_verified') and not holds:
            eligible.append('repeated_404')
    if data.get('max_level')==1:
        watch.append('level_1')
        if (data.get('level1_last',0)-data.get('level1_first',0)>=30*DAY
                and data.get('last_activity',0)>0 and now-data['last_activity']>=90*DAY
                and not holds):
            eligible.append('level_1')
    return dict(state='eligible' if eligible else 'watch' if watch else 'clear',
                reasons=eligible,watch_reasons=watch,holds=holds,
                confirmations_404=len(failures),max_level=data.get('max_level',0),
                last_activity=data.get('last_activity',0),policy='forever-cleanup-v1')


def local_record(db,key,name,evidence,seed=None):
    row=db.execute('SELECT data FROM cleanup_evidence WHERE (source,region,realm_key,name_key)=(?,?,?,?)',key).fetchone()
    data=merge(merge(json.loads(row[0]) if row else {},seed),evidence)
    raw=json.dumps(data,sort_keys=True,separators=(',',':'))
    db.execute('''INSERT INTO cleanup_evidence(source,region,realm_key,name_key,name,data,updated_at)
      VALUES (?,?,?,?,?,?,?) ON CONFLICT(source,region,realm_key,name_key) DO UPDATE SET
      name=excluded.name,data=excluded.data,updated_at=excluded.updated_at
      WHERE cleanup_evidence.data<>excluded.data''',(*key,name,raw,int(datetime.now(timezone.utc).timestamp())))
    return data


def record_response(db,result):
    if result['source']!='forever' or result.get('kind')=='cleanup_evidence':
        return None
    key=('forever',result['region'],'',result['name'].casefold())
    row=db.execute('''SELECT level,character_id,census_at,login_at,profile_at,status,next_attempt FROM characters
      WHERE (source,region,realm_key,name_key)=(?,?,?,?)''',key).fetchone()
    seed=inventory(*row) if row else {}
    return local_record(db,key,result['name'],response(result),seed)


def seed_inventory(db):
    # Short write transactions keep the live collector moving.
    rows=db.execute('''SELECT source,region,realm_key,name_key,name,level,character_id,census_at,login_at,profile_at,status,next_attempt
      FROM characters WHERE source='forever' AND (level=1 OR status=404)''').fetchall()
    count=0
    for start in range(0,len(rows),500):
        with db:
            for source,region,realm,name_key,name,*values in rows[start:start+500]:
                local_record(db,(source,region,realm,name_key),name,inventory(*values))
                count+=1
    return count


def backfill_pending(db):
    """Also cover collectors already running when this module was installed."""
    last='';count=0
    while True:
        rows=db.execute("SELECT sha256,payload FROM outbox WHERE source='forever' AND payload IS NOT NULL AND sha256>? ORDER BY sha256 LIMIT 500",(last,)).fetchall()
        if not rows:break
        with db:
            for sha,raw in rows:
                record_response(db,json.loads(raw));last=sha;count+=1
    return count


def review(db,output,stage=False):
    counts={'clear':0,'watch':0,'eligible':0};staged=0
    with open(output,'w',encoding='utf-8') as stream:
        last=('','','','')
        while True:
            rows=db.execute('''SELECT source,region,realm_key,name_key,name,data,staged_hash FROM cleanup_evidence
              WHERE (source,region,realm_key,name_key)>(?,?,?,?) ORDER BY source,region,realm_key,name_key LIMIT 500''',last).fetchall()
            if not rows:break
            with db:
                for source,region,realm,name_key,name,raw,previous in rows:
                    last=(source,region,realm,name_key)
                    data=json.loads(raw);decision=evaluate(data);counts[decision['state']]+=1
                    if decision['state']!='clear':
                        stream.write(json.dumps(dict(source=source,region=region,name=name,evidence=data,**decision),ensure_ascii=False)+'\n')
                    digest=hashlib.sha256(raw.encode()).hexdigest()
                    if stage and digest!=previous:
                        result=dict(kind='cleanup_evidence',source=source,region=region,realm=realm,name=name,
                                    status=0,fetched_at=datetime.now(timezone.utc).isoformat(),cleanup_evidence=data)
                        payload=json.dumps(result,ensure_ascii=False,sort_keys=True,separators=(',',':'))
                        sha=hashlib.sha256(payload.encode()).hexdigest()
                        db.execute('INSERT OR IGNORE INTO outbox VALUES (?,?,?,?,NULL)',(sha,source,payload,result['fetched_at']))
                        db.execute('UPDATE cleanup_evidence SET staged_hash=? WHERE (source,region,realm_key,name_key)=(?,?,?,?)',
                                   (digest,*last));staged+=1
    return dict(counts=counts,staged=staged,report=str(output))


def remote_record(cur,result):
    if result['source']!='forever':return
    from psycopg2.extras import Json
    key=('forever',result['region'],'',result['name'].casefold())
    # Serialize merges for this identity even when the evidence row is new.
    cur.execute('SELECT pg_advisory_xact_lock(hashtextextended(%s,0))',('\t'.join(key),))
    cur.execute('SELECT evidence,name FROM marketlens_import.character_cleanup_evidence WHERE (source_game,region,realm_key,name_key)=(%s,%s,%s,%s) FOR UPDATE',key)
    row=cur.fetchone();data=row[0] if row else {}
    data=merge(data,result.get('cleanup_evidence'))
    if result.get('kind')!='cleanup_evidence':data=merge(data,response(result))
    if row and row[0]==data and row[1]==result['name']:return
    cur.execute('''INSERT INTO marketlens_import.character_cleanup_evidence
      (source_game,region,realm_key,name_key,name,evidence) VALUES (%s,%s,%s,%s,%s,%s)
      ON CONFLICT(source_game,region,realm_key,name_key) DO UPDATE SET
      name=excluded.name,evidence=excluded.evidence,updated_at=clock_timestamp()''',
                (*key,result['name'],Json(data)))
