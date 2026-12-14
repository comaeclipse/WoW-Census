"""WoWCensus Go PG16 allocation monitor. No reads of application data heaps."""
import os
import subprocess
import sys
import psycopg2

G = 1 << 30
VOLUME = '/mnt/pgdata'
CATALOG = """
WITH obj AS (
 SELECT c.oid,coalesce(owner.oid,p.oid) parent,
 c.reltablespace,CASE WHEN owner.oid IS NOT NULL THEN 'toast'
 WHEN c.relkind='i' THEN 'index' ELSE 'heap' END k
 FROM pg_class c
 LEFT JOIN pg_index i ON i.indexrelid=c.oid
 JOIN pg_class p ON p.oid=coalesce(i.indrelid,c.oid)
 LEFT JOIN pg_class owner ON p.relkind='t' AND owner.reltoastrelid=p.oid
 JOIN pg_namespace ns ON ns.oid=coalesce(owner.relnamespace,p.relnamespace)
 WHERE c.relpersistence<>'t' AND c.relkind IN ('r','m','i','t')
 AND ns.nspname NOT IN ('pg_catalog','information_schema','pg_toast')
)
INSERT INTO wc_capacity.object_size
SELECT %s,o.oid,o.parent::regclass::text,o.oid::regclass::text,k,
 CASE WHEN reltablespace=0 THEN 'root' WHEN spcname='vol_pgdata' THEN 'volume' END,
 pg_relation_size(o.oid,'main')+pg_relation_size(o.oid,'fsm')+
 pg_relation_size(o.oid,'vm')+pg_relation_size(o.oid,'init'),
 n_tup_ins,n_tup_upd,n_tup_del,n_live_tup,n_dead_tup,
 vacuum_count+autovacuum_count,greatest(last_vacuum,last_autovacuum)
FROM obj o LEFT JOIN pg_tablespace ON pg_tablespace.oid=o.reltablespace
LEFT JOIN pg_stat_user_tables s ON s.relid=o.oid
"""
SAMPLE = """
INSERT INTO wc_capacity.sample
SELECT %s,%s,%s,%s,%s,%s,%s,%s,
 (SELECT sum(size) FROM pg_ls_waldir()),
 (SELECT coalesce(sum(size),0) FROM pg_ls_tmpdir()),
 (SELECT coalesce(sum(size),0) FROM pg_ls_tmpdir(v.oid)),
 pg_current_wal_lsn(),d.temp_bytes,pg_postmaster_start_time(),d.stats_reset,
 b.examined,b.bound,b.remaining,r.through_identity,r.done
FROM pg_stat_database d CROSS JOIN pg_tablespace v
CROSS JOIN (SELECT sum(examined) examined,sum(bound) bound,
 coalesce(sum(greatest(need60-examined,0)) FILTER(WHERE enabled AND NOT done),0) remaining
 FROM wc.binding_slice) b
LEFT JOIN wc.rolling_bootstrap r ON r.id
WHERE d.datname=current_database() AND v.spcname='vol_pgdata'
"""

def disk(path):
    f = os.statvfs(path)
    return f.f_bavail*f.f_frsize,(f.f_blocks-f.f_bfree)*f.f_frsize

def size(path):
    p = subprocess.run(['/usr/bin/du','-sxB1',path], stdout=subprocess.PIPE,
                       stderr=subprocess.DEVNULL,timeout=18)
    return int(p.stdout.split()[0]) if p.returncode == 0 else None

def level(free, warning, critical):
    return 2 if free <= critical*G else int(free <= warning*G)

def alarm(cur,name,severity,summary):
    cur.execute("""INSERT INTO wc_capacity.alarm AS a VALUES(%s,%s,now(),now())
      ON CONFLICT(name) DO UPDATE SET severity=excluded.severity,
      changed=CASE WHEN a.severity<>excluded.severity THEN now() ELSE a.changed END,
      notified=now() WHERE a.severity<>excluded.severity OR
      (a.severity>0 AND a.notified<now()-interval '12 hours')
      RETURNING severity""",(name,severity))
    if cur.fetchone() and severity:
        cur.execute("""INSERT INTO wc.alert_event(source,entity,summary)
                       VALUES('capacity',%s,%s)""",(name,summary))
        print('capacity alert', name, summary)

