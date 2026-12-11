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
from types import SimpleNamespace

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

def rows(db,table,columns,where=""):
    with connect(db,True) as c,c.cursor() as q:
        q.execute('SELECT '+','.join(columns)+' FROM marketlens_import.'+table+(' WHERE '+where if where else ''))
        return sorted(json.dumps(dict(zip(columns,row)),ensure_ascii=False,sort_keys=True,default=str,separators=(',',':')) for row in q)

def compare(native,reference,tables,exclude=(),where=None,aliases=None):
    report={};differences={}
    with connect(reference,True) as c,c.cursor() as q:
        for table in tables:
            q.execute('SELECT column_name FROM information_schema.columns WHERE table_schema=%s AND table_name=%s ORDER BY ordinal_position',('marketlens_import',table))
            columns=[r[0] for r in q if r[0] not in ('identity_id','content_sha256','checked_at',*exclude)]
            filter=(where or {}).get(table,"");a,b=rows(reference,table,columns,filter),rows(native,(aliases or {}).get(table,table),columns,filter)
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
            legacy['save'](q,candidate,result,run_id,True)
    env=dict(os.environ,WC_INGEST_DATABASE_URL=f'postgres://wc_ingest@127.0.0.1:5433/{args.native}?sslmode=disable')
    run([args.binary,'hourly-armory','-limit','2','-spool',args.inputs/'native-spool','-responses',response_file,'-at',AT],env)
    report=compare(args.native,args.reference,['character_armory_profiles','character_armory_snapshots','character_armory_items','forever_armory_profiles','forever_armory_snapshots','forever_armory_items','forever_armory_talents','armory_item_variants','character_armory_gear','character_armory_equipped','character_armory_equipment_chars','character_armory_profession_tiers','character_armory_professions','character_armory_profession_chars','character_armory_titles','character_armory_slim','character_armory_builds','character_armory_details','forever_armory_item_variants','forever_armory_gear','forever_armory_equipped','forever_armory_equipment_chars','forever_talent_tooltips'])
    (args.inputs/'hourly-parity.json').write_text(json.dumps(report,ensure_ascii=False,indent=2),encoding='utf-8')
    print(json.dumps(report['tables']))
    if report['differences']:raise SystemExit(1)

