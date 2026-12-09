import json
from pathlib import Path
import runpy
import tempfile
from types import SimpleNamespace
import unittest
from unittest.mock import patch
import uuid

import psycopg2
from psycopg2 import sql

W = runpy.run_path(str(Path(__file__).with_name('character-workspace.py')))


class WorkspaceTests(unittest.TestCase):
    def test_manual_aotc_url(self):
        self.assertEqual(W['G']['parse_guild_url'](
            'https://www.aotc.gg/forever/guild/us/roleplay-pvp/ironsworn%20regiment'),
            ('forever','us','','ironsworn regiment'))

    def test_inventory_newer_profile_survives_census_and_old_profile(self):
        with tempfile.TemporaryDirectory() as folder:
            db = W['open_db'](Path(folder)/'characters.sqlite')
            W['put'](db,'forever','us','','Test Hero',cid=1,level=40,guild=None,fetched='2026-12-04T00:00:00+00:00')
            W['put'](db,'forever','us','CAMWOW US1','Test Hero',level=20,guild='Old',census=100)
            W['put'](db,'forever','us','','Test Hero',cid=2,level=30,guild='Stale',fetched='2026-12-03T00:00:00+00:00')
            self.assertEqual(db.execute('SELECT count(*),character_id,level,guild,census_at FROM characters').fetchone(),(1,1,40,None,100))
            db.close()

    def test_atomic_local_response_and_provenance(self):
        with tempfile.TemporaryDirectory() as folder:
            db = W['open_db'](Path(folder)/'characters.sqlite')
            key = W['put'](db,'retail','us','Stormrage','Test')
            db.execute('INSERT INTO discoveries VALUES (?,?,?,?,?,?)',(*key,'https://raider.io/example','now'))
            r = dict(source='retail',region='us',realm='Stormrage',name='Test',status=404,
                     fetched_at='2026-12-04T00:00:00+00:00')
            digest = W['save_response'](db,r)
            row = db.execute('SELECT sha256,payload FROM outbox').fetchone()
            self.assertEqual(row[0],digest)
            self.assertEqual(json.loads(row[1])['discovery_refs'],['https://raider.io/example'])
            self.assertEqual(db.execute('SELECT status FROM characters').fetchone()[0],404)
            db.close()

    def test_url_collection_only_fetches_that_discovery(self):
        with tempfile.TemporaryDirectory() as folder:
            db = W['open_db'](Path(folder)/'characters.sqlite')
            chosen = W['put'](db,'forever','us','','Chosen Hero')
            W['put'](db,'forever','us','','Other Hero')
            db.execute('INSERT INTO discoveries VALUES (?,?,?,?,?,?)',(*chosen,'guild-link','now'))
            db.commit()
            class API:
                def __init__(self,*a): pass
                def get(self,url): return 404,None
            args = SimpleNamespace(source='forever',rate=5,max_age=24,url='guild-link',limit=10,full=False,workers=1,min_level=10)
            with patch.dict(W['collect'].__globals__,credentials=lambda source:API):
                W['collect'](args,db)
            payloads = [json.loads(row[0]) for row in db.execute('SELECT payload FROM outbox')]
            self.assertEqual([r['name'] for r in payloads],['Chosen Hero'])
            db.close()