def run():
    conn=psycopg2.connect(dbname='marketlens',port=5433,host='/var/run/postgresql',
                         application_name='wc-capacity',connect_timeout=4,
                         options='-c lock_timeout=200ms -c statement_timeout=8s -c idle_in_transaction_session_timeout=10s -c search_path=pg_catalog')
    with conn,conn.cursor() as c:
        c.execute("""SELECT pg_is_in_recovery(),pg_tablespace_location(oid)
                     FROM pg_tablespace WHERE spcname='vol_pgdata'""")
        if c.fetchone() != (False,VOLUME+'/pg16_tblspc'):
            raise RuntimeError('unexpected primary or tablespace')
        root,ru=disk('/')
        mounted=os.path.ismount(VOLUME) and os.stat(VOLUME).st_dev!=os.stat('/').st_dev
        vol,vu=disk(VOLUME) if mounted else (0,0)
        for name,free,warn,crit,floor in [('root',root,20,16,12),('vol_pgdata',vol,15,10,5)]:
            severity=level(free,warn,crit)
            label=['OK','Warning','Critical'][severity]
            alarm(c,name,severity,f'{label} {name} {free/G:.2f} GiB available. Guard {floor} GiB. Check mount and defer optional historical work before normal ingestion.')
        c.execute('SELECT max(ts),clock_timestamp() FROM wc_capacity.sample')
        last,now=c.fetchone()
        stale=last is not None and (now-last).total_seconds()>5400
        alarm(c,'collector',int(stale),'Hourly storage samples more than 90 minutes stale. Check wc-capacity.timer.')
        c.execute("""SELECT coalesce(captured,enrolled) < now()-interval '36 hours'
                     FROM wc_capacity.backup_status WHERE singleton""")
        row=c.fetchone()
        if row:
            alarm(c,'backup',2 if row[0] else 0,
                  'No restored Go PG16 recovery point captured within 36 hours. Check PC backup task and private logs.')
        c.execute("SELECT to_regclass('wc.home_discovery') IS NOT NULL")
        if c.fetchone()[0]:
            c.execute("""SELECT NOT EXISTS (SELECT FROM wc.home_discovery
                         WHERE as_of BETWEEN now()-interval '36 hours' AND now())""")
            alarm(c,'discovery',int(c.fetchone()[0]),
                  'Daily homepage discovery missing or older than 36 hours. Check PC backup and discovery logs.')
    if not mounted:
        raise RuntimeError('volume unavailable')
    if last and now.replace(minute=0,second=0,microsecond=0)<=last and '--baseline' not in sys.argv:
        return
    spool=size('/srv/wcstaging/spool')
    recovery=int(os.environ.get('WC_RECOVERY_BYTES') or 0) or None
    logs=int(os.environ.get('WC_LOG_BYTES') or 0) or None
    with conn,conn.cursor() as c:
        c.execute('SELECT pg_try_advisory_xact_lock(96742132)')
        if not c.fetchone()[0]:
            return
        c.execute(SAMPLE,(now,root,vol,ru,vu,spool,logs,recovery))
        if c.rowcount!=1:
            raise RuntimeError('sample metadata unavailable')
        c.execute(CATALOG,(now,))
        print(now,'objects',c.rowcount,'root',root,'volume',vol,'spool',spool)
        c.execute('SELECT count(*) FROM wc_capacity.object_size WHERE ts=%s AND (bytes IS NULL OR fs IS NULL)',(now,))
        if c.fetchone()[0]:
            raise RuntimeError('incomplete object sample')
        c.execute("""INSERT INTO wc_capacity.progress
          SELECT %s,sum(examined),sum(newly_bound),
          (SELECT after_identity FROM wc.rolling_bootstrap WHERE id),
          EXISTS(SELECT FROM pg_stat_activity WHERE application_name='wowcensus-character-bundle'),
          (SELECT n_live_tup FROM pg_stat_user_tables WHERE schemaname='wc' AND relname='binding_arrival')
          FROM wc.binding_stat WHERE lane='change'""",(now,))

if __name__=='__main__':
    run()
