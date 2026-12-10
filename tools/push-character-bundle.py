#!/usr/bin/env python3
"""Ship a local character burst once, merge near PostgreSQL, then acknowledge receipts."""
import argparse
import asyncio
from datetime import datetime,timezone
import gzip
import hashlib
import importlib.util
import json
from pathlib import Path
import re
import runpy
import shlex
import subprocess
import sys

TOOLS=Path(__file__).resolve().parent


def remote_bundle_name(source, now=None):
    # The MCP job API caps names at 40 characters, including the edition.
    return 'chars-'+source+'-'+(now or datetime.now(timezone.utc)).strftime('%y%m%d-%H%M%S')


async def transfer(args,root,manifest,extra_args=()):
    spec=importlib.util.spec_from_file_location('burst_mcp',TOOLS/'wowcensus-mcp.py')
    mcp=importlib.util.module_from_spec(spec);spec.loader.exec_module(mcp);mcp.ensure_daemon()
    name=remote_bundle_name(args.source)
    code='/srv/wowcensus/tools/'+name;data='/var/lib/postgresql/'+name
    async with mcp.client_session()() as session:
        async def call(tool,values):
            result=await session.call_tool(tool,values)
            text='\n'.join(x.text for x in result.content if hasattr(x,'text'))
            if result.isError:raise RuntimeError(text)
            return text
        await call('run',{'command':f'install -d -m 755 {shlex.quote(code)}; install -d -o postgres -g postgres -m 700 {shlex.quote(data)}','timeout_s':20})
        for file in ('character-workspace.py','character-cleanup.py','sync-character-armory.py','sync-forever-armory.py','sync-guild-activity.py',
                     'reconcile-forever-characters-pg.py','reconcile-armory-characters-pg.py','import-character-bundle.py'):
            await call('upload_file',{'local_path':str(TOOLS/file),'remote_path':code+'/'+file})
        await call('upload_file',{'local_path':str(root/'responses.jsonl.gz'),'remote_path':data+'/responses.jsonl.gz'})
        await call('run',{'command':f"echo {shlex.quote(manifest['bundle_sha256']+'  '+data+'/responses.jsonl.gz')} | sha256sum -c - && chown postgres:postgres {shlex.quote(data+'/responses.jsonl.gz')} && chmod 600 {shlex.quote(data+'/responses.jsonl.gz')}",'timeout_s':30})
        extra=(' '+' '.join(shlex.quote(x) for x in extra_args)) if extra_args else ''
        for attempt in range(3):
            job=await call('job_start',{'name':name,'lock':'character-burst-merge','wait_for_lock_s':7200,
                'command':f'sudo -u postgres python3 -B -u {shlex.quote(code+"/import-character-bundle.py")} {shlex.quote(data+"/responses.jsonl.gz")} --state {shlex.quote(data+"/state.json")}{extra}'})
            print(job,flush=True)
            match=re.search(r'job ([\w-]+) running',job)
            if not match:raise RuntimeError('No merge job identifier returned')
            while True:
                await asyncio.sleep(20)
                status=await call('job_status',{'job_id':match[1],'lines':3})
                print(status,flush=True)
                if 'state: running' not in status:
                    if 'state: exit 0 ' in status:return data+'/state.json',code,data
                    break
            if attempt<2:await asyncio.sleep(30*(attempt+1))
        raise RuntimeError('Bundle merge failed; local payloads retained')


async def cleanup_remote(code,data):
    spec=importlib.util.spec_from_file_location('burst_mcp',TOOLS/'wowcensus-mcp.py')
    mcp=importlib.util.module_from_spec(spec);spec.loader.exec_module(mcp);mcp.ensure_daemon()
    async with mcp.client_session()() as session:
        result=await session.call_tool('run',{'command':f'rm -rf {shlex.quote(code)} {shlex.quote(data)}','timeout_s':30})
        if result.isError:
            text='\n'.join(x.text for x in result.content if hasattr(x,'text'))
            raise RuntimeError(text)