def auctions(args):
    legacy=runpy.run_path(str(REPO/'tools/daily-auction-refresh.py'))
    body={'auctions':[{'id':1,'item':{'id':900001},'quantity':2,'unit_price':300},{'id':2,'item':{'id':900001},'quantity':3,'buyout':1200},{'id':3,'item':{'id':900002},'quantity':1,'bid':77},{'id':4,'item':{'id':82800,'pet_species_id':41},'quantity':1,'buyout':222}]}
    forever={'auctions':[{'id':1,'item':{'id':900001},'quantity':2,'unit_price':300},{'id':2,'item':{'id':900001},'quantity':3,'buyout':1200},{'id':3,'item':{'id':900002},'quantity':1,'buyout':77}]}
    commodities={'auctions':[{'id':5,'item':{'id':900001},'quantity':4,'unit_price':250}]}
    responses={};payloads={}
    def add(path,ns,body,stamp=None):
        url=f'https://us.api.blizzard.com/data/wow/{path}?namespace={ns}-us&locale=en_US'
        raw=json.dumps(body,ensure_ascii=False).encode();headers={'Last-Modified':stamp} if stamp else {}
        responses[url]={'Status':200,'Body':body,'Header':{k:[v] for k,v in headers.items()}};payloads[url]=(raw,headers)
    stamp='Thu, 10 Dec 2026 21:00:00 GMT'
    for ns in ['dynamic','dynamic-classic']:
        add('connected-realm/index',ns,{'connected_realms':[{'href':'https://us.api.blizzard.com/data/wow/connected-realm/42'}]})
        add('connected-realm/42',ns,{'realms':[{'name':'Test Realm'}]})
        add('connected-realm/42/auctions',ns,body,stamp)
    add('auctions/commodities','dynamic',body,stamp)
    add('ruleset/1/auctions/','dynamic-forever',{'auctions':[{'id':111},{'id':112}]})
    for house in [111,112]:
        add(f'ruleset/1/auctions/{house}','dynamic-forever',forever,stamp)
        add(f'ruleset/1/auctions/{house}/commodities','dynamic-forever',commodities,stamp)
    response_file=args.inputs/'auction-responses.json';response_file.write_text(json.dumps(responses,ensure_ascii=False),encoding='utf-8')
    catalog=args.inputs/'empty-retail-catalog.json';catalog.write_text('{}',encoding='utf-8');os.environ['WOWCENSUS_RETAIL_REALMS']=str(catalog)
    def request(url,**kwargs):
        if url=='https://oauth.battle.net/token':return b'{"access_token":"fixture"}',{}
        return payloads[url]
    legacy['API']['credentials']=lambda:('fixture','fixture');legacy['API']['request']=request
    with connect(args.reference) as c,c.cursor() as q:legacy['HOUSES']['ensure'](q)
    for db in [args.reference,args.native]:
        with connect(db) as c,c.cursor() as q:
            q.execute("SELECT market FROM marketlens_import.forever_auction_house_markets WHERE region='us' AND house_id=111");market=q.fetchone()[0]
            q.execute("INSERT INTO marketlens_import.datasets(game,source_game,updated_at) VALUES(%s,'forever','2026-12-09T00:00:00Z') ON CONFLICT DO NOTHING",('realm:'+market,))
    c=connect(args.reference)
    try:
        with c.cursor() as q:mapping=legacy['HOUSES']['verified_markets'](q)
        failures=legacy['refresh_markets'](c,SimpleNamespace(region=['us'],market=None,limit=2,publish=False),['retail','mop-classic','forever'],mapping)
        if failures:raise ValueError('legacy auction refresh failed')
    finally:c.close()
    env=dict(os.environ,WC_INGEST_DATABASE_URL=f'postgres://wc_ingest@127.0.0.1:5433/{args.native}?sslmode=disable')
    run([args.binary,'daily-auctions','-limit','2','-source','retail,mop-classic,forever','-region','us','-spool',args.inputs/'native-auction-spool','-responses',response_file,'-at',AT],env)
    report=compare(args.native,args.reference,['local_auction_snapshots','history','datasets'])
    (args.inputs/'auction-parity.json').write_text(json.dumps(report,ensure_ascii=False,indent=2),encoding='utf-8');print(json.dumps(report['tables']))
    if report['differences']:raise SystemExit(1)


def professions(args):
    legacy=runpy.run_path(str(REPO/'tools/daily-forever-professions.py'))
    item=json.loads((args.inputs/'forever-capture.json').read_text(encoding='utf-8'))
    p=item['profile'];region=item['region'];name=p['name_search'];slug=legacy['FOREVER']['slugify'](name)
    doc=item['endpoints']['professions']
    if not doc:raise ValueError('retained profession capture required')
    at='2026-12-10T23:00:00+00:00'
    url=lambda endpoint='':legacy['FOREVER']['api_url'](region,slug,endpoint)
    responses={url():{'Status':200,'Body':p},url('professions'):{'Status':200,'Body':doc}}
    class API:
        def get(self,url):
            r=responses[url];return r['Status'],r['Body'],None
    status,result=legacy['pull'](API(),(region,name,slug,p['id']))
    if status!=200:raise ValueError(status)
    result['fetched_at']=at
    with connect(args.reference) as c,c.cursor() as q:
        q.execute('INSERT INTO marketlens_import.forever_armory_runs(requested,options) VALUES(1,%s) RETURNING run_id',(Json({'source':'daily-professions'}),));run_id=q.fetchone()[0]
        legacy['FOREVER']['store_result'](q,run_id,result,7)
        q.execute('CREATE TABLE IF NOT EXISTS marketlens_import.forever_profession_checks(region text,character_id bigint,checked_at timestamptz,status integer,PRIMARY KEY(region,character_id))')
        q.execute('INSERT INTO marketlens_import.forever_profession_checks VALUES(%s,%s,%s,200) ON CONFLICT(region,character_id) DO UPDATE SET checked_at=excluded.checked_at,status=200',(region,p['id'],at))
    f=args.inputs/'profession-responses.json';f.write_text(json.dumps(responses,ensure_ascii=False),encoding='utf-8')
    env=dict(os.environ,WC_INGEST_DATABASE_URL=f'postgres://wc_ingest@127.0.0.1:5433/{args.native}?sslmode=disable')
    run([args.binary,'daily-professions','-limit','1','-spool',args.inputs/'native-profession-spool','-responses',f,'-at',at],env)
    report=compare(args.native,args.reference,['forever_armory_snapshots','forever_armory_items','forever_armory_talents','forever_profession_checks'],exclude=('run_id',))
    report['profile']=compare(args.native,args.reference,['forever_armory_profiles'],exclude=('run_id','fetched_at'))
    report['note']='Unchanged profile updates checked_at only in Go; legacy also rewrites fetched_at/run_id. Run ledger ids are operational metadata.'
    (args.inputs/'profession-parity.json').write_text(json.dumps(report,ensure_ascii=False,indent=2),encoding='utf-8');print(json.dumps(report))
    if report['differences'] or report['profile']['differences']:raise SystemExit(1)