class PushIntegrationTests(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        cls.admin = psycopg2.connect(W['LOCAL_DSN'])
        cls.admin.autocommit = True
        cls.name = 'test_char_workspace_'+uuid.uuid4().hex
        with cls.admin.cursor() as cur:
            cur.execute(sql.SQL('CREATE DATABASE {}').format(sql.Identifier(cls.name)))
        cls.dsn = 'host=127.0.0.1 port=5433 dbname='+cls.name+' user=skarz'
        with psycopg2.connect(cls.dsn) as conn,conn.cursor() as cur:
            cur.execute('CREATE SCHEMA marketlens_import')
            cur.execute('CREATE TABLE marketlens_import.characters(source_game text,last_seen bigint,name text,level integer,game text)')
            cur.execute("CREATE FUNCTION marketlens_import.collection_region_at(text,bigint) RETURNS text LANGUAGE sql IMMUTABLE AS $$ SELECT 'us'::text $$")
            W['F']['schema'](cur)
            W['S']['schema'](cur)
            cur.execute('''CREATE TABLE marketlens_import.guild_roster_activity(source_game text,region text,
              character_id bigint,last_login_at timestamptz,PRIMARY KEY(source_game,region,character_id))''')
            migration = Path(__file__).with_name('character-workspace-pg.sql').read_text()
            cur.execute(migration[:migration.index('ALTER TABLE')])
            cleanup=Path(__file__).with_name('character-cleanup-pg.sql').read_text()
            cur.execute('\n'.join(line for line in cleanup.splitlines() if ' OWNER TO ' not in line))

    @classmethod
    def tearDownClass(cls):
        with cls.admin.cursor() as cur:
            cur.execute(sql.SQL('DROP DATABASE {} WITH (FORCE)').format(sql.Identifier(cls.name)))
        cls.admin.close()

    def standard_result(self):
        return dict(source='retail',region='us',realm='Stormrage',realm_slug='stormrage',name='Test',name_slug='test',
                    status=200,fetched_at='2026-12-04T00:00:00+00:00',
                    profile=dict(id=990,name='Test',level=20,realm={'id':1,'name':'Stormrage','slug':'stormrage'}),
                    endpoints={},endpoint_status={})

    def test_cleanup_policy_matches_postgres(self):
        C=W['C'];t=C['epoch']('2026-12-05T12:00:00+00:00');day=86400
        base=dict(identity_verified=True,api_verified=True,character_ids=[1],max_level=20,
                  last_success=t-60*day,failures=[t-40*day,t-10*day,t])
        variants=[{},base,{**base,'identity_verified':False},{**base,'api_verified':False},
                  {**base,'character_ids':[1,2]},{**base,'last_success':t},
                  {**base,'last_activity':t},dict(max_level=1,identity_verified=True,
                    level1_first=t-40*day,level1_last=t,last_activity=t-120*day),
                  dict(legacy_404=True,last_success=t-60*day,legacy_miss_at=t-10*day)]
        from psycopg2.extras import Json
        with psycopg2.connect(self.dsn) as conn,conn.cursor() as cur:
            for evidence in variants:
                evidence=C['merge']({},evidence)
                cur.execute('SELECT marketlens_import.character_cleanup_decision(%s,%s)',(Json(evidence),t))
                self.assertEqual(cur.fetchone()[0],C['evaluate'](evidence,t))

    def test_metadata_only_bundle_is_replay_safe_and_does_not_write_profiles(self):
        import gzip,hashlib,sys
        with tempfile.TemporaryDirectory() as folder:
            bundle=Path(folder)/'cleanup.jsonl.gz';state=Path(folder)/'state.json'
            row=dict(kind='cleanup_evidence',source='forever',region='us',realm='',name='Cleanup Only',
                     status=0,fetched_at='2026-12-05T00:00:00+00:00',
                     cleanup_evidence=dict(max_level=1,last_activity=1700000000))
            raw=json.dumps(row);digest=hashlib.sha256(raw.encode()).hexdigest()
            with gzip.open(bundle,'wt',encoding='utf-8') as stream:stream.write(json.dumps({'sha256':digest,'payload':raw})+'\n')
            module=runpy.run_path(str(Path(__file__).with_name('import-character-bundle.py')))
            with patch.object(sys,'argv',['bundle',str(bundle),'--state',str(state),'--dsn',self.dsn]):
                module['main']();module['main']()
            self.assertEqual(json.loads(state.read_text())['sources'],[])
            with psycopg2.connect(self.dsn) as conn,conn.cursor() as cur:
                cur.execute("SELECT count(*) FROM marketlens_import.character_cleanup_evidence WHERE name='Cleanup Only'")
                self.assertEqual(cur.fetchone()[0],1)
                cur.execute("SELECT count(*) FROM marketlens_import.forever_armory_profiles WHERE full_name='Cleanup Only'")
                self.assertEqual(cur.fetchone()[0],0)

    def test_live_profile_from_another_importer_clears_cleanup_candidate(self):
        from psycopg2.extras import Json
        t=W['C']['epoch']('2026-12-05T12:00:00+00:00');day=86400
        evidence=dict(identity_verified=True,api_verified=True,character_ids=[1],max_level=1,
                      level1_first=t-40*day,level1_last=t,last_activity=t-120*day)
        with psycopg2.connect(self.dsn) as conn,conn.cursor() as cur:
            cur.execute('''INSERT INTO marketlens_import.character_cleanup_evidence
              (source_game,region,realm_key,name_key,name,evidence) VALUES ('forever','us','','trigger hero','Trigger Hero',%s)''',(Json(evidence),))
            cur.execute("SELECT decision->>'state' FROM marketlens_import.character_cleanup_review WHERE name='Trigger Hero'")
            self.assertEqual(cur.fetchone()[0],'eligible')
            result=dict(source='forever',region='us',name='Trigger Hero',slug='trigger-hero',status=200,
                        fetched_at='2026-12-05T12:00:00+00:00',profile=dict(id=1,name='Trigger',surname='Hero',level=20),
                        endpoints={},endpoint_status={})
            cur.execute("INSERT INTO marketlens_import.forever_armory_runs(requested,options) VALUES (1,'{}') RETURNING run_id")
            W['F']['store_result'](cur,cur.fetchone()[0],result,7,profile_only=True)
            cur.execute("SELECT evidence->>'max_level',decision->>'state' FROM marketlens_import.character_cleanup_review WHERE name='Trigger Hero'")
            self.assertEqual(cur.fetchone(),('20','clear'))

    def test_live_census_sighting_and_progression_disqualify_level_one(self):
        from psycopg2.extras import Json
        t=W['C']['epoch']('2026-12-05T12:00:00+00:00');day=86400
        evidence=dict(identity_verified=True,max_level=1,level1_first=t-40*day,
                      level1_last=t,last_activity=t-120*day)
        with psycopg2.connect(self.dsn) as conn,conn.cursor() as cur:
            cur.execute('''INSERT INTO marketlens_import.character_cleanup_evidence
              (source_game,region,realm_key,name_key,name,evidence) VALUES ('forever','us','','census hero','Census Hero',%s)''',(Json(evidence),))
            cur.execute("SELECT decision->>'state' FROM marketlens_import.character_cleanup_review WHERE name='Census Hero'")
            self.assertEqual(cur.fetchone()[0],'eligible')
            cur.execute("INSERT INTO marketlens_import.characters VALUES ('forever',%s,'Census Hero',1,'realm:us:test')",(t,))
            cur.execute("SELECT decision->>'state' FROM marketlens_import.character_cleanup_review WHERE name='Census Hero'")
            self.assertEqual(cur.fetchone()[0],'watch')
            cur.execute("UPDATE marketlens_import.characters SET level=20 WHERE name='Census Hero'")
            cur.execute("SELECT decision->>'state' FROM marketlens_import.character_cleanup_review WHERE name='Census Hero'")
            self.assertEqual(cur.fetchone()[0],'clear')

    def test_historical_profile_level_vetoes_stale_level_one_inventory(self):
        from psycopg2.extras import Json
        t=W['C']['epoch']('2026-12-05T12:00:00+00:00');day=86400
        with psycopg2.connect(self.dsn) as conn,conn.cursor() as cur:
            result=dict(source='forever',region='us',name='History Hero',slug='history-hero',status=200,
                        fetched_at='2026-12-05T12:00:00+00:00',profile=dict(id=1007,name='History',surname='Hero',level=20),
                        endpoints={},endpoint_status={})
            cur.execute("INSERT INTO marketlens_import.forever_armory_runs(requested,options) VALUES (1,'{}') RETURNING run_id")
            W['F']['store_result'](cur,cur.fetchone()[0],result,7,profile_only=True)
            cur.execute("UPDATE marketlens_import.forever_armory_profiles SET level=1 WHERE character_id=1007")
            evidence=dict(identity_verified=True,max_level=1,character_ids=[1007],level1_first=t-40*day,
                          level1_last=t,last_activity=t-120*day)
            cur.execute('''INSERT INTO marketlens_import.character_cleanup_evidence
              (source_game,region,realm_key,name_key,name,evidence) VALUES ('forever','us','','history hero','History Hero',%s)''',(Json(evidence),))
            cur.execute("SELECT evidence->>'max_level',decision->>'state' FROM marketlens_import.character_cleanup_review WHERE name='History Hero'")
            self.assertEqual(cur.fetchone(),('20','clear'))

    def test_profile_only_preserves_history_and_rejects_older_profile(self):
        with psycopg2.connect(self.dsn) as conn,conn.cursor() as cur:
            r = self.standard_result()
            r['profile']['id'] = 991
            r['name'] = r['profile']['name'] = 'Gear'
            r['endpoints'] = {'equipment':{'equipped_items':[]}}
            W['S']['save'](cur,r)
            r['fetched_at'] = '2026-12-04T02:00:00+00:00'
            r['profile']['level'] = 40
            r['endpoints'] = {}
            W['S']['save'](cur,r,profile_only=True)
            r['fetched_at'] = '2026-12-04T01:00:00+00:00'
            r['profile']['level'] = 30
            W['S']['save'](cur,r,profile_only=True)
            cur.execute('SELECT level FROM marketlens_import.character_armory_profiles WHERE character_id=991')
            self.assertEqual(cur.fetchone()[0],40)
            cur.execute('SELECT count(*),count(equipment_json) FROM marketlens_import.character_armory_snapshots WHERE character_id=991')
            self.assertEqual(cur.fetchone(),(1,1))

    def test_forever_profile_only_preserves_gear_and_talent_snapshot(self):
        with psycopg2.connect(self.dsn) as conn,conn.cursor() as cur:
            row = dict(region='eu',name='Gear Hero',slug='gear-hero',status=200,error=None,
                       fetched_at='2026-12-04T00:00:00+00:00',profile=dict(id=993,name='Gear',surname='Hero'),
                       endpoints={'equipment':{'equipped_items':[]}},endpoint_status={})
            W['F']['store_result'](cur,1,row,7)
            row['fetched_at'] = '2026-12-04T02:00:00+00:00'
            row['endpoints'] = {}
            W['F']['store_result'](cur,1,row,7,profile_only=True)
            cur.execute('SELECT count(*),count(equipment_json) FROM marketlens_import.forever_armory_snapshots WHERE character_id=993')
            self.assertEqual(cur.fetchone(),(1,1))

    def test_failed_push_keeps_unacknowledged_payload(self):
        with tempfile.TemporaryDirectory() as folder:
            db = W['open_db'](Path(folder)/'characters.sqlite')
            W['save_response'](db,self.standard_result())
            with patch.dict(W['F'],transaction_retry=lambda *a,**kw: (_ for _ in ()).throw(RuntimeError('unavailable'))):
                with self.assertRaises(RuntimeError):
                    W['push'](SimpleNamespace(dsn=self.dsn),db)
            self.assertEqual(db.execute('SELECT count(*) FROM outbox WHERE payload IS NOT NULL').fetchone()[0],1)
            db.close()

    def test_late_received_profile_is_not_missed_by_freshness_watermark(self):
        with psycopg2.connect(self.dsn) as conn,conn.cursor() as cur:
            row = self.standard_result()
            row.update(source='classic',name='Late',fetched_at='2000-01-01T00:00:00+00:00')
            row['profile'].update(id=994,name='Late')
            W['S']['save'](cur,row,profile_only=True)
            cur.execute('''INSERT INTO marketlens_import.character_pull_receipts
              (sha256,source_game,region,fetched_at,character_id) VALUES (%s,'classic','us',%s,994)''',
                        ('f'*64,row['fetched_at']))
        with tempfile.TemporaryDirectory() as folder:
            db = W['open_db'](Path(folder)/'characters.sqlite')
            from datetime import datetime,timezone,timedelta
            with db:
                W['set_checkpoint'](db,'local-profile-watermark',W['stamp'](datetime.now(timezone.utc)-timedelta(minutes=1)))
            W['sync_profiles'](SimpleNamespace(dsn=self.dsn),db)
            self.assertEqual(db.execute('SELECT name FROM characters WHERE character_id=994').fetchone()[0],'Late')
            db.close()

    def test_other_push_keeps_an_active_hardcore_collector_staged(self):
        with tempfile.TemporaryDirectory() as folder:
            path=Path(folder)/'characters.sqlite'
            db=W['open_db'](path)
            for source,cid in (('retail',997),('hardcore',996)):
                result=self.standard_result()
                result.update(source=source,name='Isolated',name_slug='isolated')
                result['profile'].update(id=cid,name='Isolated')
                W['save_response'](db,result)
            held=W['command_lock'](SimpleNamespace(mode='fetch',source='hardcore',db=path))
            real_run=runpy.run_path
            def load(p):
                return {'reconcile':lambda *a,**kw:{}} if Path(p).name.startswith('reconcile-') else real_run(p)
            try:
                with patch.object(runpy,'run_path',side_effect=load):
                    W['push'](SimpleNamespace(dsn=self.dsn,db=path),db)
                self.assertEqual(db.execute('SELECT source FROM outbox WHERE payload IS NOT NULL').fetchall(),[('hardcore',)])
            finally:
                held.close();db.close()

    def test_push_ack_after_concurrent_local_commit(self):
        with tempfile.TemporaryDirectory() as folder:
            path=Path(folder)/'characters.sqlite';db=W['open_db'](path)
            row=self.standard_result();row['profile']['id']=1005;row['name']=row['profile']['name']='Concurrent'
            W['save_response'](db,row)
            original=W['apply_response'];real_run=runpy.run_path
            def save(cur,result,run):
                value=original(cur,result,run)
                import sqlite3
                other=sqlite3.connect(path)
                with other:other.execute("INSERT OR REPLACE INTO checkpoints VALUES ('collector-write','true')")
                other.close()
                return value
            def load(p):
                return {'reconcile':lambda *a,**kw:{}} if Path(p).name.startswith('reconcile-') else real_run(p)
            with patch.dict(W['push'].__globals__,apply_response=save),patch.object(runpy,'run_path',side_effect=load):
                W['push'](SimpleNamespace(dsn=self.dsn),db)
            self.assertEqual(db.execute('SELECT count(*) FROM outbox WHERE payload IS NOT NULL').fetchone()[0],0)
            db.close()

    def test_server_bundle_replay(self):
        import gzip,hashlib,sys
        with tempfile.TemporaryDirectory() as folder:
            bundle=Path(folder)/'bundle.jsonl.gz';state=Path(folder)/'state.json'
            row=self.standard_result();row.update(source='hardcore',name='Bundled');row['profile'].update(id=1006,name='Bundled')
            raw=json.dumps(row);digest=hashlib.sha256(raw.encode()).hexdigest()
            with gzip.open(bundle,'wt',encoding='utf-8') as stream:stream.write(json.dumps({'sha256':digest,'payload':raw})+'\n')
            module=runpy.run_path(str(Path(__file__).with_name('import-character-bundle.py')))
            real_run=runpy.run_path
            def load(p):
                return {'reconcile':lambda *a,**kw:{}} if Path(p).name.startswith('reconcile-') else real_run(p)
            with patch.object(sys,'argv',['bundle',str(bundle),'--state',str(state),'--dsn',self.dsn]),patch.object(runpy,'run_path',side_effect=load):
                module['main']();module['main']()
            outcome=json.loads(state.read_text())
            self.assertEqual(outcome['phase'],'complete')
            self.assertEqual(outcome['results'],{'already_received':1})

    def test_push_acknowledges_both_editions_and_replays_without_duplicates(self):
        with tempfile.TemporaryDirectory() as folder:
            db = W['open_db'](Path(folder)/'characters.sqlite')
            standard = self.standard_result()
            forever = dict(source='forever',region='us',realm='',name='Local Hero',slug='local-hero',status=200,
                           fetched_at='2026-12-04T00:00:00+00:00',profile=dict(id=992,name='Local',surname='Hero',level=20),
                           endpoints={},endpoint_status={})
            for result in (standard,forever):
                W['save_response'](db,result)
            original = db.execute('SELECT sha256,payload FROM outbox').fetchall()
            real_run = runpy.run_path
            def load(path):
                return {'reconcile':lambda *a,**kw: {}} if Path(path).name.startswith('reconcile-') else real_run(path)
            with patch.object(runpy,'run_path',side_effect=load):
                W['push'](SimpleNamespace(dsn=self.dsn),db)
                self.assertEqual(db.execute('SELECT count(*) FROM outbox WHERE payload IS NOT NULL').fetchone()[0],0)
                # Simulate a crash after remote commit but before the local acknowledgement.
                with db:
                    db.executemany('UPDATE outbox SET payload=?,delivered_at=NULL WHERE sha256=?',[(raw,key) for key,raw in original])
                W['push'](SimpleNamespace(dsn=self.dsn),db)
            with psycopg2.connect(self.dsn) as conn,conn.cursor() as cur:
                cur.execute('SELECT count(*) FROM marketlens_import.character_pull_receipts WHERE character_id IN (990,992)')
                self.assertEqual(cur.fetchone()[0],2)
                cur.execute('SELECT count(*) FROM marketlens_import.forever_armory_snapshots WHERE character_id=992')
                self.assertEqual(cur.fetchone()[0],1)
            self.assertEqual(W['checkpoint'](db,'needs-reconcile'),[])
            db.close()


if __name__=='__main__':
    unittest.main()
