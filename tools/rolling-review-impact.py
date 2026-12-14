"""One read-only pass over open reviews. Never prints names or source keys."""
import collections
import os
import time
import psycopg2

# Indexed keys, activity days, supporting evidence. A candidate is never a
# binding. Existing review decisions preserve the dated/region conflict tests.
SOURCES = {
    'character_inspects': (
        '(p.source_game,p.guid,p.captured_at)=(q.k[1],q.k[2],q.k[3]::bigint)',
        'select p.captured_at/86400 d',
        """coalesce((select identity_id from ingest_character_identity n where
        (n.source_game,n.game,n.character_key)=(p.source_game,p.game,p.character_key)),
        (select id from legacy_identity l where
        (l.source_game,l.game,l.character_key)=(p.source_game,p.game,p.character_key)))"""),
    'character_armory_profiles': (
        '(p.source_game,p.region,p.character_id)=(q.k[1],q.k[2],q.k[3]::bigint)',
        """select floor(extract(epoch from p.last_login_at)/86400) d union all
        select (s.profile_json->>'last_login_timestamp')::bigint/86400000 from character_armory_snapshots s
        where (s.source_game,s.region,s.character_id)=(p.source_game,p.region,p.character_id)
        and s.profile_json->>'last_login_timestamp' ~ '^[0-9]{1,16}$'""",
        """(select i.id from character_identity i where p.source_game<>'forever' and p.character_id>0
        and (i.edition,i.region,i.armory_id)=(p.source_game,p.region,p.character_id))"""),
    'forever_armory_profiles': (
        '(p.region,p.character_id)=(q.k[1],q.k[2]::bigint)',
        """select floor(extract(epoch from p.last_login_at)/86400) d union all
        select floor(extract(epoch from s.last_login_at)/86400) from forever_armory_snapshots s
        where (s.region,s.character_id)=(p.region,p.character_id)""",
        """(select v.identity_id from external_verified_characters v where
        (v.region,v.name)=(p.region,p.full_name) and p.character_id>0 and v.blizzard_character_id=p.character_id
        and lower(p.class_name)=lower(v.class) and lower(p.race_name)=lower(v.race)
        and lower(p.faction)=lower(v.faction))"""),
    'external_verified_characters': (
        '(p.region,p.name)=(q.k[1],q.k[2])','select floor(extract(epoch from p.last_login_at)/86400) d',
        """(select f.identity_id from forever_armory_profiles f where
        (f.region,f.character_id)=(p.region,p.blizzard_character_id) and p.blizzard_character_id>0
        and lower(f.full_name)=lower(p.name) and lower(f.class_name)=lower(p.class)
        and lower(f.race_name)=lower(p.race) and f.last_login_at=p.last_login_at)"""),
    'external_classicplus_characters': (
        '(p.source_sha256,p.name)=(q.k[1],q.k[2])',
        "select p.last_seen_day-date '1970-01-01' d",'NULL::bigint'),
    'external_who_sightings': (
        '(p.scope_id,p.batch_id,p.name)=(q.k[1],q.k[2],q.k[3])',
        """select floor(extract(epoch from b.last_observed_at)/86400) d from external_who_batches b
        where (b.scope_id,b.batch_id)=(p.scope_id,p.batch_id) and b.source_sha256=p.source_sha256""",'NULL::bigint'),
    'external_tw_characters': (
        '(p.region,p.slug)=(q.k[1],q.k[2])',
        """select floor(extract(epoch from p.first_seen)/86400) d union all
        select floor(extract(epoch from p.last_seen)/86400)""",'NULL::bigint')
}


def connect():
    db = psycopg2.connect('dbname=marketlens port=5433 application_name=rolling-review')
    db.autocommit = True
    cur = db.cursor()
    cur.execute("""set default_transaction_read_only=on;set timezone='UTC';set search_path=pg_catalog,wc,marketlens_import;
    set statement_timeout='2200ms';set lock_timeout='200ms';set jit=off;set work_mem='4MB';
    set max_parallel_workers_per_gather=0;set temp_file_limit='8MB'""")
    return db, cur


def admit(cur):
    for _ in range(120):
        if any(os.statvfs(p).f_bavail * os.statvfs(p).f_frsize < m * 1024**3
               for p, m in [('/', 12), ('/mnt/pgdata', 5)]):
            raise RuntimeError('disk guard')
        cur.execute("""select not exists(select from wc.feed_pending limit 1 offset 511)
        and not exists(select from wc.feed_pending where changed_at<now()-interval '120s')
        and not exists(select from pg_stat_activity where usename='wc_ingest' and wait_event_type='Lock')
        and (select count(*) from pg_stat_activity)<80
        and not exists(select from wc.job where enabled and area='ingest' and next_run<now()-interval '2min' and coalesce(lease_until,now())<=now())
        and (select coalesce(sum(size),0) from pg_tablespace t cross join lateral pg_ls_tmpdir(t.oid) where t.spcname<>'pg_global')<4294967296""")
        if cur.fetchone()[0] and int(open('/proc/meminfo').read().split('MemAvailable:')[1].split()[0]) > 1100000:
            cur.execute("select pg_try_advisory_lock(30563,1) or pg_try_advisory_lock(30563,2)")
            if cur.fetchone()[0]:
                return
        time.sleep(2)
    raise RuntimeError('pressure guard')


def run():
    db, cur = connect()
    cur.execute("select clock_timestamp(),current_date-date '1970-01-01'")
    start, day = cur.fetchone()
    print(start, day, 'source edition reason rows bound candidates undated lifetime recent60 recent30 recent7 missing',flush=True)
    for src,(key,days,candidate) in SOURCES.items():
        cur.execute('select k from binding_review where src=%s order by k desc limit 1',(src,))
        high = cur.fetchone()
        if not high:
            continue
        pos = []
        counts = collections.defaultdict(lambda:[0]*9)
        while pos != high[0]:
            admit(cur)
            try:
                cur.execute(f"""with page as materialized (
                select k,edition,reason,queued_at from binding_review where src=%s and k>%s and k<=%s order by k limit 512),
                facts as (select q.*,p.identity_id,p.found,{candidate} owner,t.last_day
                from page q left join lateral (select true found,x.* from {src} x where {key.replace('p.', 'x.')} limit 1) p on true
                cross join lateral (select max(d) filter(where d>0 and d<=%s) last_day from ({days}) d) t)
                select edition,reason,count(*),count(identity_id),count(owner),
                count(*) filter(where last_day is null and found),count(last_day),
                count(*) filter(where last_day>=%s-59),count(*) filter(where last_day>=%s-29),
                count(*) filter(where last_day>=%s-6),count(*) filter(where found is null),
                (select k from page order by k desc limit 1) from facts
                where queued_at<=%s and reason<>'pending' group by 1,2
                union all select null,null,0,0,0,0,0,0,0,0,0,k from (select k from page order by k desc limit 1) z""",
                            (src,pos,high[0],day,day,day,day,start))
                rows=cur.fetchall()
            finally:
                cur.execute("select pg_advisory_unlock_all()")
            if not rows:
                break
            pos=rows[-1][-1]
            for ed,reason,*data in rows:
                if ed:
                    counts[ed,reason]=[a+b for a,b in zip(counts[ed,reason],data[:-1])]
            time.sleep(.12)
        for (ed,reason),data in sorted(counts.items()):
            print(src,ed,reason,*data,flush=True)
    db.close()


if __name__ == '__main__':
    run()