def discovery(args):
    bliz=runpy.run_path(str(REPO/'tools/discover-blizzard-characters.py'))
    rio=runpy.run_path(str(REPO/'tools/discover-raiderio-characters.py'))
    schema=runpy.run_path(str(REPO/'tools/hourly-armory-refresh.py'))['SCHEMA']
    with connect(args.reference) as c,c.cursor() as q:
        q.execute(schema)
        q.execute("CREATE TABLE IF NOT EXISTS marketlens_import.blizzard_discovery_guild_checks(source text,region text,realm text,slug text,status integer,checked_at timestamptz,PRIMARY KEY(source,region,realm,slug))")
        q.execute("CREATE TABLE IF NOT EXISTS marketlens_import.blizzard_guild_rosters(source_game text,region text,realm_key text,name_key text,faction text,members jsonb,fetched_at timestamptz DEFAULT now(),PRIMARY KEY(source_game,region,realm_key,name_key,faction))")
        q.execute("CREATE TABLE IF NOT EXISTS marketlens_import.raiderio_discovery_cursor(region text PRIMARY KEY,season text,next_page integer)")
    responses={}
    def add(path,ns,body):responses[bliz['endpoint']('eu',path,ns)]={'Status':200,'Body':body}
    catalog={'test-realm':'Test Realm'}
    add('realm/index','dynamic-classic',{'realms':[{'slug':'test-realm','name':'Test Realm'}]})
    add('pvp-season/index','dynamic-classic',{'current_season':{'id':1}})
    add('pvp-season/1/pvp-leaderboard/index','dynamic-classic',{'leaderboards':[{'name':'2v2'}]})
    pvp={'id':900042,'name':'Paritypvper','realm':{'slug':'test-realm'}}
    add('pvp-season/1/pvp-leaderboard/2v2','dynamic-classic',{'entries':[{'character':pvp}]})
    with connect(args.reference) as c,c.cursor() as q:q.execute(bliz['QUEUE'],(Json([bliz['character_row']('mop-classic','eu',pvp,catalog,'Blizzard PvP','1:2v2')]),'mop-classic'))
    for source,ns,ch in [('mop-classic','profile-classic',{'id':900043,'name':'Parityguildie','realm':{'slug':'test-realm'}}),('forever','profile-forever',{'id':900044,'name':'Parityother','surname':'Hero','name_search':'Parityother Hero'})]:
        realm='test-realm' if source=='mop-classic' else ''
        guild={'id':900001,'name':'Parity Guild','faction':{'name':'Alliance'}}
        if source=='forever':guild['ruleset']={'id':1,'name':'Normal'}
        if realm:guild['realm']={'slug':realm}
        body={'guild':guild,'members':[{'character':ch}]}
        add('guild/'+(realm+'/' if realm else '')+'parity-guild/roster',ns,body)
        evidence=(realm+':' if realm else '')+'parity-guild'
        record=bliz['guild_roster_record'](source,'eu',body,catalog)
        with connect(args.reference) as c,c.cursor() as q:
            q.execute(bliz['QUEUE'],(Json([bliz['character_row'](source,'eu',ch,catalog,'Blizzard guild roster',evidence)]),source))
            q.execute("INSERT INTO marketlens_import.blizzard_guild_rosters(source_game,region,realm_key,name_key,faction,members) VALUES(%s,%s,%s,%s,%s,%s) ON CONFLICT DO NOTHING",record)
        with connect(args.native) as c,c.cursor() as q:q.execute("INSERT INTO marketlens_import.ingest_discovery_guild_queue(source,region,realm,slug) VALUES(%s,'eu',%s,'parity-guild') ON CONFLICT DO NOTHING",(source,realm))
    season='season-parity'
    def rio_url(path,**values):return 'https://raider.io/api/v1/mythic-plus/'+path+'?'+urllib.parse.urlencode(sorted(values.items()))
    responses[rio_url('static-data',expansion_id=11)]={'Status':200,'Body':{'seasons':[{'slug':season,'is_main_season':True,'starts':{'eu':'2026-01-01T00:00:00Z'},'ends':{'eu':'2027-01-01T00:00:00Z'}}]}}
    rankings=[{'run':{'roster':[{'character':{'id':900099,'name':'Parityrunner','region':{'slug':'eu'},'realm':{'name':'Test Realm','slug':'test-realm','wowRealmId':1}}},{'isBanned':True,'character':{'name':'Banned'}}]}}]
    responses[rio_url('runs',season=season,region='eu',dungeon='all',affixes='all',page=0)]={'Status':200,'Body':{'rankings':rankings}}
    with connect(args.reference) as c,c.cursor() as q:
        q.execute(rio['SEED'],(Json(list(rio['roster_members'](rankings,'eu'))),season))
        q.execute("INSERT INTO marketlens_import.raiderio_discovery_cursor VALUES('eu',%s,1) ON CONFLICT(region) DO UPDATE SET season=excluded.season,next_page=1",(season,))
    f=args.inputs/'discovery-responses.json';f.write_text(json.dumps(responses,ensure_ascii=False),encoding='utf-8')
    env=dict(os.environ,WC_INGEST_DATABASE_URL=f'postgres://wc_ingest@127.0.0.1:5433/{args.native}?sslmode=disable')
    with connect(args.native) as c,c.cursor() as q:q.execute("UPDATE marketlens_import.ingest_discovery_guild_queue SET due_at='infinity' WHERE slug<>'parity-guild'")
    for command,extra in [('blizzard-discovery',['-limit','2']),('raiderio-discovery',['-pages','1'])]:run([args.binary,command,'-region','eu','-spool',args.inputs/'native-discovery-spool','-responses',f,'-at',AT,*extra],env)
    report=compare(args.native,args.reference,['blizzard_character_discoveries','raiderio_character_discoveries','raiderio_discovery_cursor','blizzard_guild_rosters'],exclude=('discovered_at','fetched_at'))
    (args.inputs/'discovery-parity.json').write_text(json.dumps(report,ensure_ascii=False,indent=2),encoding='utf-8');print(json.dumps(report))
    if report['differences']:raise SystemExit(1)


