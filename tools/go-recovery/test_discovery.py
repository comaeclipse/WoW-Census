import unittest
from unittest.mock import patch
import discovery as d


class Daily(unittest.TestCase):
    def setUp(self):
        self.rows=[f'reference|{k}|{v}|{d.BASELINE}' for k,v in d.REFERENCE.items()]
        self.rows.extend(f'discovered|{k}|{v}|1797177082' for k,v in d.REFERENCE.items())

    def read(self, rows):
        return d.parse(rows,1797173837,1797179121)

    def test_reference_and_order(self):
        epoch, result=self.read(reversed(self.rows))
        self.assertEqual(epoch,1797177082)
        self.assertEqual(sum(result.values()),25245935)

    def test_fail_closed(self):
        for text in ['discovered|sod|0|1797177082','discovered|sod|16974|1797177083',
                     'discovered|retail|16974|1797177082','discovered|other|1|1797177082',
                     'discovered|sod|1);--|1797177082']:
            with self.assertRaises(ValueError):
                self.read(self.rows[:-1]+[text])
        with self.assertRaises(ValueError):
            self.read(self.rows[1:])
        with self.assertRaises(ValueError):
            self.read(self.rows[:-1])
        with self.assertRaises(ValueError):
            d.parse(self.rows,1797177083,1797179121)

    def test_bad_receipt(self):
        with patch.object(d,'sql',return_value=d.SYSTEM+'|wrong|100|110'):
            with self.assertRaises(RuntimeError):
                d.receipt('20261213T145717Z','expected')

    def test_restore_failure_cannot_publish(self):
        from pathlib import Path
        import tempfile
        with tempfile.TemporaryDirectory() as temp, patch.object(d,'ROOT',Path(temp)), \
             patch.object(d,'checked_generation',return_value=True),patch.object(d,'receipt'), \
             patch.object(d,'verify_files'),patch.object(d,'publish') as publish, \
             patch.object(d.shutil,'disk_usage') as disk,patch.object(d,'wsl',side_effect=[RuntimeError(),None]):
            disk.return_value.free=30*d.GIB
            stamp='20261213T145717Z'
            (d.ROOT/stamp/'pg').mkdir(parents=True)
            (d.ROOT/stamp/'VERIFIED').write_text('test')
            (d.ROOT/stamp/'pg'/'pg_wal.tar').write_text('test')
            with self.assertRaises(RuntimeError):
                d.calculate(stamp)
            publish.assert_not_called()


if __name__=='__main__':
    unittest.main()
