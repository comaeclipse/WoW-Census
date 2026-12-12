#!/usr/bin/env python3
"""Run one bounded recovery pass and sample actual cgroup/RSS high water."""
import json
from pathlib import Path
import subprocess
import time

group = Path('/sys/fs/cgroup/system.slice/wcspool-recovery.service')
start = time.monotonic()
proc = subprocess.Popen(['systemd-run', '--unit=wcspool-recovery', '--wait', '--pipe', '--collect',
                         '--property=User=postgres', '--property=EnvironmentFile=/srv/wcstaging/wcingest.env',
                         '--setenv=GOMEMLIMIT=128MiB', '--property=MemoryHigh=256M', '--property=MemoryMax=384M',
                         '--property=CPUQuota=35%', '--property=RuntimeMaxSec=10min',
                         '/srv/wcstaging/wcspool', '-production', '-spool', '/srv/wcstaging/spool', '-limit', '1000'])
peak_memory = peak_rss = read_bytes = write_bytes = cpu_usec = samples = 0
while proc.poll() is None:
    try:
        peak_memory = max(peak_memory, int((group / 'memory.current').read_text()), int((group / 'memory.peak').read_text()))
        cpu = dict(line.split() for line in (group / 'cpu.stat').read_text().splitlines())
        cpu_usec = max(cpu_usec, int(cpu['usage_usec']))
        samples += 1
        rss = reads = writes = 0
        for pid in (group / 'cgroup.procs').read_text().split():
            try:
                status = dict(line.split(':', 1) for line in Path('/proc', pid, 'status').read_text().splitlines() if ':' in line)
                rss += int(status.get('VmRSS', '0 kB').split()[0]) * 1024
                stats = dict(line.split(':', 1) for line in Path('/proc', pid, 'io').read_text().splitlines() if ':' in line)
                reads += int(stats.get('read_bytes', 0))
                writes += int(stats.get('write_bytes', 0))
            except (FileNotFoundError, ProcessLookupError):
                pass
        peak_rss = max(peak_rss, rss)
        read_bytes = max(read_bytes, reads)
        write_bytes = max(write_bytes, writes)
    except FileNotFoundError:
        pass
    time.sleep(.05)
result = {'exit_code': proc.returncode, 'wall_seconds': round(time.monotonic() - start, 3),
          'sampled_cgroup_peak_bytes': peak_memory, 'sampled_rss_peak_bytes': peak_rss,
          'sampled_physical_read_bytes': read_bytes, 'sampled_physical_write_bytes': write_bytes,
          'sampled_cpu_usec': cpu_usec, 'samples': samples, 'sample_interval_ms': 50}
Path('/var/lib/wowcensus-maintenance/architecture-recovery/spool-compression-metrics.json').write_text(json.dumps(result, indent=2) + '\n')
print(json.dumps(result))
raise SystemExit(proc.returncode)
