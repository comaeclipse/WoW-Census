#!/usr/bin/env python3
"""Read-only before/after window for the server-wide PostgreSQL budget (checklist 4).

Samples every 10 s for --duration seconds (60..3600): connections per role, lock
waiters (ingest waiters separately), live temp files, WAL, temp, CPU, memory,
feed lag, overdue ingest jobs, budget advisory locks held. In parallel an
isolated uncached origin (wcoriginprobe, one data connection, no warmers) on
127.0.0.1:18090 is crawled sequentially at <= 1 request/s for HTTP p95/p99.
Never resets statistics. Run as root on the Go server.

usage: measure-pg-budget.py --output DIR/name.jsonl --duration 1800 [--probe PATH]
"""
import argparse
import json
import math
import os
from pathlib import Path
import shlex
import subprocess
import threading
import time
import urllib.error
import urllib.request

PSQL = ['sudo', '-u', 'postgres', 'psql', '-XqAt', '-p', '5433', '-d', 'marketlens', '-v', 'ON_ERROR_STOP=1']
PROBE = '/var/lib/wowcensus-maintenance/architecture-recovery/production-integration/collection-release/wcoriginprobe'
ROUTES = ['/forever/item/13064', '/forever/item/270227', '/forever/item/24222',
          '/retail/item/215174', '/retail/item/194399', '/forever/', '/retail/',
          '/forever/gear', '/retail/gear', '/']
SQL = """SELECT json_build_object(
 'at', clock_timestamp(), 'wal', pg_wal_lsn_diff(pg_current_wal_lsn(),'0/0')::bigint,
 'temp_bytes', d.temp_bytes, 'temp_files', d.temp_files, 'blks_read', d.blks_read, 'deadlocks', d.deadlocks,
 'stats_reset', d.stats_reset, 'xact_commit', d.xact_commit,
 'conns', (SELECT json_object_agg(u, n) FROM (SELECT coalesce(usename,'(bg)') u, count(*) n FROM pg_stat_activity
            WHERE backend_type='client backend' GROUP BY 1) x),
 'client_backends', (SELECT count(*) FROM pg_stat_activity WHERE backend_type='client backend'),
 'lock_waiters', (SELECT count(*) FROM pg_stat_activity WHERE wait_event_type='Lock'),
 'ingest_lock_waiters', (SELECT count(*) FROM pg_stat_activity WHERE wait_event_type='Lock' AND usename='wc_ingest'),
 'live_temp', (SELECT coalesce(sum(f.size),0) FROM pg_tablespace t CROSS JOIN LATERAL pg_ls_tmpdir(t.oid) f WHERE t.spcname<>'pg_global'),
 'feed_pending', (SELECT count(*) FROM wc.feed_pending),
 'feed_lag', (SELECT coalesce(max(extract(epoch FROM now()-o.changed_at)),0) FROM wc.feed_consumer c
              CROSS JOIN LATERAL (SELECT changed_at FROM wc.feed_pending p WHERE p.consumer=c.name ORDER BY changed_at LIMIT 1) o
              WHERE c.enabled AND c.name<>'census_collections'),
 'ingest_overdue', (SELECT coalesce(extract(epoch FROM now()-min(next_run)),0) FROM wc.job WHERE enabled AND area='ingest'
              AND next_run<now() AND (lease_until IS NULL OR lease_until<now())),
 'budget_locks', (SELECT count(*) FROM pg_locks WHERE locktype='advisory' AND classid=30563 AND granted))
 FROM pg_stat_database d WHERE d.datname=current_database()"""


def sql(body):
    return json.loads(subprocess.check_output(PSQL + ['-c', body], text=True))


def unit(name):
    out = subprocess.check_output(['systemctl', 'show', name, '-p', 'MemoryCurrent', '-p', 'CPUUsageNSec'], text=True)
    return {k: int(v) if v.isdigit() else None for k, v in (x.split('=', 1) for x in out.splitlines() if '=' in x)}