def market(args):
    lua=b'WoWCensusDB = {realms = {["us:retail:ParityRealm-Alliance"] = {identity={region="us",regionID=1,game="retail",realmName="ParityRealm",faction="Alliance"},items={["900011"]={name="Parity Item",class={market="Test"},snaps={{t=1796932800,q=5,a=2,s=1,l=10,m=20,w=18,tc=100},{t=1797019200,q=6,a=3,s=2,l=12,m=21,w=19,tc=90}}}}}}}'
    f=args.inputs/'market-parity.lua';f.write_bytes(lua)
    body=json.loads(run(['node',REPO/'tools/export-realm-from-savedvariables.js',f]))
    legacy=runpy.run_path(str(REPO/'tools/import-savedvariables-pg.py'))
    with connect(args.reference) as c:
        with c.cursor() as q:q.execute('SET search_path TO marketlens_import')
        legacy['legacy'].import_market(legacy['PgDb'](c),body,hashlib.sha256(lua).hexdigest(),'retail')
    envelope=args.inputs/'market-submission.json';envelope.write_text(json.dumps({'source':'parity-market','id':'market-v1','edition':'retail','kind':'wowcensus_save_v1','payload':base64.b64encode(lua).decode()}),encoding='utf-8')
    env=dict(os.environ,WC_INGEST_DATABASE_URL=f'postgres://wc_ingest@127.0.0.1:5433/{args.native}?sslmode=disable')
    run([args.binary,'import','-file',envelope,'-spool',args.inputs/'native-market-spool'],env)
    report=compare(args.native,args.reference,['local_auction_snapshots','datasets'],where={'datasets':"game='realm:us:retail:ParityRealm'"})
    report['note']='Market dataset compared; separate empty raw collection dataset is census source bookkeeping.'
    (args.inputs/'market-parity.json').write_text(json.dumps(report,ensure_ascii=False,indent=2),encoding='utf-8');print(json.dumps(report))
    if report['differences']:raise SystemExit(1)


