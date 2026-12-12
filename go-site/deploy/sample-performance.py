#!/usr/bin/env python3
"""Read-only host, PostgreSQL, queue and Go snapshots. Never reset statistics."""
import argparse
from datetime import datetime, timezone
import json
from pathlib import Path
import subprocess
import time
import urllib.request

SQL = """SELECT json_build_object(
 'at',clock_timestamp(),'wal_bytes',pg_wal_lsn_diff(pg_current_wal_lsn(),'0/0'),
 'temp_bytes',d.temp_bytes,'blocks_read',d.blks_read,'blocks_hit',d.blks_hit,
 'read_ms',d.blk_read_time,'write_ms',d.blk_write_time,'deadlocks',d.deadlocks,
 'stats_reset',d.stats_reset,
 'lock_waiters',(SELECT count(*) FROM pg_locks WHERE NOT granted),
 'pending',(SELECT count(*) FROM wc.feed_pending),
 'lag_seconds',(SELECT coalesce(extract(epoch FROM now()-min(changed_at)),0) FROM wc.feed_pending))
 FROM pg_stat_database d WHERE datname=current_database()"""


def snapshot():
    output = subprocess.check_output(["sudo", "-u", "postgres", "psql", "-XAt", "-p", "5433", "-d", "marketlens", "-c", SQL], text=True)
    cpu = [int(x) for x in Path("/proc/stat").read_text().splitlines()[0].split()[1:]]
    disk = next(line.split() for line in Path("/proc/diskstats").read_text().splitlines() if line.split()[2] == "vda")
    services = {}
    for unit, port in (("wowcensus", 8092), ("wcingest", 8093), ("wcstaging-worker", 8094)):
        props = subprocess.check_output(["systemctl", "show", unit, "-p", "MainPID", "-p", "MemoryCurrent", "-p", "MemoryPeak", "-p", "CPUUsageNSec", "-p", "NRestarts"], text=True)
        status = dict(line.split("=", 1) for line in props.splitlines() if "=" in line)
        try:
            with urllib.request.urlopen(f"http://127.0.0.1:{port}/metrics", timeout=2) as response:
                status["runtime"] = json.load(response)
        except OSError as error:
            status["runtime_error"] = type(error).__name__
        services[unit] = status
    space = __import__("os").statvfs("/")
    return {"at": datetime.now(timezone.utc).isoformat(), "pg": json.loads(output), "cpu_ticks": cpu,
            "disk_sectors_read": int(disk[5]), "disk_sectors_written": int(disk[9]),
            "disk_free_bytes": space.f_bavail * space.f_frsize, "services": services}


if __name__ == "__main__":
    parser = argparse.ArgumentParser()
    parser.add_argument("--duration", type=int, default=300)
    args = parser.parse_args()
    end = time.monotonic() + args.duration
    while True:
        print(json.dumps(snapshot()), flush=True)
        if time.monotonic() >= end:
            break
        time.sleep(min(30, max(0, end-time.monotonic())))