def snapshot():
    value = sql(SQL)
    value['cpu'] = [int(x) for x in Path('/proc/stat').read_text().splitlines()[0].split()[1:]]
    mem = dict(l.split(':', 1) for l in Path('/proc/meminfo').read_text().splitlines())
    value['mem_available_kb'] = int(mem['MemAvailable'].split()[0])
    value['units'] = {u: unit(u) for u in ('postgresql@16-replica', 'wowcensus', 'wcingest', 'wcstaging-worker')}
    for path in ('/', '/mnt/pgdata'):
        st = os.statvfs(path)
        value['free_' + path] = st.f_bavail * st.f_frsize
    return value


def pct(values, q):
    return sorted(values)[max(0, math.ceil(len(values) * q) - 1)] if values else None


def start_probe(binary):
    env = os.environ.copy()
    for name in ('/etc/wowcensus/site.env', '/etc/wowcensus/secrets.env'):
        if Path(name).exists():
            for line in Path(name).read_text().splitlines():
                for entry in shlex.split(line, comments=True):
                    key, sep, val = entry.partition('=')
                    if sep:
                        env[key] = val
    env.update(WC_ADDR='127.0.0.1:18090', WC_METRICS_ADDR='127.0.0.1:18092', WC_REDIS_URL='',
               WC_CACHE_TTL='0s', WC_CACHE_STALE='0s', WC_DB_LOADS='1')
    log = open('/tmp/measure-pg-budget-probe.log', 'w')
    proc = subprocess.Popen([binary], cwd='/srv/wowcensus/current', env=env, stdout=log,
                            stderr=subprocess.STDOUT, user='wowcensus', group='wowcensus')
    for _ in range(80):
        try:
            urllib.request.urlopen('http://127.0.0.1:18090/', timeout=5).read(1)
            return proc
        except urllib.error.HTTPError:
            return proc
        except OSError:
            if proc.poll() is not None:
                raise RuntimeError('probe failed to start: /tmp/measure-pg-budget-probe.log')
            time.sleep(0.25)
    proc.terminate()
    raise RuntimeError('probe readiness timeout')