def ledger(args):
    legacy=runpy.run_path(str(REPO/'tools/import-journalator-pg.py'))
    f=Path(r'C:\Users\skarz\Documents\MarketLensData\companion-uploads\addons-20261210-125242\forever\journalator\0682f8dc-89a5-42c4-bc72-c5f2f2dd20c1.lua')
    raw=f.read_bytes();digest=hashlib.sha256(raw).hexdigest()
    if digest!='445eea9cd9a36fd50d5064856df414a375dd90feac640528b3a9b0c204beb0d5':raise ValueError('retained source changed')
    kind,edition,_,events=legacy['rows_from_file'](f)
    # Region verified by read-only source_sha256 lookup in the retained local import.
    region='us';occ={};new=0
    with connect(args.reference) as c,c.cursor() as q:
        legacy['schema'](q)
        for section,row in events:
            t=legacy['to_int'](row.get('t'))
            if t is None:continue
            row['t']=t;keyed=legacy['key_row'](section,row)
            base=(edition,region,keyed.get('realm'),row.get('char'),section,t,json.dumps(legacy['identity'](section,keyed),sort_keys=True))
            occ[base]=occ.get(base,0)+1;key=legacy['event_key'](edition,region,section,keyed,occ[base])
            item,name,qty,money=legacy['measures'](section,row)
            q.execute('INSERT INTO marketlens_import.addon_ledger_events(event_key,edition,source_game,region,realm,faction,character,section,t,item_id,item_name,quantity,money,row,source_sha256) VALUES(%s,%s,%s,%s,%s,%s,%s,%s,%s,%s,%s,%s,%s,%s,%s) ON CONFLICT DO NOTHING',(key,edition,legacy['source_game_for'](edition,row.get('realm')),region,row.get('realm'),row.get('faction'),row.get('char'),section,t,item,name,qty,money,Json(row),digest));new+=q.rowcount
        q.execute('INSERT INTO marketlens_import.addon_ledger_sources(sha256,kind,path,edition,region,rows,new_rows) VALUES(%s,%s,%s,%s,%s,%s,%s) ON CONFLICT DO NOTHING',(digest,kind,str(f),edition,region,len(events),new))
    envelope=args.inputs/'ledger-submission.json';envelope.write_text(json.dumps({'source':'parity-ledger','id':'retained-journalator-v1','edition':'forever','region':region,'filename':str(f),'kind':'addon_ledger_v1','payload':base64.b64encode(raw).decode()}),encoding='utf-8')
    env=dict(os.environ,WC_INGEST_DATABASE_URL=f'postgres://wc_ingest@127.0.0.1:5433/{args.native}?sslmode=disable')
    run([args.binary,'import','-file',envelope,'-spool',args.inputs/'native-ledger-spool'],env)
    report=compare(args.native,args.reference,['addon_ledger_events','addon_ledger_sources'],exclude=('imported_at',))
    (args.inputs/'ledger-parity.json').write_text(json.dumps(report,ensure_ascii=False,indent=2),encoding='utf-8');print(json.dumps(report))
    if report['differences']:raise SystemExit(1)


def combatlog(args):
    legacy=runpy.run_path(str(REPO/'tools/import-combatlog-pg.py'))
    f=Path(r'C:\Users\skarz\Documents\MarketLensData\companion-uploads\combatlogs-20261210-125345\d6839ee9-b8c5-44a7-8043-6837e15975da\WoWCombatLog-120926_184350.txt')
    raw=f.read_bytes()
    if hashlib.sha256(raw).hexdigest()!='b8a24796d2b4a71f5a07a47c634b36e6bc16550281d5b36cdd64779cd07cdfc6':raise ValueError('retained combat log changed')
    d=legacy['read_log'](f);key=legacy['file_key'](f)
    if not d['header_ok'] or not d['levels']:raise ValueError('advanced NPC evidence required')
    with connect(args.reference) as c,c.cursor() as q:legacy['schema'](q);legacy['store'](q,key,d)
    envelope=args.inputs/'combatlog-submission.json';envelope.write_text(json.dumps({'source':'parity-combatlog','id':'retained-combatlog-v3','edition':'forever','filename':f.name,'kind':'combatlog_v1','payload':base64.b64encode(raw).decode()}),encoding='utf-8')
    env=dict(os.environ,WC_INGEST_DATABASE_URL=f'postgres://wc_ingest@127.0.0.1:5433/{args.native}?sslmode=disable')
    run([args.binary,'import','-file',envelope,'-spool',args.inputs/'native-combatlog-spool'],env)
    children=['combatlog_npc_'+name for name in ['names','levels','abilities','places','instances','mechanics']]
    report=compare(args.native,args.reference,['combatlog_files',*children],exclude=('imported_at',),aliases={t:'ingest_'+t for t in children})
    report['note']='Native typed child generations join combatlog_files by file_key and content_sha256; old source generations remain until retention.'
    (args.inputs/'combatlog-parity.json').write_text(json.dumps(report,ensure_ascii=False,indent=2),encoding='utf-8');print(json.dumps(report))
    if report['differences']:raise SystemExit(1)


