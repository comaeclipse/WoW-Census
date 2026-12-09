#!/usr/bin/env python3
"""Collect all live editions with one shared multi-client rate limiter, then merge once."""
import argparse
from collections import Counter
from concurrent.futures import ThreadPoolExecutor,as_completed
from datetime import datetime,timezone,timedelta
import json
import os
from pathlib import Path
import runpy
import sqlite3
import subprocess
import sys
import threading
import time
from types import SimpleNamespace

TOOLS=Path(__file__).resolve().parent
PREFIXES=('WOWCENSUS_FOREVER_US','WOWCENSUS_FOREVER_EU','WOWCENSUS_RETAIL_US','WOWCENSUS_RETAIL_EU')
EXTRA_GLOBAL_PREFIXES=('WOWCENSUS_TBC',)


def shared_api(w,rate,all_keys=False):
    w['G']['load_dotenv'](TOOLS.parent/'.env')
    snap=dict(os.environ)
    pairs=[]
    for prefix in (*PREFIXES,*(EXTRA_GLOBAL_PREFIXES if all_keys else ())):
        cid,secret=snap.get(prefix+'_CLIENT_ID'),snap.get(prefix+'_CLIENT_SECRET')
        if cid and secret and cid not in [a for a,b in pairs]:pairs.append((cid,secret))
    if all_keys:
        for cid_k,sec_k in (('BLIZZARD_CLIENT_ID','BLIZZARD_CLIENT_SECRET'),('BLIZZARD_CLIENT_ID_2','BLIZZARD_CLIENT_SECRET_2')):
            cid,secret=snap.get(cid_k),snap.get(sec_k)
            if cid and secret and cid not in [a for a,b in pairs]:pairs.append((cid,secret))
    eu_pair=None
    if all_keys:
        cid,secret=snap.get('BLIZZARD_CLIENT_ID_EU'),snap.get('BLIZZARD_CLIENT_SECRET_EU')
        if cid and secret and cid not in [a for a,b in pairs]:eu_pair=(cid,secret)
    if len(pairs)<2:raise RuntimeError('At least two configured clients are required')
    for key in list(os.environ):
        if key.startswith(('BLIZZARD_CLIENT_ID','BLIZZARD_CLIENT_SECRET')) or key=='BLIZZARD_API_KEYS':del os.environ[key]
    for index,(cid,secret) in enumerate(pairs,1):
        suffix='' if index==1 else '_'+str(index)
        os.environ['BLIZZARD_CLIENT_ID'+suffix]=cid;os.environ['BLIZZARD_CLIENT_SECRET'+suffix]=secret
    if eu_pair:
        os.environ['BLIZZARD_CLIENT_ID_EU'],os.environ['BLIZZARD_CLIENT_SECRET_EU']=eu_pair
    return w['G']['KeepAliveBlizzard'](rate)


def compute_proportional_limits(due_by_source,total_budget,min_share=150,never_weight=0.05,max_limit=None,weights_by_source=None):
    """Allocate per-edition batch quotas proportionally to stale backlog or explicit database-size weights."""
    eligible={s:max(0,int(k))+max(0,int(n)) for s,(k,n) in due_by_source.items()}
    if weights_by_source is not None:
        scores={s:max(1.0,float(weights_by_source.get(s,0))) for s in due_by_source if eligible[s]>0}
    else:
        scores={s:max(1.0,k+never_weight*n) for s,(k,n) in due_by_source.items() if eligible[s]>0}
    total_score=sum(scores.values())
    if total_score<=0:return {s:0 for s in due_by_source}
    limits={}
    for s in due_by_source:
        elig=eligible[s]
        if elig<=0:limits[s]=0;continue
        share=int(round(total_budget*(scores[s]/total_score)))
        cap=min(elig,max(min(elig,min_share),max(1,share)))
        if max_limit:cap=min(cap,max_limit)
        limits[s]=cap
    return limits


def query_edition_due(db_path,sources,max_age,ignore_cooldown=False,known_only=False):
    """Count known-stale and never-fetched eligible characters per edition in SQLite."""
    cutoff=(datetime.now(timezone.utc)-timedelta(hours=max_age)).isoformat()
    now_iso=datetime.now(timezone.utc).isoformat()
    con=sqlite3.connect(f'file:{db_path}?mode=ro',uri=True)
    try:
        clauses=['(profile_at IS NULL OR profile_at<?)','(level IS NULL OR level>=10)']
        params=[cutoff]
        if known_only:
            clauses.append('profile_at IS NOT NULL')
        if not ignore_cooldown:
            clauses.append('(next_attempt IS NULL OR next_attempt<=?)')
            params.append(now_iso)
        rows=con.execute('''SELECT source,
              sum(CASE WHEN profile_at IS NOT NULL AND profile_at<? THEN 1 ELSE 0 END),
              sum(CASE WHEN profile_at IS NULL THEN 1 ELSE 0 END)
            FROM characters
            WHERE '''+' AND '.join(clauses)+'''
            GROUP BY source''',(cutoff,*params)).fetchall()
    finally:
        con.close()
    found={s:(int(k or 0),int(n or 0)) for s,k,n in rows}
    return {s:found.get(s,(0,0)) for s in sources}