def export_chunk(w,args,root,max_records):
    lock=w['command_lock'](type('Args',(),{'mode':'push','source':args.source,'db':w['DEFAULT_DB']})())
    db=w['open_db'](w['DEFAULT_DB']);now=datetime.now(timezone.utc).isoformat()
    if args.source in ('all','forever') and not args.cleanup_only:
        print('CLEANUP EVIDENCE',w['C']['backfill_pending'](db),flush=True)
    root.mkdir(parents=True,exist_ok=True);count=0;counts={};has_more=False
    sql="SELECT sha256,source,payload FROM outbox WHERE (?='all' OR source=?) AND payload IS NOT NULL AND (?=0 OR json_extract(payload,'$.kind')='cleanup_evidence') ORDER BY source,collected_at"
    params=[args.source,args.source,int(args.cleanup_only)]
    if max_records>0:
        sql+=' LIMIT ?'
        params.append(max_records+1)
    try:
        with gzip.open(root/'responses.jsonl.gz','wt',encoding='utf-8') as stream:
            for sha,source,raw in db.execute(sql,params):
                if max_records>0 and count>=max_records:
                    has_more=True
                    break
                if hashlib.sha256(raw.encode()).hexdigest()!=sha:raise ValueError('Outbox checksum mismatch')
                evidence=None
                if source=='forever':
                    r=json.loads(raw)
                    saved=db.execute('SELECT data FROM cleanup_evidence WHERE (source,region,realm_key,name_key)=(?,?,?,?)',
                                     ('forever',r['region'],'',r['name'].casefold())).fetchone()
                    evidence=json.loads(saved[0]) if saved else None
                stream.write(json.dumps({'sha256':sha,'payload':raw,'cleanup_evidence':evidence},ensure_ascii=False)+'\n');count+=1;counts[source]=counts.get(source,0)+1
    finally:db.close();lock.close()
    manifest=dict(run_dir=str(root),created_at=now,source_scope=args.source,counts=counts,records=count,
                  bundle_sha256=hashlib.sha256((root/'responses.jsonl.gz').read_bytes()).hexdigest())
    path=root/'manifest.json';path.write_text(json.dumps(manifest,indent=2))
    print('BUNDLE',json.dumps(manifest),flush=True)
    return manifest,path,has_more


def main():
    sys.stdout.reconfigure(encoding='utf-8',errors='replace')
    p=argparse.ArgumentParser(description=__doc__)
    p.add_argument('--source',required=True,choices=('all','forever','hardcore','retail','mop-classic','classic-progression','classic','sod'))
    p.add_argument('--publish-now',action='store_true')
    p.add_argument('--cleanup-only',action='store_true',help='sync only review metadata; safe while a collector is active')
    p.add_argument('--max-records',type=int,default=0,help='split large outbox pushes into sequential <=N record chunks')
    args=p.parse_args()
    if args.max_records<0:p.error('max-records must be non-negative')
    w=runpy.run_path(str(TOOLS/'character-workspace.py'));il=runpy.run_path(str(TOOLS/'import-live.py'))
    outer=il['import_lock']('character-workspace-import.lock')
    if args.cleanup_only and args.source!='forever':p.error('cleanup-only requires --source forever')
    if not args.cleanup_only:
        for source in (*w['S']['SOURCES'],'forever') if args.source=='all' else (args.source,):
            probe=w['command_lock'](type('Args',(),{'mode':'fetch','source':source,'db':w['DEFAULT_DB']})());probe.close()
    base_root=w['DEFAULT_DB'].parent/'bursts'/('bundle-'+args.source+'-'+datetime.now(timezone.utc).strftime('%Y%m%dT%H%M%SZ'))
    try:
        part=0;touched_sources=set()
        while True:
            part+=1
            chunk_root=(base_root/f'part-{part:02d}') if args.max_records>0 else base_root
            manifest,path,has_more=export_chunk(w,args,chunk_root,args.max_records)
            count=manifest['records']
            touched_sources.update(manifest['counts'])
            if count:
                extra=['--no-reconcile'] if has_more else (['--reconcile-sources',*sorted(touched_sources)] if part>1 else [])
                remote,r_code,r_data=asyncio.run(transfer(args,chunk_root,manifest,extra_args=extra))
                subprocess.run([sys.executable,'-B',str(TOOLS/'ack-character-bundle.py'),str(path),'--remote-state',remote],check=True)
                asyncio.run(cleanup_remote(r_code,r_data))
            elif part==1 and not args.cleanup_only:
                # A previous merge may already have committed and only reconciliation remains.
                outer.close()  # The compatibility wrapper acquires this same lock itself.
                command=[sys.executable,'-B',str(TOOLS/'import-live.py'),'character-workspace','push','--target','live','--skip-icons']
                if args.source!='all':command+=['--push-source',args.source]
                subprocess.run(command,check=True)
            if not has_more:break
        if args.publish_now:
            print(il['DaemonLive']().finish(['publish\n']),flush=True)
    finally:outer.close()


if __name__=='__main__':main()
