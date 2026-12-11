"""Local-only native job / actual legacy writer comparisons on identical API bodies.

Inputs are retained captures, never live fetches. Native HTTP replay has no
network fallback. Write targets are isolated wc_test_codex_* databases only.
"""
import argparse
import base64
from datetime import datetime,timezone
import hashlib
import json
import os
from pathlib import Path
import runpy
import subprocess
import sys
import urllib.parse

import psycopg2
from psycopg2.extras import Json

REPO=Path(__file__).resolve().parents[4]
AT='2026-12-10T22:00:00+00:00'

def run(args,env=None):
    p=subprocess.run(list(map(str,args)),cwd=REPO,env=env,capture_output=True,text=True,encoding='utf-8')
    if p.returncode:raise RuntimeError((p.stderr or p.stdout)[-2000:])
    return p.stdout

def connect(db,readonly=False):
    if not db.startswith('wc_test_codex_'):raise ValueError('job parity writes require isolated Codex fixture databases')
    return psycopg2.connect(host='127.0.0.1',port=5433,user='skarz',dbname=db,
                           options='-cdefault_transaction_read_only=on' if readonly else '')

def rows(db,table,columns):
    with connect(db,True) as c,c.cursor() as q:
        q.execute('SELECT '+','.join(columns)+' FROM marketlens_import.'+table)
        return sorted(json.dumps(dict(zip(columns,row)),ensure_ascii=False,sort_keys=True,default=str,separators=(',',':')) for row in q)

def compare(native,reference,tables):
    report={};differences={}
    with connect(reference,True) as c,c.cursor() as q:
        for table in tables:
            q.execute('SELECT column_name FROM information_schema.columns WHERE table_schema=%s AND table_name=%s ORDER BY ordinal_position',('marketlens_import',table))
            columns=[r[0] for r in q if r[0] not in ('identity_id','content_sha256','checked_at')]
            a,b=rows(reference,table,columns),rows(native,table,columns)
            report[table]={'python_rows':len(a),'native_rows':len(b),'python_sha256':hashlib.sha256('\n'.join(a).encode()).hexdigest(),'native_sha256':hashlib.sha256('\n'.join(b).encode()).hexdigest(),'equal':a==b}
            if a!=b:differences[table]={'python_only':sorted(set(a)-set(b))[:2],'native_only':sorted(set(b)-set(a))[:2]}
    return dict(tables=report,differences=differences)

def hourly(args):
    legacy=runpy.run_path(str(REPO/'tools/hourly-armory-refresh.py'))
    with connect(args.reference) as c,c.cursor() as q:
        legacy['STANDARD']['schema'](q);legacy['FOREVER']['schema'](q);q.execute(legacy['SCHEMA'])
        q.execute('INSERT INTO marketlens_import.forever_armory_runs(requested,options) VALUES(1,%s) RETURNING run_id',(Json({'source':'hourly'}),));run_id=q.fetchone()[0]
    captures=[json.loads((args.inputs/(source+'-capture.json')).read_text(encoding='utf-8')) for source in ('retail','forever')]
    responses={};candidates=[]
    class API:
        def get(self,url):
            response=responses[url];return response['Status'],response['Body']
    for item in captures:
        source=item['source'];p=item['profile'];region=item['region'];realm=(p.get('realm') or {}).get('name','')
        name=' '.join((p.get('name_search') or f"{p.get('name','')} {p.get('surname','')}").split()) if source=='forever' else p['name']
        candidate=(source,region,realm,name,realm.lower(),name.lower());candidates.append(candidate)
        if source=='forever':
            url=lambda endpoint='':legacy['FOREVER']['api_url'](region,legacy['FOREVER']['slugify'](name),endpoint)
        else:
            url=lambda endpoint='':legacy['STANDARD']['api_url'](source,region,legacy['STANDARD']['slugify'](realm),'-'.join(name.lower().replace("'",'').split()),endpoint)
        responses[url()]={'Status':200,'Body':p,'Header':{}}
        for endpoint in legacy['ENDPOINTS']:
            body=item['endpoints'].get(endpoint)
            responses[url(endpoint)]={'Status':200 if body is not None else 404,'Body':body,'Header':{}}
    response_file=args.inputs/'hourly-responses.json';response_file.write_text(json.dumps(responses,ensure_ascii=False),encoding='utf-8')
    for db in (args.native,args.reference):
        with connect(db) as c,c.cursor() as q:
            for candidate in candidates:q.execute('INSERT INTO marketlens_import.hourly_armory_queue(source,region,realm,name,realm_key,name_key) VALUES(%s,%s,%s,%s,%s,%s) ON CONFLICT DO NOTHING',candidate)
    with connect(args.reference) as c,c.cursor() as q:
        for candidate in candidates:
            result=legacy['fetch'](API(),candidate);result['fetched_at']=AT
            legacy['save'](q,candidate,result,run_id,False)
    env=dict(os.environ,WC_INGEST_DATABASE_URL=f'postgres://wc_ingest@127.0.0.1:5433/{args.native}?sslmode=disable')
    run([args.binary,'hourly-armory','-limit','2','-spool',args.inputs/'native-spool','-responses',response_file,'-at',AT],env)
    report=compare(args.native,args.reference,['character_armory_profiles','character_armory_snapshots','character_armory_items','forever_armory_profiles','forever_armory_snapshots','forever_armory_items','forever_armory_talents'])
    (args.inputs/'hourly-parity.json').write_text(json.dumps(report,ensure_ascii=False,indent=2),encoding='utf-8')
    print(json.dumps(report['tables']))
    if report['differences']:raise SystemExit(1)

def main():
    p=argparse.ArgumentParser(description=__doc__);p.add_argument('job',choices=['hourly']);p.add_argument('--native',required=True);p.add_argument('--reference',required=True);p.add_argument('--inputs',type=Path,required=True);p.add_argument('--binary',type=Path,required=True);args=p.parse_args();hourly(args)

if __name__=='__main__':main()
