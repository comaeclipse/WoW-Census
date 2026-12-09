import json
from pathlib import Path
import runpy
import sqlite3
import tempfile
import unittest
from types import SimpleNamespace
from unittest.mock import patch

C=runpy.run_path(str(Path(__file__).with_name('character-cleanup.py')))
W=runpy.run_path(str(Path(__file__).with_name('character-workspace.py')))
T=C['epoch']('2026-12-05T12:00:00+00:00');D=86400


class CleanupTests(unittest.TestCase):
    def seed(self,**extra):
        return C['merge'](dict(identity_verified=True,api_verified=True,character_ids=[1],last_success=T-60*D,max_level=20),extra)

    def test_three_misses_need_thirty_days_and_verified_identity(self):
        evidence=self.seed(failures=[T-40*D,T-8*D,T])
        self.assertEqual(C['evaluate'](evidence,T)['reasons'],['repeated_404'])
        for failures in ([T-40*D,T],[T-20*D,T-8*D,T],[T,T,T]):
            self.assertEqual(C['evaluate'](self.seed(failures=failures),T)['state'],'watch')
        evidence['identity_verified']=False
        self.assertEqual(C['evaluate'](evidence,T)['holds'],['identity_unverified'])

    def test_success_and_new_sighting_clear_miss_evidence(self):
        evidence=self.seed(failures=[T-40*D,T-8*D,T-1])
        self.assertEqual(C['evaluate'](C['merge'](evidence,{'last_success':T}),T)['state'],'clear')
        self.assertEqual(C['evaluate'](C['merge'](evidence,{'last_activity':T}),T)['state'],'clear')

    def test_level_one_requires_real_spaced_observations_and_old_activity(self):
        evidence=dict(identity_verified=True,character_ids=[1],max_level=1,
                      level1_first=T-40*D,level1_last=T,last_activity=T-120*D)
        self.assertEqual(C['evaluate'](evidence,T)['reasons'],['level_1'])
        for change in ({'max_level':2},{'last_activity':T},{'last_activity':0},{'level1_first':T}):
            self.assertEqual(C['evaluate']({**evidence,**change},T)['reasons'],[])

    def test_replay_and_reverse_order_cannot_inflate_evidence(self):
        a=self.seed(failures=[T-40*D,T-10*D]);b={'failures':[T,T-10*D,T-10*D+1]}
        self.assertEqual(C['merge'](a,b),C['merge'](b,a))
        merged=C['merge'](a,b)
        self.assertEqual(C['merge'](merged,b),merged)
        self.assertEqual(len(merged['failures']),3)

    def test_identity_reuse_holds_candidate(self):
        evidence=C['merge'](self.seed(failures=[T-40*D,T-10*D,T]),{'character_ids':[2]})
        self.assertEqual(C['evaluate'](evidence,T)['holds'],['identity_changed'])
        self.assertEqual(C['evaluate'](evidence,T)['state'],'watch')

    def test_low_level_api_visibility_is_not_proof_of_a_missing_character(self):
        evidence=self.seed(failures=[T-40*D,T-10*D,T])
        evidence['api_verified']=False
        self.assertEqual(C['evaluate'](evidence,T)['reasons'],[])

    def test_non_404_errors_do_not_confirm_deletion(self):
        for status in (403,409,429,500,502,599):
            evidence=C['response'](dict(status=status,fetched_at='2026-12-05T12:00:00+00:00'))
            self.assertEqual(evidence['failures'],[])

    def test_seeding_is_not_an_extra_observation_and_staging_is_replay_safe(self):
        with tempfile.TemporaryDirectory() as folder:
            db=W['open_db'](Path(folder)/'characters.sqlite')
            W['put'](db,'forever','us','','One Hero',level=1,census=T-120*D)
            db.commit();C['seed_inventory'](db);C['seed_inventory'](db)
            data=json.loads(db.execute('SELECT data FROM cleanup_evidence').fetchone()[0])
            self.assertEqual(data['level1_first'],data['level1_last'])
            report=Path(folder)/'review.jsonl'
            self.assertEqual(C['review'](db,report,True)['staged'],1)
            self.assertEqual(C['review'](db,report,True)['staged'],0)
            self.assertEqual(db.execute('SELECT count(*) FROM characters').fetchone()[0],1)
            self.assertEqual(db.execute('SELECT count(*) FROM outbox').fetchone()[0],1)
            db.close()

    def test_verification_lane_includes_level_one_and_honors_retry_delay(self):
        with tempfile.TemporaryDirectory() as folder:
            db=W['open_db'](Path(folder)/'characters.sqlite')
            W['put'](db,'forever','us','','One Hero',level=1,census=T-120*D)
            W['put'](db,'forever','us','','Wait Hero',level=1,census=T-120*D)
            db.execute("UPDATE characters SET next_attempt='2099-01-01T00:00:00+00:00' WHERE name='Wait Hero'")
            db.commit()
            class API:
                def __init__(self,*a):pass
                def get(self,url):return 404,None
            args=SimpleNamespace(source='forever',rate=1,max_age=24,url=None,limit=10,full=False,
                                 workers=1,min_level=10,cleanup_verification=True)
            with patch.dict(W['collect'].__globals__,credentials=lambda source:API):W['collect'](args,db)
            self.assertEqual([json.loads(r[0])['name'] for r in db.execute('SELECT payload FROM outbox')],['One Hero'])
            db.close()


if __name__=='__main__':unittest.main()