def classicplus(args):
    f=Path(r'C:\Users\skarz\Documents\MarketLensData\imports-classicplus\20261111-122826\ClassicPlus-1569959782176268360.lua')
    raw=f.read_bytes()
    run([sys.executable,REPO/'tools/import-classicplus-pg.py',f,'--dsn',f'host=127.0.0.1 port=5433 user=skarz dbname={args.reference}','--archive',args.inputs/'python-classicplus-archive'])
    envelope=args.inputs/'classicplus-submission.json';envelope.write_text(json.dumps({'source':'parity-classicplus','id':'retained-classicplus-v1','edition':'forever','filename':f.name,'kind':'classicplus_v1','payload':base64.b64encode(raw).decode()}),encoding='utf-8')
    env=dict(os.environ,WC_INGEST_DATABASE_URL=f'postgres://wc_ingest@127.0.0.1:5433/{args.native}?sslmode=disable')
    run([args.binary,'import','-file',envelope,'-spool',args.inputs/'native-classicplus-spool'],env)
    report=compare(args.native,args.reference,['external_classicplus_sources','external_classicplus_characters'],exclude=('archive_path','imported_at'))
    (args.inputs/'classicplus-parity.json').write_text(json.dumps(report,ensure_ascii=False,indent=2),encoding='utf-8');print(json.dumps(report))
    if report['differences']:raise SystemExit(1)


def auctionator(args):
    f=Path(r'C:\Users\skarz\Documents\MarketLensData\companion-uploads\addons-20261126-200126\forever\auctionator\cfc5b595-f1b8-45ad-bb43-e9c93ab1080d.lua')
    raw=f.read_bytes();m=json.loads(f.with_suffix('.json').read_text(encoding='utf-8'))
    if hashlib.sha256(raw).hexdigest()!='ba32d607928875b40374ee7fd7283eefac542844875316a4bf5592ec28f72925':raise ValueError('retained Auctionator source changed')
    run([sys.executable,REPO/'tools/import-auctionator-prices-pg.py',f,'--region','us','--dsn',f'host=127.0.0.1 port=5433 user=skarz dbname={args.reference}'])
    envelope=args.inputs/'auctionator-submission.json';envelope.write_text(json.dumps({'source':'parity-auctionator','id':m['receiptId'],'edition':'forever','region':'us','account_id':m['accountId'],'uploaded_at':m.get('createdAt'),'filename':f.name,'kind':'auctionator_prices_v1','payload':base64.b64encode(raw).decode()}),encoding='utf-8')
    env=dict(os.environ,WC_INGEST_DATABASE_URL=f'postgres://wc_ingest@127.0.0.1:5433/{args.native}?sslmode=disable')
    run([args.binary,'import','-file',envelope,'-spool',args.inputs/'native-auctionator-spool'],env)
    report=compare(args.native,args.reference,['auctionator_price_sources','auctionator_price_days'],exclude=('imported_at',))
    (args.inputs/'auctionator-parity.json').write_text(json.dumps(report,ensure_ascii=False,indent=2),encoding='utf-8');print(json.dumps(report))
    if report['differences']:raise SystemExit(1)


