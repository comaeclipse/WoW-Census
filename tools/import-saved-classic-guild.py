from pathlib import Path
import runpy,json,datetime
import psycopg2
from psycopg2.extras import Json
import sys,urllib.parse
base=Path(sys.argv[1]).resolve()
guild=json.loads((base/'guild-profile.json').read_text())
region=urllib.parse.urlsplit(guild['_links']['self']['href']).hostname.split('.')[0]
realm_name=guild['realm']['name'];realm_slug=guild['realm']['slug']
cutoff=int(datetime.datetime(2026,9,23,5,tzinfo=datetime.timezone.utc).timestamp()*1000)
armory=runpy.run_path('/srv/wowcensus/tools/hourly-armory/sync-character-armory.py')
discovery=runpy.run_path('/srv/wowcensus/tools/hourly-armory/discover-blizzard-characters.py')
summary=json.loads((base/'summary.json').read_text());fetched=datetime.datetime.fromisoformat(summary['completed_at']);batch=base.name
import os,pwd
all_data={f:json.loads(f.read_text()) for f in list(base.glob('guild-*.json'))+list((base/'characters').glob('*.json'))}
os.seteuid(pwd.getpwnam('postgres').pw_uid)
conn=psycopg2.connect('dbname=marketlens user=postgres',application_name='saved-classic-guild-import')
counts={'profiles':0,'misses':0,'newer_profiles_preserved':0,'raw_resources':0,'new_profiles':0,'skipped_old_new_characters':0,'skipped_unavailable_new_characters':0}
with conn,conn.cursor() as cur:
 cur.execute("SET LOCAL lock_timeout='10s'");cur.execute("SET LOCAL statement_timeout='120s'")
 cur.execute('''CREATE TABLE IF NOT EXISTS marketlens_import.blizzard_api_pull_archives (
 batch_id text NOT NULL,source_game text NOT NULL,region text NOT NULL,resource_key text NOT NULL,
 fetched_at timestamptz NOT NULL,payload jsonb NOT NULL,stored_at timestamptz NOT NULL DEFAULT now(),
 PRIMARY KEY(batch_id,resource_key))''')
 cur.execute('SELECT count(*) FROM marketlens_import.blizzard_api_pull_archives WHERE batch_id=%s',(batch,))
 if cur.fetchone()[0]:raise SystemExit('Batch already imported; no changes made')
 roster_members=all_data[base/'guild-roster.json']['members']
 ids=[m['character']['id'] for m in roster_members]
 names=[m['character']['name'].lower() for m in roster_members]
 cur.execute("SELECT character_id FROM marketlens_import.character_armory_profiles WHERE source_game='classic' AND region=%s AND character_id=ANY(%s)",(region,ids))
 known_ids={r[0] for r in cur.fetchall()}
 cur.execute("SELECT lower(name),regexp_replace(lower(realm),'[^[:alnum:]]','','g') FROM marketlens_import.characters WHERE source_game='classic' AND lower(name)=ANY(%s) AND marketlens_import.collection_region_at(game,last_seen)=%s",(names,region))
 known_census=set(cur.fetchall())
 for f in sorted(all_data):
  d=all_data[f]
  if f.parent.name=='characters':
   ch=d['roster']['character'];pr=d['endpoints']['profile'];rk=''.join(c for c in ch['realm']['slug'].lower() if c.isalnum())
   known=ch['id'] in known_ids or (ch['name'].lower(),rk) in known_census
   if not known:
    if pr['status']!=200:
     counts['skipped_unavailable_new_characters']+=1;continue
    if (pr['data'].get('last_login_timestamp') or 0)<cutoff:
     counts['skipped_old_new_characters']+=1;continue
    counts['new_profiles']+=1
  cur.execute('INSERT INTO marketlens_import.blizzard_api_pull_archives(batch_id,source_game,region,resource_key,fetched_at,payload) VALUES (%s,%s,%s,%s,%s,%s)',(batch,'classic',region,str(f.relative_to(base)),fetched,Json(d)));counts['raw_resources']+=1
  if f.parent.name!='characters':continue
  c=d['roster']['character'];e=d['endpoints'];p=e['profile'];realm=c['realm']['slug'];name=c['name']
  if p['status']==200:
   cur.execute('SELECT fetched_at FROM marketlens_import.character_armory_profiles WHERE source_game=%s AND region=%s AND character_id=%s',('classic',region,p['data']['id']));previous=cur.fetchone()
   if previous and previous[0]>fetched:counts['newer_profiles_preserved']+=1
   else:
    row={'source':'classic','region':region,'realm':p['data'].get('realm',{}).get('name',realm_name),'realm_slug':realm,'name':name,'name_slug':name.lower(),'profile':p['data'],'endpoints':{k:v['data'] for k,v in e.items() if k in armory['ENDPOINTS'] and v['status']==200},'endpoint_status':{k:v['status'] for k,v in e.items() if k!='profile'}}
    armory['save'](cur,row)
    cur.execute('UPDATE marketlens_import.character_armory_profiles SET fetched_at=%s WHERE source_game=%s AND region=%s AND character_id=%s',(fetched,'classic',region,p['data']['id']));counts['profiles']+=1
   ms=p['data'].get('last_login_timestamp')
   if ms:cur.execute('''INSERT INTO marketlens_import.guild_roster_activity(source_game,region,character_id,last_login_at) VALUES (%s,%s,%s,to_timestamp(%s/1000.0)) ON CONFLICT(source_game,region,character_id) DO UPDATE SET last_login_at=GREATEST(guild_roster_activity.last_login_at,excluded.last_login_at)''',('classic',region,p['data']['id'],ms))
  elif p['status'] in (403,404):
   cur.execute('''INSERT INTO marketlens_import.character_armory_misses(source_game,region,realm,name,status,checked_at) VALUES (%s,%s,%s,%s,%s,%s) ON CONFLICT(source_game,region,realm,name) DO UPDATE SET status=excluded.status,checked_at=excluded.checked_at WHERE character_armory_misses.checked_at<excluded.checked_at''',('classic',region,realm_name,name,p['status'],fetched));counts['misses']+=1
 roster=all_data[base/'guild-roster.json']
 record=discovery['guild_roster_record']('classic',region,roster,{realm_slug:realm_name})
 assert record and len(roster['members'])==summary['roster_members']
 cur.execute('''INSERT INTO marketlens_import.blizzard_guild_rosters(source_game,region,realm_key,name_key,faction,members,fetched_at) VALUES (%s,%s,%s,%s,%s,%s,%s) ON CONFLICT(source_game,region,realm_key,name_key,faction) DO UPDATE SET members=excluded.members,fetched_at=excluded.fetched_at WHERE blizzard_guild_rosters.fetched_at<excluded.fetched_at''',(*record,fetched))
print(json.dumps({'committed':True,'batch':batch,**counts}))
conn.close()
