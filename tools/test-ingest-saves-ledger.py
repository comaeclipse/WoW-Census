import importlib.util
from pathlib import Path
from types import SimpleNamespace
import unittest
from unittest.mock import patch

spec = importlib.util.spec_from_file_location('ingest',Path(__file__).with_name('ingest-saves.py'))
ingest = importlib.util.module_from_spec(spec)
spec.loader.exec_module(ingest)


class TargetLedgerTests(unittest.TestCase):
    def test_live_target_checks_only_production(self):
        remote = SimpleNamespace(port=47616,password='test-password')
        with patch.object(ingest.runpy,'run_path',return_value={'DaemonLive':lambda:remote}), \
             patch.object(ingest.psycopg2,'connect') as connect, \
             patch.object(ingest,'read_ledger',return_value={'remote':'retained'}) as read:
            self.assertEqual(ingest.known_sources('live','unused-local-dsn',['remote']),{'remote':'retained'})
            self.assertEqual(connect.call_count,1)
            self.assertIn('port=47616',connect.call_args.args[0])
            read.assert_called_once()

    def test_both_requires_presence_in_both_ledgers_to_skip(self):
        remote = SimpleNamespace(port=47616,password='test-password')
        with patch.object(ingest.runpy,'run_path',return_value={'DaemonLive':lambda:remote}), \
             patch.object(ingest.psycopg2,'connect'), \
             patch.object(ingest,'read_ledger',side_effect=[{'local':'a','shared':'b'},{'remote':'c','shared':'b'}]):
            self.assertEqual(ingest.known_sources('both','local-dsn',['local','shared','remote']),{'shared':'b'})

    def test_local_target_does_not_contact_production(self):
        with patch.object(ingest.runpy,'run_path') as live, \
             patch.object(ingest.psycopg2,'connect'), \
             patch.object(ingest,'read_ledger',return_value={'local':'a'}):
            self.assertEqual(ingest.known_sources('local','local-dsn',['local']),{'local':'a'})
            live.assert_not_called()


if __name__=='__main__':
    unittest.main()
