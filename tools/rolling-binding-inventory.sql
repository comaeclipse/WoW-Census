-- One-time diagnostic using psql, PostgreSQL 16+. Verify both disks before
-- running. Reject partial output or changed before/after write counters.
-- part columns: source, edition, rows, bound, missing 7/30/60, unknown day,
-- total recent, future. Count primary source timestamps only, not snapshots.
\set ON_ERROR_STOP on
SET default_transaction_read_only=on;
SET statement_timeout='3s';
SET lock_timeout='250ms';
SET max_parallel_workers_per_gather=0;
SET work_mem='4MB';
SET timezone='UTC';
SET jit=off;
SELECT 'before',relname,n_tup_ins,n_tup_upd,n_tup_del FROM pg_stat_user_tables where relname in (select src from wc.binding_walk);
WITH src(t,ed,d,j) AS (VALUES
('character_armory_profiles','source_game','last_login_at::date',''),
('character_inspects','source_game','date ''1970-01-01''+(captured_at/86400)::int',''),
('external_verified_characters','''forever''::text','last_login_at::date',''),
('forever_armory_profiles','''forever''::text','last_login_at::date',''),
('external_classicplus_characters','''forever''::text','last_seen_day',''),
('external_tw_characters','''forever''::text','greatest(first_seen,last_seen)::date',''),
('external_who_sightings','''forever''::text','b.last_observed_at::date','left join marketlens_import.external_who_batches b using(scope_id,batch_id)'))
SELECT format($page$
DO $guard$ BEGIN
 IF NOT pg_try_advisory_xact_lock(30563,1000) OR NOT (pg_try_advisory_xact_lock(30563,1) OR pg_try_advisory_xact_lock(30563,2))
 OR (SELECT count(*) FROM pg_stat_activity WHERE backend_type='client backend')>=current_setting('max_connections')::int*.8
 OR EXISTS(SELECT FROM pg_stat_activity WHERE usename='wc_ingest' AND wait_event_type='Lock')
 OR EXISTS(SELECT FROM wc.job WHERE enabled AND area='ingest' AND next_run<now()-interval '2 minutes' AND (lease_until IS NULL OR lease_until<now()))
 OR EXISTS(SELECT FROM wc.feed_consumer c WHERE enabled AND name NOT IN ('census_collections','rolling_activity')
 AND EXISTS(SELECT FROM wc.feed_pending p WHERE p.consumer=c.name and changed_at<now()-interval '2 minutes'))
 OR (SELECT coalesce(sum(f.size),0) FROM pg_tablespace t CROSS JOIN LATERAL pg_ls_tmpdir(t.oid) f WHERE t.spcname<>'pg_global')>=4294967296
 THEN RAISE EXCEPTION 'deferred'; END IF; END $guard$;
SELECT 'part',%1$L,ed,count(*),count(identity_id),count(*) filter(where identity_id is null and d between current_date-6 and current_date),
count(*) filter(where identity_id is null and d between current_date-29 and current_date),
count(*) filter(where identity_id is null and d between current_date-59 and current_date),
count(*) filter(where identity_id is null and d is null),
count(*) filter(where d between current_date-59 and current_date),
count(*) filter(where identity_id is null and d>current_date)
FROM (SELECT %2$s ed,identity_id,%3$s d FROM marketlens_import.%1$I x %4$s
 WHERE x.ctid>='(%5$s,0)'::tid AND x.ctid<'(%6$s,0)'::tid) s GROUP BY ed;
SELECT pg_sleep(.075);
$page$,t,ed,d,j,i,i+2048)
FROM src CROSS JOIN LATERAL generate_series(0,(pg_relation_size(('marketlens_import.'||t)::regclass)/8192)::int,2048) i
ORDER BY t,i
\gexec
SELECT 'after',relname,n_tup_ins,n_tup_upd,n_tup_del FROM pg_stat_user_tables where relname in (select src from wc.binding_walk);
