"""Integration checks in a disposable local PostgreSQL database; never uses production."""
import json
from pathlib import Path
from datetime import timezone
import runpy
import tempfile
from types import SimpleNamespace
import unittest
from unittest.mock import patch
import uuid

import psycopg2
from psycopg2 import sql

B = runpy.run_path(str(Path(__file__).with_name('forever-armory-batch.py')))
A = B['A']


class BatchTests(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        cls.name = 'test_forever_' + uuid.uuid4().hex
        cls.admin = psycopg2.connect('host=127.0.0.1 port=5433 dbname=marketlens_local user=skarz')
        cls.admin.autocommit = True
        with cls.admin.cursor() as cur:
            cur.execute(sql.SQL('CREATE DATABASE {}').format(sql.Identifier(cls.name)))
        cls.dsn = f'host=127.0.0.1 port=5433 dbname={cls.name} user=skarz'
        with psycopg2.connect(cls.dsn) as conn,conn.cursor() as cur:
            cur.execute('CREATE SCHEMA marketlens_import')
            cur.execute('CREATE TABLE marketlens_import.characters(source_game text,last_seen timestamptz,realm text,name text,level int)')
            A['schema'](cur)
            cur.execute('CREATE TABLE marketlens_import.external_verified_characters(region text,name text,level int)')

    @classmethod
    def tearDownClass(cls):
        with cls.admin.cursor() as cur:
            cur.execute(sql.SQL('DROP DATABASE {} WITH (FORCE)').format(sql.Identifier(cls.name)))
        cls.admin.close()

    def result(self, stamp='2026-12-04T01:00:00+00:00', level=20):
        return dict(region='us',name='Test Hero',slug='test-hero',status=200,error=None,
                    fetched_at=stamp,profile=dict(id=123,name='Test',surname='Hero',level=level),
                    endpoints={'equipment':{'equipped_items':[{'item':{'id':9}},{'item':{'id':2}}]}},
                    endpoint_status={'equipment':{'status':200,'error':None}})

    def test_resume_replay_and_older_profile(self):
        with tempfile.TemporaryDirectory() as folder:
            path = str(Path(folder)/'batch.sqlite')
            db = B['archive'](path)
            with db:
                db.execute('INSERT INTO targets VALUES (?,?,?,?)',('us','Test Hero','test-hero',json.dumps(self.result())))
            db.close()
            args = SimpleNamespace(file=path,dsn=self.dsn,no_reconcile=True)
            B['import_archive'](args)
            B['import_archive'](args)
            conn = psycopg2.connect(self.dsn)
            with conn,conn.cursor() as cur:
                cur.execute('SELECT count(*) FROM marketlens_import.forever_armory_snapshots WHERE character_id=123')
                self.assertEqual(cur.fetchone()[0],1)
                cur.execute('SELECT attempts FROM marketlens_import.forever_armory_candidates')
                self.assertEqual(cur.fetchone()[0],1)
                newer = self.result('2026-12-04T03:00:00+00:00',40)
                A['store_result'](cur,1,newer,7)
                A['store_result'](cur,1,self.result('2026-12-04T02:00:00+00:00',30),7)
                cur.execute('SELECT level FROM marketlens_import.forever_armory_profiles WHERE character_id=123')
                self.assertEqual(cur.fetchone()[0],40)
                cur.execute('SELECT last_attempt_at FROM marketlens_import.forever_armory_candidates')
                self.assertEqual(cur.fetchone()[0].astimezone(timezone.utc).hour,3)
            conn.close()

    def test_reassigned_name_keeps_history_and_rejects_stale_identity(self):
        conn = psycopg2.connect(self.dsn)
        with conn,conn.cursor() as cur:
            first = self.result('2026-12-04T01:00:00+00:00')
            first['name'] = 'Reassigned Hero'
            first['profile'].update(id=998,name='Reassigned')
            A['store_result'](cur,1,first,7)
            newer = self.result('2026-12-04T03:00:00+00:00')
            newer['name'] = 'Reassigned Hero'
            newer['profile'].update(id=999,name='Reassigned')
            A['store_result'](cur,1,newer,7)
            self.assertEqual(A['store_result'](cur,1,first,7),('superseded',0))
            cur.execute("SELECT character_id FROM marketlens_import.forever_armory_profiles WHERE full_name='Reassigned Hero'")
            self.assertEqual(cur.fetchone()[0],999)
            cur.execute('SELECT count(*) FROM marketlens_import.forever_armory_snapshots WHERE character_id IN (998,999)')
            self.assertEqual(cur.fetchone()[0],2)
        conn.close()

    def test_deadlock_retries_transaction(self):
        conn = psycopg2.connect(self.dsn)
        calls = []
        def save(cur):
            calls.append(1)
            if len(calls)==1:
                cur.execute("DO $$ BEGIN RAISE EXCEPTION 'test deadlock' USING ERRCODE='40P01'; END $$")
            return 42
        with patch('time.sleep'):
            conn,value = A['transaction_retry'](conn,self.dsn,save)
        self.assertEqual(value,42)
        self.assertEqual(len(calls),2)
        conn.close()

    def test_export_balances_regions_and_is_readonly(self):
        with psycopg2.connect(self.dsn) as conn,conn.cursor() as cur:
            for region in ('us','eu','kr','tw'):
                cur.execute("INSERT INTO marketlens_import.external_verified_characters VALUES (%s,'Export Hero',20)",(region,))
        with tempfile.TemporaryDirectory() as folder:
            path = str(Path(folder)/'export.sqlite')
            B['export_targets'](SimpleNamespace(file=path,dsn=self.dsn,max_age=24,limit=4))
            db = B['archive'](path)
            self.assertEqual({r[0] for r in db.execute('SELECT region FROM targets')},{'us','eu','kr','tw'})
            db.close()
        with psycopg2.connect(self.dsn) as conn,conn.cursor() as cur:
            cur.execute('SELECT count(*) FROM marketlens_import.forever_armory_candidates')
            self.assertEqual(cur.fetchone()[0],0)

    def test_closed_connection_reconnects(self):
        conn = psycopg2.connect(self.dsn)
        conn.close()
        restored = []
        new_conn,value = A['transaction_retry'](conn,self.dsn,lambda cur: 7,
                                                on_reconnect=lambda c: restored.append(True))
        self.assertEqual(value,7)
        self.assertEqual(restored,[True])
        new_conn.close()

    def test_fetch_resumes_without_refetch(self):
        with tempfile.TemporaryDirectory() as folder:
            path = str(Path(folder)/'batch.sqlite')
            db = B['archive'](path)
            with db:
                db.execute('INSERT INTO targets VALUES (?,?,?,NULL)',('us','Test Hero','test-hero'))
            db.close()
            api = unittest.mock.Mock()
            api.get.return_value = (404,None,None)
            args = SimpleNamespace(file=path,rate=5,hours=1,workers=2)
            with patch.dict(A,Blizzard=lambda rate: api):
                B['fetch'](args)
                B['fetch'](args)
            self.assertEqual(api.get.call_count,1)


if __name__ == '__main__':
    unittest.main()