def foreverpulse(args):
    legacy=runpy.run_path(str(REPO/'tools/import-foreverpulse-verified-pg.py'))
    original=Path(r'C:\Users\skarz\Documents\MarketLensData\imports\foreverpulse-verified-1364dc8806aa\verified-20261114-all-clean.jsonl')
    with original.open('rb') as stream:raw=b''.join(next(stream) for _ in range(100))
    sample=args.inputs/'verified-sample-100.jsonl';sample.write_bytes(raw)
    globals=legacy['main'].__globals__;globals['DATA']=args.inputs/'python-foreverpulse-archive'
    previous=sys.argv;sys.argv=['import-verified',str(sample),'--dsn',f'host=127.0.0.1 port=5433 user=skarz dbname={args.reference}']
    try:legacy['main']()
    finally:sys.argv=previous
    env=dict(os.environ,WC_INGEST_DATABASE_URL=f'postgres://wc_ingest@127.0.0.1:5433/{args.native}?sslmode=disable')
    def native(kind,payload,filename,id):
        envelope=args.inputs/(id+'-submission.json');envelope.write_text(json.dumps({'source':'parity-pulse','id':id,'edition':'forever','filename':filename,'kind':kind,'payload':base64.b64encode(payload).decode()}),encoding='utf-8');run([args.binary,'import','-file',envelope,'-spool',args.inputs/'native-pulse-spool'],env)
    native('foreverpulse_verified_v1',raw,sample.name,'verified-sample-100')
    who=runpy.run_path(str(REPO/'tools/import-foreverpulse-who-pg.py'));g=who['main'].__globals__
    rawpath=Path(r'C:\Users\skarz\Documents\MarketLensData\imports\foreverpulse-b8febc1f1b07\ForeverPulse.lua')
    output=Path(r'C:\Users\skarz\Documents\Codex\2026-11-05\de-2\outputs')
    g['SOURCE']=rawpath;g['OUTPUT']=output;g['DATA']=args.inputs/'python-foreverpulse-archive';g['DSN']=f'host=127.0.0.1 port=5433 user=skarz dbname={args.reference}'
    who['main']()
    payload=json.dumps({'raw':base64.b64encode(rawpath.read_bytes()).decode(),'summary':json.loads((output/'foreverpulse-cleaning-summary.json').read_text(encoding='utf-8')),'csv':(output/'foreverpulse-who-batches.csv').read_text(encoding='utf-8')}).encode()
    native('foreverpulse_who_v1',payload,'ForeverPulse-reviewed.json','reviewed-who-batches')
    report=compare(args.native,args.reference,['external_verified_sources','external_verified_characters','external_who_sources','external_who_batches','external_who_sightings'],exclude=('imported_at',))
    (args.inputs/'foreverpulse-parity.json').write_text(json.dumps(report,ensure_ascii=False,indent=2),encoding='utf-8');print(json.dumps(report))
    if report['differences']:raise SystemExit(1)


def dungeons(args):
    f=Path(r'C:\Users\skarz\Documents\MarketLensData\companion-uploads\addons-20261210-125242\forever\dungeonjournal\1724aabb-58eb-44ce-ba62-f8fa5fa55c34.lua')
    raw=f.read_bytes();m=json.loads(f.with_suffix('.json').read_text(encoding='utf-8'))
    root=args.inputs/'dungeon-sample';target=root/'addons-fixture'/'forever'/'dungeonjournal'/f.name;target.parent.mkdir(parents=True,exist_ok=True);target.write_bytes(raw);target.with_suffix('.json').write_text(json.dumps(m),encoding='utf-8')
    run([sys.executable,REPO/'tools/import-dungeon-runs-pg.py',root,'--dsn',f'host=127.0.0.1 port=5433 user=skarz dbname={args.reference}'])
    envelope=args.inputs/'dungeon-submission.json';envelope.write_text(json.dumps({'source':'parity-dungeons','id':m['receiptId'],'edition':'forever','account_id':m.get('accountId') or m.get('sourceId'),'filename':f.name,'kind':'dungeon_runs_v1','payload':base64.b64encode(raw).decode()}),encoding='utf-8')
    env=dict(os.environ,WC_INGEST_DATABASE_URL=f'postgres://wc_ingest@127.0.0.1:5433/{args.native}?sslmode=disable');run([args.binary,'import','-file',envelope,'-spool',args.inputs/'native-dungeon-spool'],env)
    report=compare(args.native,args.reference,['dungeon_runs','dungeon_run_kills','dungeon_run_loot'])
    (args.inputs/'dungeon-parity.json').write_text(json.dumps(report,ensure_ascii=False,indent=2),encoding='utf-8');print(json.dumps(report))
    if report['differences']:raise SystemExit(1)