def query_edition_db_sizes(db_path,sources):
    """Count profiled characters (fallback to total rows) per edition in SQLite."""
    con=sqlite3.connect(f'file:{db_path}?mode=ro',uri=True)
    try:
        rows=con.execute('SELECT source, count(profile_at), count(*) FROM characters GROUP BY source').fetchall()
    finally:
        con.close()
    found={s:(int(p or 0) or int(t or 0)) for s,p,t in rows}
    return {s:found.get(s,0) for s in sources}


def main():
    sys.stdout.reconfigure(encoding='utf-8',errors='replace');sys.stderr.reconfigure(encoding='utf-8',errors='replace')
    p=argparse.ArgumentParser(description=__doc__)
    p.add_argument('--run-dir',type=Path,required=True)
    p.add_argument('--seconds',type=float,default=1200)
    p.add_argument('--rate',type=float,default=8)
    p.add_argument('--all-keys',action='store_true')
    p.add_argument('--batches',type=int,default=1)
    p.add_argument('--max-age',type=int,default=0)
    p.add_argument('--workers',type=int,default=8)
    p.add_argument('--limit',type=int,default=150000)
    p.add_argument('--push-reserve',type=float,default=420.0)
    p.add_argument('--publish-every',type=int,default=0,help='publish site cache every N batches (final batch always publishes)')
    p.add_argument('--proportional',action='store_true',help='allocate per-batch limits proportionally across editions')
    p.add_argument('--proportion-by',choices=('due','size'),default='due',help='proportional weighting metric: stale backlog (due) or edition database size (size)')
    p.add_argument('--min-share',type=int,default=150,help='minimum per-batch quota per edition with due rows when --proportional is set')
    p.add_argument('--sources',nargs='+',help='optional subset of editions to collect and push (default: all)')
    p.add_argument('--ignore-cooldown',action='store_true',help='ignore next_attempt cooldown when selecting candidates')
    p.add_argument('--known-only',action='store_true',help='restrict fetch to characters with an existing profile_at')
    p.add_argument('--no-push',action='store_true',help='collect locally only and skip pushing/upserting to remote server')
    args=p.parse_args()
    if args.seconds<=0 or args.rate<=0 or args.batches<1 or args.max_age<0 or args.workers<1 or args.limit<1 or args.min_share<0:
        p.error('seconds, rate, batches, workers and limit must be positive')
    args.run_dir.mkdir(parents=True,exist_ok=True)
    w=runpy.run_path(str(TOOLS/'character-workspace.py'))
    all_sources=(*w['S']['SOURCES'],'forever')
    if args.sources:
        invalid=[s for s in args.sources if s not in all_sources]
        if invalid:p.error(f'unknown sources: {", ".join(invalid)}')
        sources=tuple(dict.fromkeys(args.sources))
    else:
        sources=all_sources
    api=shared_api(w,args.rate,all_keys=args.all_keys)
    started=datetime.now(timezone.utc);overall_deadline=time.monotonic()+args.seconds
    state=dict(pid=os.getpid(),phase='collecting',started_at=started.isoformat(),
               collection_deadline=(started+timedelta(seconds=args.seconds)).isoformat(),sources=list(sources),
               clients=len(api.pool.slots),rate_per_key=args.rate,workers_per_edition=args.workers,
               batches=args.batches,current_batch=0,max_age=args.max_age,no_push=args.no_push,
               results={s:{} for s in sources},cumulative_results={s:{} for s in sources},
               source_phases={s:'starting' for s in sources},batch_history=[],errors={})
    mutex=threading.Lock();counts={s:Counter() for s in sources};total_counts={s:Counter() for s in sources}
    def save():
        state['updated_at']=datetime.now(timezone.utc).isoformat()
        temp=args.run_dir/'state.tmp';temp.write_text(json.dumps(state,indent=2));temp.replace(args.run_dir/'state.json')
    original=w['save_response']
    def tracked(db,result):
        digest=original(db,result)
        with mutex:
            st=str(result['status']);src=result['source']
            counts[src][st]+=1;total_counts[src][st]+=1
            state['results'][src]=dict(counts[src])
            state['cumulative_results'][src]=dict(total_counts[src])
            if sum(sum(c.values()) for c in counts.values())%100==0:save()
        return digest
    w['collect'].__globals__['credentials']=lambda source:lambda rate:api
    w['collect'].__globals__['save_response']=tracked
    def collect(source,deadline,limit):
        config=SimpleNamespace(mode='fetch',source=source,db=w['DEFAULT_DB'],rate=args.rate,max_age=args.max_age,
                               min_level=10,url=None,limit=limit,workers=args.workers,full=False,known_first=True,
                               known_only=args.known_only,ignore_cooldown=args.ignore_cooldown,
                               seconds=max(.001,deadline-time.monotonic()))
        lock=w['command_lock'](config);db=w['open_db'](config.db)
        with mutex:state['source_phases'][source]='collecting';save()
        try:w['collect'](config,db)
        finally:db.close();lock.close()
        with mutex:state['source_phases'][source]='collected';save()
    save();print('START',json.dumps(state),flush=True)
    push_exit=0
    for batch_idx in range(1,args.batches+1):
        rem_batches=args.batches-batch_idx+1
        rem_wall=max(60.0,overall_deadline-time.monotonic())
        reserve=0.0 if (args.batches<=1 or args.no_push) else args.push_reserve
        collect_secs=max(60.0,rem_wall/rem_batches-reserve) if args.batches>1 else rem_wall
        batch_deadline=time.monotonic()+collect_secs
        if args.proportional:
            budget=max(len(sources),int(collect_secs*len(api.pool.slots)*args.rate*1.15))
            due_counts=query_edition_due(w['DEFAULT_DB'],sources,args.max_age,ignore_cooldown=args.ignore_cooldown,known_only=args.known_only)
            weights=query_edition_db_sizes(w['DEFAULT_DB'],sources) if args.proportion_by=='size' else None
            batch_limits=compute_proportional_limits(
                due_counts,budget,min_share=args.min_share,max_limit=args.limit,weights_by_source=weights)
        else:
            batch_limits={s:args.limit for s in sources}
        active_sources=[s for s in sources if batch_limits.get(s,0)>0]
        with mutex:
            counts={s:Counter() for s in sources}
            state['current_batch']=batch_idx;state['phase']='collecting'
            state['batch_limits']=batch_limits
            state['results']={s:{} for s in sources}
            state['source_phases']={s:('starting' if batch_limits.get(s,0)>0 else 'empty') for s in sources};save()
        print(f'BATCH {batch_idx}/{args.batches} collecting for {collect_secs/60:.1f}m limits={batch_limits}',flush=True)
        with ThreadPoolExecutor(max_workers=max(1,len(active_sources))) as pool:
            futures={pool.submit(collect,s,batch_deadline,batch_limits[s]):s for s in active_sources}
            for future in as_completed(futures):
                try:future.result()
                except Exception as error:
                    with mutex:
                        source=futures[future];state['errors'][f'b{batch_idx}:{source}']=type(error).__name__+': '+str(error)
                        state['source_phases'][source]='failed';save()
        if args.no_push:
            push_exit=0
            state['batch_history'].append(dict(batch=batch_idx,results={s:dict(counts[s]) for s in sources},
                                               push_exit=0,push_skipped=True,publish_now=False,
                                               finished_at=datetime.now(timezone.utc).isoformat()))
            save()
            print(f'BATCH {batch_idx}/{args.batches} collected locally (push skipped)',flush=True)
        else:
            state['phase']='pushing';save()
            publish_now=(batch_idx==args.batches) or (args.publish_every>0 and batch_idx%args.publish_every==0)
            push_scope=sources[0] if len(sources)==1 else 'all'
            cmd=[sys.executable,'-B',str(TOOLS/'push-character-bundle.py'),'--source',push_scope]
            if publish_now:cmd.append('--publish-now')
            code=1
            for attempt in range(3):
                code=subprocess.call(cmd,cwd=TOOLS.parent)
                if code==0:break
                if attempt<2:time.sleep(30*(attempt+1))
            push_exit=code
            state['batch_history'].append(dict(batch=batch_idx,results={s:dict(counts[s]) for s in sources},
                                               push_exit=code,publish_now=publish_now,finished_at=datetime.now(timezone.utc).isoformat()))
            save()
            print(f'BATCH {batch_idx}/{args.batches} pushed exit={code}',flush=True)
    state.update(phase='complete' if push_exit==0 and not state['errors'] else 'needs-attention',push_exit=push_exit,
                 finished_at=datetime.now(timezone.utc).isoformat());save()
    print('FINISH',json.dumps(state),flush=True)
    return 0 if state['phase']=='complete' else 1


if __name__=='__main__':raise SystemExit(main())
