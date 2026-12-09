import json
from pathlib import Path
import runpy
import tempfile
from types import SimpleNamespace
import unittest
from unittest.mock import patch

B=runpy.run_path(str(Path(__file__).with_name('run-forever-character-burst.py')))


class ChainTests(unittest.TestCase):
    def test_all_bundle_job_names_fit_server_limit(self):
        import re
        push=runpy.run_path(str(Path(__file__).with_name('push-character-bundle.py')))
        for source in ('all','forever','hardcore','sod','classic','classic-progression','mop-classic','retail'):
            name=push['remote_bundle_name'](source)
            self.assertLessEqual(len(name),40,source)
            self.assertIsNotNone(re.fullmatch(r'[A-Za-z0-9._-]+',name))

    def test_status_replacement_retries_windows_reader_lock(self):
        with tempfile.TemporaryDirectory() as folder:
            path=Path(folder)/'state.json'
            original=Path.replace
            attempts=[]
            def replace(temporary, target):
                attempts.append(target)
                if len(attempts)<3:
                    raise PermissionError('Windows reader has the old state open')
                return original(temporary,target)
            with patch.object(Path,'replace',replace),patch('time.sleep'):
                B['write_state'](path,{'phase':'collecting'})
            self.assertEqual(len(attempts),3)
            self.assertEqual(json.loads(path.read_text()),{'phase':'collecting'})

    def test_waits_for_successful_push(self):
        with tempfile.TemporaryDirectory() as folder:
            base=Path(folder);previous=base/'previous';queued=base/'queued';previous.mkdir();queued.mkdir()
            path=previous/'state.json';path.write_text(json.dumps({'phase':'pushing'}))
            args=SimpleNamespace(after_run_dir=previous,run_dir=queued,source='forever',seconds=7200,all_keys=True)
            def finish(seconds):
                self.assertEqual(json.loads((queued/'state.json').read_text())['phase'],'waiting-for-predecessor')
                path.write_text(json.dumps({'phase':'complete','push_exit':0}))
            with patch('time.sleep',side_effect=finish) as sleep:
                self.assertTrue(B['wait_for_predecessor'](args))
                sleep.assert_called_once()

    def test_failed_predecessor_blocks_next_burst(self):
        with tempfile.TemporaryDirectory() as folder:
            base=Path(folder);previous=base/'previous';queued=base/'queued';previous.mkdir();queued.mkdir()
            (previous/'state.json').write_text(json.dumps({'phase':'needs-attention','push_exit':1}))
            args=SimpleNamespace(after_run_dir=previous,run_dir=queued,source='forever',seconds=7200,all_keys=True)
            self.assertFalse(B['wait_for_predecessor'](args))
            self.assertEqual(json.loads((queued/'state.json').read_text())['phase'],'blocked')


if __name__=='__main__':unittest.main()
