#!/usr/bin/env python3
"""Detached local character collection followed by an acknowledged production push."""
import argparse
from collections import Counter
from datetime import datetime,timezone
import json
import os
from pathlib import Path
import re
import runpy
import subprocess
import sys
import time

TOOLS = Path(__file__).resolve().parent


def write_state(path, state):
    """Windows readers and antivirus can briefly deny atomic replacement."""
    temporary = path.with_suffix('.tmp')
    for attempt in range(40):
        try:
            temporary.write_text(json.dumps(state, indent=2), encoding='utf-8')
            temporary.replace(path)
            return
        except PermissionError:
            if attempt == 39:
                raise
            time.sleep(min(.01 * (attempt + 1), .2))


def wait_for_predecessor(args):
    if not args.after_run_dir:return True
    queued=datetime.now(timezone.utc).isoformat()
    while True:
        predecessor=json.loads((args.after_run_dir/'state.json').read_text())
        waiting=dict(pid=os.getpid(),source=args.source,phase='waiting-for-predecessor',queued_at=queued,
                     predecessor=str(args.after_run_dir),collection_seconds=args.seconds,requested_clients='all' if args.all_keys else 2,
                     updated_at=datetime.now(timezone.utc).isoformat())
        def write():
            write_state(args.run_dir/'state.json', waiting)
        write()
        if predecessor.get('phase')=='complete' and predecessor.get('push_exit')==0:return True
        if predecessor.get('phase') in ('needs-attention','failed','blocked'):
            waiting.update(phase='blocked',error='Predecessor did not finish successfully');write();return False
        time.sleep(15)


def main():
    sys.stdout.reconfigure(encoding='utf-8',errors='replace')
    sys.stderr.reconfigure(encoding='utf-8',errors='replace')
    p=argparse.ArgumentParser(description=__doc__)
    p.add_argument('--run-dir',type=Path,required=True)
    p.add_argument('--seconds',type=int,default=3600)
    p.add_argument('--source',choices=('forever','hardcore','sod','classic','classic-progression','mop-classic','retail'),default='forever')
    p.add_argument('--max-age',type=int,default=24)
    p.add_argument('--all-keys',action='store_true',help='use all distinct provided Blizzard clients')
    p.add_argument('--after-run-dir',type=Path,help='wait for this run to finish its production push successfully')
    p.add_argument('--workers',type=int,default=24)
    p.add_argument('--limit',type=int,default=150000)
    p.add_argument('--cleanup-verification-seconds',type=int,default=120,
                   help='bounded low-priority Forever candidate checks after the main collection; 0 disables')
    p.add_argument('--client-prefix',nargs=2,default=['WOWCENSUS_FOREVER_US','WOWCENSUS_FOREVER_EU'])
    args=p.parse_args()
    if args.seconds<=0: p.error('seconds must be positive')
    args.run_dir.mkdir(parents=True,exist_ok=True)
    if not wait_for_predecessor(args):return 1
    G=runpy.run_path(str(TOOLS/'sync-guild-activity.py'))
    G['load_dotenv'](TOOLS.parent/'.env')
    pairs=[]
    if args.all_keys:
        for key,cid in os.environ.items():
            if key.startswith('BLIZZARD_CLIENT_ID'):
                secret=os.getenv(key.replace('CLIENT_ID','CLIENT_SECRET',1))
            elif key.startswith('WOWCENSUS_') and key.endswith('_CLIENT_ID'):
                secret=os.getenv(key[:-len('_CLIENT_ID')]+'_CLIENT_SECRET')
            else:continue
            if cid and secret and cid not in [a for a,b in pairs]:pairs.append((cid,secret))
        for entry in re.split(r'[,;\n]+',os.getenv('BLIZZARD_API_KEYS','')):
            if ':' not in entry:continue
            cid,secret=entry.strip().split(':',1)
            if cid and secret and cid not in [a for a,b in pairs]:pairs.append((cid,secret))
    else:
        for prefix in args.client_prefix:
            cid,secret=os.getenv(prefix+'_CLIENT_ID'),os.getenv(prefix+'_CLIENT_SECRET')
            if cid and secret and cid not in [a for a,b in pairs]: pairs.append((cid,secret))
    if len(pairs)<2: raise RuntimeError('Two distinct configured clients are required')
    env={k:v for k,v in os.environ.items() if not k.startswith(('BLIZZARD_CLIENT_ID','BLIZZARD_CLIENT_SECRET')) and k!='BLIZZARD_API_KEYS'}
    for index,(cid,secret) in enumerate(pairs,1):
        suffix='' if index==1 else '_'+str(index)
        env['BLIZZARD_CLIENT_ID'+suffix]=cid
        env['BLIZZARD_CLIENT_SECRET'+suffix]=secret
    env['PYTHONIOENCODING']='utf-8'
    state=dict(pid=os.getpid(),source=args.source,started_at=datetime.now(timezone.utc).isoformat(),
               collection_seconds=args.seconds,clients=len(pairs),rate_per_key=8,workers=args.workers,
               phase='collecting',results={})
    counts=Counter()
    def save():
        state['updated_at']=datetime.now(timezone.utc).isoformat()
        write_state(args.run_dir/'state.json', state)
    def run(command,collection=False):
        proc=subprocess.Popen([sys.executable,'-B',*map(str,command)],cwd=TOOLS.parent,env=env,
                              stdout=subprocess.PIPE,stderr=subprocess.STDOUT,text=True,encoding='utf-8',errors='replace',
                              creationflags=subprocess.CREATE_NO_WINDOW if os.name=='nt' else 0)
        state['child_pid']=proc.pid;save()
        for line in proc.stdout:
            print(line,end='',flush=True)
            if collection:
                match=re.match(r'\d+/\d+ .*: (\d+)\s*$',line)
                if match:
                    counts[match[1]]+=1
                    if sum(counts.values())%100==0:
                        state['results']=dict(counts);save()
        return proc.wait()
    save()
    print('START',json.dumps(state),flush=True)
    collected=run([TOOLS/'character-workspace.py','fetch','--source',args.source,'--seconds',args.seconds,
                   '--limit',args.limit,'--known-first','--max-age',args.max_age,'--workers',args.workers,'--rate',8],True)
    verification=0
    if args.source=='forever' and collected==0 and args.cleanup_verification_seconds>0:
        state['phase']='verifying-cleanup';save()
        verification=run([TOOLS/'character-workspace.py','fetch','--source','forever','--cleanup-verification',
                          '--seconds',args.cleanup_verification_seconds,'--limit',250,'--workers',2,'--rate',1],True)
        state['cleanup_verification_exit']=verification
    state.update(collection_exit=collected,results=dict(counts),phase='pushing');save()
    pushed=None
    for attempt in range(3):
        pushed=run([TOOLS/'push-character-bundle.py','--source',args.source,'--publish-now'])
        if pushed==0: break
        print('Push interrupted; committed responses are retained, retrying',flush=True)
        if attempt<2: time.sleep(30*(attempt+1))
    state.update(push_exit=pushed,phase=('complete' if collected==0 and verification==0 and pushed==0 else 'needs-attention'),
                 finished_at=datetime.now(timezone.utc).isoformat())
    save()
    print('FINISH',json.dumps(state),flush=True)
    return 0 if state['phase']=='complete' else 1


if __name__=='__main__':
    raise SystemExit(main())
