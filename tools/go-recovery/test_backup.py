"""Synthetic PC retention tests. Never point at a real backup."""
import tempfile
import unittest
from pathlib import Path
from unittest.mock import patch

import backup

class Rotation(unittest.TestCase):
    def setUp(self):
        temp=tempfile.TemporaryDirectory()
        self.addCleanup(temp.cleanup)
        self.root=Path(temp.name).resolve()
        mock=patch.object(backup,'ROOT',self.root)
        mock.start()
        self.addCleanup(mock.stop)

    def generation(self,day):
        d=self.root/f'202612{day:02}T020000Z'
        (d/'pg').mkdir(parents=True)
        for f in backup.FILES:
            (d/f).write_text('fixture')
        (d/'source.txt').write_text(backup.SYSTEM+'|16|f|'+backup.OID+'|test')
        (d/'managed').write_text(backup.SYSTEM+' '+d.name)
        (d/'check.log').write_text('fixture')
        (d/'VERIFIED').write_text('fixture')
        (d/'SHA256SUMS').write_text(''.join('a'*64+'  '+n+'\n' for n in backup.FILES))
        return d

    def test_must_restore_first(self):
        old,new=self.generation(1),self.generation(2)
        (new/'VERIFIED').unlink()
        with self.assertRaises(RuntimeError):
            backup.rotate(new)
        self.assertTrue(backup.checked_generation(old))

    def test_corrupt_wal_fails(self):
        import hashlib
        d=self.generation(1)
        sums=''.join(hashlib.sha256((d/n).read_bytes()).hexdigest()+'  '+n+'\n'
                     for n in sorted(backup.FILES))
        (d/'SHA256SUMS').write_text(sums)
        self.assertEqual(backup.verify_files(d),
                         hashlib.sha256((d/'SHA256SUMS').read_bytes()).hexdigest())
        (d/'pg/pg_wal.tar').write_bytes(b'corrupt')
        with self.assertRaisesRegex(RuntimeError,'checksum mismatch'):
            backup.verify_files(d)

    def test_overlay_reserve(self):
        d=self.generation(1)
        with patch.object(backup,'capture',return_value=d.name), \
             patch.object(backup.sys,'argv',['backup.py']), \
             patch.object(backup,'verify_files'),patch.object(backup,'wsl') as wsl, \
             patch.object(backup.shutil,'disk_usage') as disk:
            disk.return_value.free=6*backup.GIB
            with self.assertRaisesRegex(RuntimeError,'WAL overlay'):
                backup.run()
            wsl.assert_not_called()
            self.assertTrue((d/'pg/pg_wal.tar').exists())

    def test_incomplete_tablespace(self):
        old,new=self.generation(1),self.generation(2)
        (new/'pg'/(backup.OID+'.tar.zst')).unlink()
        with self.assertRaises(RuntimeError):
            backup.rotate(new)
        self.assertTrue(backup.checked_generation(old))

    def test_managed_only(self):
        first,second,third,last=[self.generation(i) for i in range(1,5)]
        (first/'managed').unlink()
        with patch.object(backup.shutil,'disk_usage') as disk:
            disk.return_value.free=64*backup.GIB
            backup.rotate(last)
            self.assertTrue((second/'rotated').exists())
            self.assertTrue(backup.checked_generation(third))
            disk.return_value.free=15*backup.GIB
            backup.rotate(last)
        self.assertTrue((third/'rotated').exists())
        self.assertTrue(backup.checked_generation(first))
        self.assertTrue(backup.checked_generation(last))

if __name__=='__main__':
    unittest.main()
