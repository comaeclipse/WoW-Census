#!/usr/bin/env python3
"""Bounded production observation plus uncached loopback crawler, no resets.

Requires wcoriginprobe on 127.0.0.1:18090. It has no cache, warmers or invalidation
consumer, and uses one data + one site connection. Sampled lock waits can miss
short waits; p99 from this small controlled sample is descriptive, not an SLA.
"""
import argparse
import importlib.util
import json
import math
import os
from pathlib import Path
import subprocess
import threading
import time
import urllib.error
import urllib.request

ROOT=Path('/var/lib/wowcensus-maintenance/architecture-recovery')
spec=importlib.util.spec_from_file_location('base_sample',ROOT/'sample-performance.py')
base=importlib.util.module_from_spec(spec);spec.loader.exec_module(base)
PSQL=['sudo','-u','postgres','psql','-XqAt','-p','5433','-d','marketlens','-v','ON_ERROR_STOP=1']
ROUTES=['/forever/item/13064','/forever/item/270227','/forever/item/24222',
        '/retail/item/215174','/retail/item/194399','/forever/','/retail/',
        '/forever/gear','/retail/gear','/']

def sql(body):
    return json.loads(subprocess.check_output(PSQL+['-c',body],text=True))

def snapshot(start):
    value=base.snapshot()
    value['extra']=sql("""SELECT json_build_object(
      'receipts',(SELECT json_build_object('n',count(*),'changed',coalesce(sum(rows_changed),0)) FROM marketlens_import.ingest_receipts WHERE imported_at>=to_timestamp(%s)),
      'queues',(SELECT coalesce(json_agg(x),'[]') FROM (SELECT consumer,kind,count(*) n,coalesce(extract(epoch FROM now()-min(changed_at)),0) age,max(attempts) attempts FROM wc.feed_pending GROUP BY consumer,kind) x),
      'cursor',(SELECT coalesce(json_agg(to_jsonb(c)),'[]') FROM wc.census_collection_cursor c),
      'db_bytes',pg_database_size(current_database()))""" % start)
    directory=Path('/var/lib/postgresql/16/replica/base/pgsql_tmp')
    value['active_temp_bytes']=sum(p.stat().st_size for p in directory.glob('*') if p.is_file())
    for unit in ('postgresql@16-replica','wc-origin-probe'):
        props=subprocess.check_output(['systemctl','show',unit,'-p','MemoryCurrent','-p','MemoryPeak','-p','CPUUsageNSec'],text=True)
        value['services'][unit]=dict(x.split('=',1) for x in props.splitlines() if '=' in x)
    return value

def percentile(values,q):
    if not values:return None
    return sorted(values)[max(0,math.ceil(len(values)*q)-1)]

def main():
    parser=argparse.ArgumentParser();parser.add_argument('--output',required=True);parser.add_argument('--duration',type=int,default=240)
    args=parser.parse_args()
    if not 30<=args.duration<=600:parser.error('duration must be 30..600 seconds')
    path=Path(args.output);start=time.time();end=time.monotonic()+args.duration
    requests=[];samples=[];lock=threading.Lock();stop=threading.Event()
    def crawler():
        i=0
        while not stop.is_set() and time.monotonic()<end:
            route=ROUTES[i%len(ROUTES)];i+=1;began=time.monotonic()
            req=urllib.request.Request('http://127.0.0.1:18090'+route,headers={'Host':'wowcensus.io','X-Forwarded-Proto':'https','User-Agent':'WoWCensus-controlled-uncached-integration'})
            result={'route':route}
            try:
                with urllib.request.urlopen(req,timeout=15) as response:
                    body=response.read(4<<20)
                    result.update(status=response.status,bytes=len(body),cache=response.headers.get_all('X-Cache',[]))
            except urllib.error.HTTPError as error:result.update(status=error.code,error=str(error))
            except OSError as error:result.update(status=0,error=type(error).__name__)
            result['ms']=(time.monotonic()-began)*1000
            with lock:requests.append(result)
            stop.wait(max(0,1-(time.monotonic()-began)))
    thread=threading.Thread(target=crawler,daemon=True);thread.start()
    try:
        with path.open('w') as output:
            while True:
                sample=snapshot(start);samples.append(sample);output.write(json.dumps(sample)+'\n');output.flush()
                if time.monotonic()>=end:break
                stop.wait(min(5,end-time.monotonic()))
    finally:
        stop.set();thread.join(timeout=16)
    first,last=samples[0],samples[-1]
    if first['pg']['stats_reset']!=last['pg']['stats_reset']:
        raise RuntimeError('PostgreSQL statistics reset during observation; comparison invalid')
    ticks=[b-a for a,b in zip(first['cpu_ticks'],last['cpu_ticks'])];total=sum(ticks)
    good=[r['ms'] for r in requests if r['status']==200]
    result={'seconds':time.time()-start,'at_start':first['at'],'at_end':last['at'],
            'wal_bytes':last['pg']['wal_bytes']-first['pg']['wal_bytes'],
            'temp_bytes':last['pg']['temp_bytes']-first['pg']['temp_bytes'],
            'pg_read_bytes':(last['pg']['blocks_read']-first['pg']['blocks_read'])*8192,
            'physical_read_bytes':(last['disk_sectors_read']-first['disk_sectors_read'])*512,
            'physical_write_bytes':(last['disk_sectors_written']-first['disk_sectors_written'])*512,
            'cpu_busy_percent':100*(total-ticks[3]-ticks[4])/total,'iowait_percent':100*ticks[4]/total,
            'lock_waiters_max':max(s['pg']['lock_waiters'] for s in samples),
            'deadlocks':last['pg']['deadlocks']-first['pg']['deadlocks'],
            'queue_depth_max':max(s['pg']['pending'] for s in samples),
            'queue_key_age_max_seconds':max(s['pg']['lag_seconds'] for s in samples),
            'min_free_bytes':min(s['disk_free_bytes'] for s in samples),
            'active_temp_peak_sampled_bytes':max(s['active_temp_bytes'] for s in samples),
            'db_bytes_start':first['extra']['db_bytes'],'db_bytes_end':last['extra']['db_bytes'],
            'source_receipts':last['extra']['receipts'],
            'job_processing_ms':sql("SELECT coalesce(json_agg(x),'[]') FROM (SELECT job,count(*) n,max(ms) max_ms,percentile_cont(0.95) WITHIN GROUP(ORDER BY ms) p95_ms,sum(rows_in) rows FROM wc.job_run WHERE started_at>=to_timestamp(%s) GROUP BY job) x" % start),
            'queues_end':last['extra']['queues'],'cursors_end':last['extra']['cursor'],
            'http':{'requests':len(requests),'ok':len(good),'p95_ms':percentile(good,.95),'p99_ms':percentile(good,.99),
                    'cache_hit_responses':sum(any('HIT' in h for h in r.get('cache',[])) for r in requests)},
            'memory_sampled_max_bytes':{unit:max(int(s['services'].get(unit,{}).get('MemoryCurrent',0)) for s in samples) for unit in last['services']}}
    path.with_suffix('.http.json').write_text(json.dumps(requests,indent=2))
    path.with_suffix('.summary.json').write_text(json.dumps(result,indent=2))
    print(json.dumps(result),flush=True)

if __name__=='__main__':main()
