"""Finite standard-edition rollout. Run once as postgres under the existing
maintenance job runner. No daemon or daily recertification script. A failed
comparison leaves that edition private and never restarts a completed walk.
"""
import contextlib
import fcntl
import os
import pathlib
import runpy
import subprocess
import sys
import time

import psycopg2

HERE = pathlib.Path(__file__).resolve().parent
verify = runpy.run_path(str(HERE / 'rolling-seen-reference.py'))['verify']
ORDER = ('classic-progression', 'classic-beta', 'mop-classic', 'retail')
LOCK = '/run/wowcensus-data-refresh.lock'


class Busy(Exception):
    pass


def query(cur, sql, args=()):
    cur.execute(sql, args)
    return cur.fetchone()[0]


@contextlib.contextmanager
def maintenance(cur):
    with open(LOCK, 'r') as handle:
        try:
            fcntl.flock(handle, fcntl.LOCK_EX | fcntl.LOCK_NB)
        except BlockingIOError as e:
            raise Busy('maintenance in progress') from e
        for path, gib in [('/', 12), ('/mnt/pgdata', 5)]:
            fs = os.statvfs(path)
            if fs.f_bavail * fs.f_frsize <= gib * 1024**3:
                raise Busy('disk guard')
        mem = pathlib.Path('/proc/meminfo').read_text().split('MemAvailable:')[1]
        if int(mem.split()[0]) <= 1100000:
            raise Busy('memory guard')
        for unit in ['wowcensus','wcstaging-worker','wcingest']:
            if subprocess.run(['systemctl','is-active','--quiet',unit]).returncode:
                raise Busy('service unavailable')
        if not query(cur, """SELECT
           (SELECT count(*) FROM wc.schema_migrations WHERE version BETWEEN 2059 AND 2067)=9
           AND NOT EXISTS(SELECT FROM wc.feed_pending OFFSET 511)
           AND NOT EXISTS(SELECT FROM wc.feed_pending WHERE changed_at<now()-interval '120s')
           AND NOT EXISTS(SELECT FROM pg_stat_activity WHERE cardinality(pg_blocking_pids(pid))>0)
           AND NOT EXISTS(SELECT FROM pg_locks WHERE classid=30563 AND objid=1000)
           AND NOT EXISTS(SELECT FROM wc.census_collection_cursor)
           AND EXISTS(SELECT FROM wc.job WHERE name='rolling_expire' AND enabled
             AND consecutive_failures=0 AND last_ok>now()-interval '90s')
           AND EXISTS(SELECT FROM wc.job WHERE name='companion_pull' AND enabled
             AND consecutive_failures=0 AND last_ok>now()-interval '2 minutes')
           AND (SELECT coalesce(sum(size),0) FROM pg_tablespace t CROSS JOIN LATERAL
             pg_ls_tmpdir(t.oid) WHERE t.spcname<>'pg_global')<4294967296
           AND (SELECT count(*) FROM pg_trigger WHERE tgfoid='wc.rolling_capture()'::regprocedure AND tgenabled IN ('O','A'))=57
           AND (SELECT count(*) FROM pg_trigger WHERE tgfoid='wc.rolling_indirect()'::regprocedure AND tgenabled IN ('O','A'))=39
           AND (SELECT count(*) FROM pg_trigger WHERE tgfoid='wc.facet_capture()'::regprocedure AND tgenabled IN ('O','A'))=8"""):
            raise Busy('ingest, capture or resource gate')
        yield


def script(file, ed, publish=False):
    return subprocess.run(['psql','-XAt','-p','5433','marketlens','-v','ON_ERROR_STOP=1',
        '-v','edition='+ed,'-v','publish='+str(publish).lower(),'-f',str(HERE/file)],
        timeout=12,check=True)


def wait_for(fn, seconds):
    end = time.monotonic() + seconds
    last = None
    while time.monotonic() < end:
        try:
            return fn()
        except Busy as exc:
            if str(exc)!=last:
                print('yield',exc,flush=True)
                last=str(exc)
            time.sleep(15)
    raise TimeoutError(last)


def admit(cur, ed):
    if query(cur, 'SELECT EXISTS(SELECT FROM wc.rolling_edition_bootstrap WHERE edition=%s)',(ed,)):
        return
    with maintenance(cur):
        if query(cur,"""SELECT EXISTS(SELECT FROM wc.rolling_edition_bootstrap WHERE NOT done)
             OR EXISTS(SELECT FROM wc.job WHERE name='rolling_bootstrap' AND enabled)
             OR EXISTS(SELECT FROM wc.feed_pending)
             OR EXISTS(SELECT FROM wc.binding_review WHERE edition=%s AND reason='pending')""",(ed,)):
            raise Busy('waiting for admission')
        if not query(cur,'SELECT wc.rolling_accepts(%s)',(ed,)):
            cur.execute("""UPDATE wc.rolling_bootstrap SET capture_editions=array_append(capture_editions,%s)
               WHERE id AND after_identity=0 AND NOT done AND through_identity IS NOT NULL""",(ed,))
            if cur.rowcount!=1:
                raise RuntimeError('frozen range missing')
            raise Busy('capture committed, waiting for older snapshots')
        script('rolling-admit-edition.sql',ed)


