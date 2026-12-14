"""Find the final committed transaction in the verified PG16 backup WAL."""
import datetime
import json
import os
from pathlib import Path
import re
import subprocess
import sys
import tarfile
import tempfile


def snapshot(pg):
    span, = json.loads((pg/'backup_manifest').read_bytes())['WAL-Ranges']
    end = span['End-LSN']
    hi, lo = (int(x, 16) for x in end.split('/'))
    last = ((hi << 32) + lo - 1) >> 24  # 16 MiB segments on this cluster
    def name(n):
        return f"{span['Timeline']:08X}{n >> 8:08X}{n & 255:08X}"

    with tarfile.open(pg/'pg_wal.tar', 'r:') as wal, tempfile.TemporaryDirectory(dir='/dev/shm') as tmp:
        names = []
        for n in range(max(0, last-2), last+1):
            segment = name(n)
            if segment not in wal.getnames():
                continue
            entry = wal.getmember(segment)
            if not entry.isreg() or entry.size != 16*1024**2:
                raise ValueError('unexpected WAL segment')
            with open(Path(tmp)/segment, 'xb') as out:
                out.write(wal.extractfile(entry).read())
            names.append(segment)
        if not names or names[-1] != name(last):
            raise ValueError('no ending segment')
        cmd = ['/usr/lib/postgresql/16/bin/pg_waldump', '-p', tmp, '-r', 'Transaction',
               '-e', end, names[0], names[-1]]
        stamp = None
        with subprocess.Popen(cmd, env=dict(os.environ, TZ='UTC', LC_ALL='C'),
                              stdout=subprocess.PIPE) as proc:
            for line in proc.stdout:
                match = re.search(rb'desc: COMMIT(?:_PREPARED)? (\d{4}-\d\d-\d\d \d\d:\d\d:\d\d(?:\.\d+)?) UTC', line)
                if match:
                    stamp = match[1].decode('ascii')
            if proc.wait() or stamp is None:
                raise ValueError('no reliable commit timestamp near backup end')
        return int(datetime.datetime.fromisoformat(stamp).replace(tzinfo=datetime.timezone.utc).timestamp())


if __name__ == '__main__':
    print(snapshot(Path(sys.argv[1])))