def main():
    ap = argparse.ArgumentParser()
    ap.add_argument('--output', required=True)
    ap.add_argument('--duration', type=int, default=1800)
    ap.add_argument('--probe', default=PROBE)
    args = ap.parse_args()
    if not 60 <= args.duration <= 3600:
        ap.error('duration 60..3600')
    out = Path(args.output)
    t0 = time.time()
    end = time.monotonic() + args.duration
    requests, samples = [], []
    stop = threading.Event()
    proc = start_probe(args.probe)

    def crawl():
        i = 0
        while not stop.is_set() and time.monotonic() < end:
            route = ROUTES[i % len(ROUTES)]
            i += 1
            began = time.monotonic()
            req = urllib.request.Request('http://127.0.0.1:18090' + route, headers={
                'Host': 'wowcensus.io', 'X-Forwarded-Proto': 'https', 'User-Agent': 'WoWCensus-budget-measure'})
            r = {'route': route}
            try:
                with urllib.request.urlopen(req, timeout=15) as resp:
                    resp.read(4 << 20)
                    r['status'] = resp.status
            except urllib.error.HTTPError as e:
                r['status'] = e.code
            except OSError as e:
                r['status'] = 0
                r['error'] = type(e).__name__
            r['ms'] = (time.monotonic() - began) * 1000
            requests.append(r)
            stop.wait(max(0, 1 - (time.monotonic() - began)))

    th = threading.Thread(target=crawl, daemon=True)
    th.start()
    try:
        with out.open('w') as f:
            while True:
                s = snapshot()
                samples.append(s)
                f.write(json.dumps(s) + '\n')
                f.flush()
                if time.monotonic() >= end:
                    break
                stop.wait(min(10, end - time.monotonic()))
    finally:
        stop.set()
        th.join(timeout=20)
        proc.terminate()
        proc.wait(timeout=10)
    a, b = samples[0], samples[-1]
    if a['stats_reset'] != b['stats_reset']:
        raise RuntimeError('statistics reset during the window')
    ticks = [y - x for x, y in zip(a['cpu'], b['cpu'])]
    total = sum(ticks)
    good = [r['ms'] for r in requests if r['status'] == 200]
    secs = time.time() - t0
    units = {}
    for u in a['units']:
        c0, c1 = a['units'][u].get('CPUUsageNSec'), b['units'][u].get('CPUUsageNSec')
        units[u] = {'cpu_percent_of_one_core': round(100 * (c1 - c0) / 1e9 / secs, 1) if c0 and c1 else None,
                    'mem_max_mb': max((s['units'][u].get('MemoryCurrent') or 0) for s in samples) >> 20}
    roles = sorted({k for s in samples for k in (s['conns'] or {})})
    summary = {
        'start': a['at'], 'end': b['at'], 'seconds': round(secs),
        'connections_max': max(s['client_backends'] for s in samples),
        'connections_by_role_max': {r: max((s['conns'] or {}).get(r, 0) for s in samples) for r in roles},
        'lock_waiters_max': max(s['lock_waiters'] for s in samples),
        'lock_waiter_samples': sum(1 for s in samples if s['lock_waiters']),
        'ingest_lock_waiter_samples': sum(1 for s in samples if s['ingest_lock_waiters']),
        'deadlocks': b['deadlocks'] - a['deadlocks'],
        'temp_bytes': b['temp_bytes'] - a['temp_bytes'], 'temp_files': b['temp_files'] - a['temp_files'],
        'live_temp_peak_bytes': max(s['live_temp'] for s in samples),
        'wal_bytes': b['wal'] - a['wal'],
        'commits': b['xact_commit'] - a['xact_commit'],
        'physical_read_bytes': (b['blks_read'] - a['blks_read']) * 8192,
        'cpu_busy_percent': round(100 * (total - ticks[3] - ticks[4]) / total, 1),
        'iowait_percent': round(100 * ticks[4] / total, 1),
        'mem_available_min_mb': min(s['mem_available_kb'] for s in samples) >> 10,
        'units': units,
        'feed_lag_max_s': max(s['feed_lag'] for s in samples),
        'feed_lag_p99_s': pct([s['feed_lag'] for s in samples], .99),
        'ingest_overdue_max_s': max(s['ingest_overdue'] for s in samples),
        'budget_locks_max': max(s['budget_locks'] for s in samples),
        'free_root_min_gb': round(min(s['free_/'] for s in samples) / 2**30, 2),
        'free_vol_min_gb': round(min(s['free_/mnt/pgdata'] for s in samples) / 2**30, 2),
        'http': {'requests': len(requests), 'ok': len(good), 'p50_ms': pct(good, .5),
                 'p95_ms': pct(good, .95), 'p99_ms': pct(good, .99)},
        'jobs': sql("""SELECT coalesce(json_agg(x ORDER BY x.job),'[]') FROM (SELECT job, count(*) runs,
            sum((NOT ok)::int) not_ok, sum((error LIKE 'deferred%%')::int) deferred, max(ms) max_ms,
            sum(rows_in) rows FROM wc.job_run WHERE started_at >= to_timestamp(%s) GROUP BY job) x""" % t0),
        'receipts': sql("""SELECT json_build_object('n',count(*),'rows',coalesce(sum(rows_changed),0))
            FROM marketlens_import.ingest_receipts WHERE imported_at >= to_timestamp(%s)""" % t0),
    }
    out.with_suffix('.summary.json').write_text(json.dumps(summary, indent=2))
    print(json.dumps(summary), flush=True)


if __name__ == '__main__':
    main()