def settled(cur, ed):
    if not query(cur,"""SELECT EXISTS(SELECT FROM wc.rolling_edition_bootstrap WHERE edition=%s AND done)
        AND NOT EXISTS(SELECT FROM wc.binding_review WHERE edition=%s AND reason='pending')
        AND NOT EXISTS(SELECT FROM wc.feed_pending WHERE edition=%s AND consumer='rolling_activity')
        AND NOT EXISTS(SELECT FROM wc.rolling_member WHERE edition=%s AND next_day<=current_date-date '1970-01-01')""",(ed,)*4):
        raise Busy('awaiting completed bootstrap and drained changes')
    with maintenance(cur):
        pass


def publish(cur,ed,proof):
    day, high, totals, digest, writers = proof
    with maintenance(cur):
        cur.execute('BEGIN ISOLATION LEVEL REPEATABLE READ')
        try:
            if not query(cur,"""SELECT current_date-date '1970-01-01'=%s
                AND (SELECT max(id) FROM wc.character_identity WHERE edition=%s)=%s
                AND EXISTS(SELECT FROM wc.rolling_totals WHERE edition=%s AND kind='edition' AND key=edition
                  AND ARRAY[n7,p7,n30,p30,n60,nall,pall]=%s::bigint[])""",(day,ed,high,ed,totals)):
                raise RuntimeError('reference changed before release')
            cur.execute("""DELETE FROM wc.rolling_gap WHERE edition=%s AND source='character_armory_snapshots'
                AND writer=ANY(%s::bigint[])""",(ed,list(writers)))
            if cur.rowcount!=len(writers):
                raise RuntimeError('gap proof changed')
            cur.execute("""INSERT INTO wc.rolling_release
              (edition,day,through_identity,evidence_sha256,coverage_ok,parity_ok,reader_ok,published,verified_only)
              SELECT %s,%s,b.through_identity,%s,true,true,true,false,true FROM wc.rolling_bootstrap b
              JOIN wc.rolling_edition_bootstrap e ON e.done AND e.after_identity=b.through_identity
              WHERE b.id AND e.edition=%s""",(ed,day,digest,ed))
            if cur.rowcount!=1:
                raise RuntimeError('cursor mismatch')
            if not query(cur,'SELECT EXISTS(SELECT FROM wc.rolling_ready WHERE edition=%s)',(ed,)):
                raise Busy('release gates')
            cur.execute('UPDATE wc.rolling_release SET published=true WHERE edition=%s',(ed,))
            if not query(cur,"""SELECT EXISTS(SELECT FROM wc.read_seen(%s)
                WHERE last_day=%s AND ARRAY[n7,p7,n30,p30,nall,pall]=%s::bigint[])""",
                (ed,day,totals[:4]+totals[5:])):
                raise RuntimeError('reader mismatch')
            cur.execute('COMMIT')
        except Exception:
            cur.execute('ROLLBACK')
            raise


def facets(cur,ed):
    with maintenance(cur):
        if not query(cur,"""SELECT EXISTS(SELECT FROM wc.rolling_ready WHERE edition=%s AND published)
             AND NOT EXISTS(SELECT FROM wc.rolling_realm_due WHERE edition=%s)
             AND NOT EXISTS(SELECT FROM wc.rolling_home WHERE edition=%s AND due<=extract(epoch FROM now()))
             AND (SELECT count(*) FROM pg_locks WHERE classid=30563 AND objid IN (1,2))<2""",(ed,ed,ed)):
            raise Busy('waiting for facet deadlines')
        script('rolling-pilot-facets.sql',ed,True)


def main():
    db=psycopg2.connect('dbname=marketlens port=5433 application_name=rolling-standard-release')
    db.autocommit=True
    cur=db.cursor()
    cur.execute("""SET timezone='UTC'; SET statement_timeout='2400ms'; SET lock_timeout='200ms';
      SET idle_in_transaction_session_timeout='5s'; SET temp_file_limit='8MB'; SET max_parallel_workers_per_gather=0""")
    if sys.argv[1:]==['--check']:
        with maintenance(cur):
            print('maintenance admission available')
        return
    if sys.argv[1:]!=['--continue'] or os.geteuid()==0:
        raise SystemExit('run as postgres with --continue')
    failures=[]
    for ed in ORDER:
        print(time.strftime('%FT%TZ',time.gmtime()),ed,flush=True)
        try:
            if query(cur,'SELECT EXISTS(SELECT FROM wc.rolling_release WHERE edition=%s)',(ed,)):
                print('existing release retained',ed)
                continue
            wait_for(lambda:admit(cur,ed),3600)
            wait_for(lambda:settled(cur,ed),48*3600)
            proof=verify(ed,review=True)
            wait_for(lambda:publish(cur,ed,proof),600)
            print('released verified seen',ed,flush=True)
            wait_for(lambda:facets(cur,ed),600)
            print('released facets',ed,flush=True)
        except Exception as exc:
            print(ed,'held',str(exc)[:300],flush=True)
            failures.append(ed)
    db.close()
    if failures:
        raise SystemExit('review required: '+','.join(failures))


if __name__=='__main__':
    main()