def tw(args):
    f=Path(r'C:\Users\skarz\Documents\MarketLensData\imports\20261116-tw-names\tw_names.csv')
    legacy=runpy.run_path(str(REPO/'tools/import-tw-csv-pg.py'))
    legacy['main'].__globals__['DATA_DIR']=args.inputs/'python-tw-archive'
    previous=sys.argv;sys.argv=['import-tw',str(f),'--no-candidates','--dsn',f'host=127.0.0.1 port=5433 user=skarz dbname={args.reference}']
    try:legacy['main']()
    finally:sys.argv=previous
    envelope=args.inputs/'tw-submission.json';envelope.write_text(json.dumps({'source':'parity-tw','id':hashlib.sha256(f.read_bytes()).hexdigest(),'edition':'forever','region':'tw','filename':f.name,'kind':'tw_characters_csv_v1','uploaded_at':AT,'payload':base64.b64encode(f.read_bytes()).decode()}),encoding='utf-8')
    env=dict(os.environ,WC_INGEST_DATABASE_URL=f'postgres://wc_ingest@127.0.0.1:5433/{args.native}?sslmode=disable')
    run([args.binary,'import','-file',envelope,'-spool',args.inputs/'native-tw-spool'],env)
    report=compare(args.native,args.reference,['external_tw_characters'],exclude=('imported_at',))
    (args.inputs/'tw-parity.json').write_text(json.dumps(report,ensure_ascii=False,indent=2),encoding='utf-8');print(json.dumps(report))
    if report['differences']:raise SystemExit(1)


def sellers(args):
    raw=b'WoWCensusDB={realms={["eu:retail:Seller Realm-Alliance"]={identity={region="eu",game="retail",regionID=3,realmName="Seller Realm",faction="Alliance"},lastSellerScanStats={ownerCoverage=0.625},sellers={["Hero-Seller Realm"]={firstSeen=1794000000,lastSeen=1794001000,seenCount=2,listings={["1"]={q=2,l=10},["2"]={q=3,l=20}},hist={{t=1794001000,items=2,qty=5,value=80}}}}}}}'
    source=args.inputs/'seller-source.lua';source.write_bytes(raw)
    body=json.loads(run(['node','tools/export-realm-from-savedvariables.js',source,'--realm=eu:retail:Seller Realm-Alliance','--sellers','--flavor=retail']))
    legacy=runpy.run_path(str(REPO/'tools/import-savedvariables-pg.py'))
    with connect(args.reference) as conn:
        db=legacy['PgDb'](conn);db.execute('SET search_path TO marketlens_import');legacy['legacy'].import_sellers(db,body,'retail')
    envelope=args.inputs/'seller-submission.json';envelope.write_text(json.dumps({'source':'parity-sellers','id':'seller-fixture','edition':'retail','kind':'wowcensus_save_v1','payload':base64.b64encode(raw).decode()}),encoding='utf-8')
    env=dict(os.environ,WC_INGEST_DATABASE_URL=f'postgres://wc_ingest@127.0.0.1:5433/{args.native}?sslmode=disable')
    run([args.binary,'import','-file',envelope,'-spool',args.inputs/'native-seller-spool'],env)
    report=compare(args.native,args.reference,['sellers','seller_listings'])
    (args.inputs/'seller-parity.json').write_text(json.dumps(report,ensure_ascii=False,indent=2),encoding='utf-8');print(json.dumps(report))
    if report['differences']:raise SystemExit(1)


def main():
    p=argparse.ArgumentParser(description=__doc__);p.add_argument('job',choices=['hourly','auctions','professions','discovery','market','ledger','combatlog','classicplus','auctionator','foreverpulse','dungeons','tw','sellers']);p.add_argument('--native',required=True);p.add_argument('--reference',required=True);p.add_argument('--inputs',type=Path,required=True);p.add_argument('--binary',type=Path,required=True);args=p.parse_args();{'hourly':hourly,'auctions':auctions,'professions':professions,'discovery':discovery,'market':market,'ledger':ledger,'combatlog':combatlog,'classicplus':classicplus,'auctionator':auctionator,'foreverpulse':foreverpulse,'dungeons':dungeons,'tw':tw,'sellers':sellers}[args.job](args)

if __name__=='__main__':main()
