import os
from pathlib import Path
import runpy
import unittest
from unittest.mock import patch

B=runpy.run_path(str(Path(__file__).with_name('run-all-character-burst.py')))


class SharedClientsTests(unittest.TestCase):
    def test_one_explicit_pool_without_inherited_extra_clients(self):
        env={'BLIZZARD_CLIENT_ID_EU':'inherited-client','BLIZZARD_CLIENT_SECRET_EU':'inherited-secret'}
        for index,prefix in enumerate(B['PREFIXES']):
            env[prefix+'_CLIENT_ID']='client-'+str(index)
            env[prefix+'_CLIENT_SECRET']='secret-'+str(index)
        class API:
            def __init__(self,rate):
                self.rate=rate
                self.ids={v for k,v in os.environ.items() if k.startswith('BLIZZARD_CLIENT_ID')}
        w={'G':{'load_dotenv':lambda path:None,'KeepAliveBlizzard':API}}
        with patch.dict(os.environ,env,clear=True):
            api=B['shared_api'](w,8)
            self.assertEqual(api.ids,{'client-0','client-1','client-2','client-3'})
            self.assertEqual(api.rate,8)
            self.assertNotIn('BLIZZARD_CLIENT_ID_EU',os.environ)

    def test_proportional_limits_scale_by_backlog(self):
        due={'retail':(1350000,7000),'forever':(650000,4500000),'mop-classic':(240000,12000),
             'classic-progression':(86000,11500),'classic':(46000,12000),'hardcore':(200,4000),'sod':(0,1000)}
        limits=B['compute_proportional_limits'](due,100000,min_share=150,never_weight=0.05)
        self.assertGreater(limits['retail'],limits['forever'])
        self.assertGreater(limits['forever'],limits['mop-classic'])
        self.assertGreater(limits['mop-classic'],limits['classic-progression'])
        self.assertGreater(limits['classic-progression'],limits['classic'])
        self.assertGreaterEqual(limits['hardcore'],150)
        self.assertGreaterEqual(limits['sod'],150)

    def test_all_keys_loads_eight_clients(self):
        env={'BLIZZARD_CLIENT_ID':'g1','BLIZZARD_CLIENT_SECRET':'s1',
             'BLIZZARD_CLIENT_ID_2':'g2','BLIZZARD_CLIENT_SECRET_2':'s2',
             'BLIZZARD_CLIENT_ID_EU':'eu','BLIZZARD_CLIENT_SECRET_EU':'seu',
             'WOWCENSUS_TBC_CLIENT_ID':'tbc','WOWCENSUS_TBC_CLIENT_SECRET':'stbc'}
        for index,prefix in enumerate(B['PREFIXES']):
            env[prefix+'_CLIENT_ID']='c'+str(index)
            env[prefix+'_CLIENT_SECRET']='sc'+str(index)
        class API:
            def __init__(self,rate):
                self.ids={v for k,v in os.environ.items() if k.startswith('BLIZZARD_CLIENT_ID')}
        w={'G':{'load_dotenv':lambda path:None,'KeepAliveBlizzard':API}}
        with patch.dict(os.environ,env,clear=True):
            api=B['shared_api'](w,8,all_keys=True)
            self.assertEqual(len(api.ids),8)

    def test_proportional_limits_scale_by_database_size(self):
        due={s:(200000,0) for s in ('retail','forever','mop-classic','classic-progression','classic','hardcore','sod')}
        sizes={'retail':2173000,'forever':1120000,'mop-classic':304000,'classic-progression':145000,'classic':105000,'hardcore':31500,'sod':14300}
        limits=B['compute_proportional_limits'](due,100000,min_share=150,weights_by_source=sizes)
        self.assertGreater(limits['retail'],limits['forever'])
        self.assertGreater(limits['forever'],limits['mop-classic'])
        self.assertGreater(limits['mop-classic'],limits['classic-progression'])
        self.assertGreater(limits['classic-progression'],limits['classic'])
        self.assertGreater(limits['classic'],limits['hardcore'])
        self.assertGreater(limits['hardcore'],limits['sod'])


if __name__=='__main__':unittest.main()
