-- Read-only rolling preflight. Never use an empty queue as publication approval.
-- Run with psql -X -v ON_ERROR_STOP=1. No fact scans or per-scope recounts.
BEGIN READ ONLY;
SET LOCAL statement_timeout='3s';
SET LOCAL lock_timeout='250ms';
SET LOCAL max_parallel_workers_per_gather=0;
SELECT src,edition,s.done,s.need60,s.examined,s.bound,s.unresolved,s.ambiguous,
 CASE WHEN s.done THEN 0 ELSE greatest(0,s.need60-s.examined) END planned_unvisited,
 coalesce(a.inserted,0) arrivals,a.unbound AS missing_at_insert,
 CASE WHEN a.inserted IS NULL THEN 'unobserved' WHEN a.unbound>0 THEN 'check review' ELSE 'bound at insert' END ingress
FROM wc.binding_slice s FULL JOIN (
 SELECT src,edition,sum(inserted) inserted,sum(unbound) unbound FROM wc.binding_arrival
 WHERE arrived>=now()-interval '24 hours' GROUP BY src,edition
) a USING(src,edition) ORDER BY 1,2;
SELECT w.src,count(*) FILTER(WHERE t.tgenabled IN ('O','A')) AS active_of_four
FROM wc.binding_walk w LEFT JOIN pg_trigger t
 ON t.tgrelid=to_regclass('marketlens_import.'||w.src)
 AND t.tgname IN ('binding_insert','binding_update','binding_delete','binding_arrivals')
GROUP BY w.src ORDER BY 1;
SELECT now(),edition,game,phase,now()-started_at age,after,
 left(md5(after_key),12) AS key_fingerprint FROM wc.census_collection_cursor ORDER BY game;
SELECT after_identity,through_identity,done,published,
 (SELECT enabled FROM wc.feed_consumer WHERE name='rolling_activity') change_consumer,
 (SELECT count(*) FROM pg_trigger WHERE tgfoid=to_regprocedure('wc.rolling_capture()')
 AND tgenabled IN ('O','A') AND tgname IN ('rolling_ins','rolling_upd','rolling_del')) capture_triggers_of_57,
 (SELECT count(*) FROM pg_trigger WHERE tgfoid=to_regprocedure('wc.facet_capture()')
 AND tgenabled IN ('O','A')) facet_triggers_of_8,
 EXISTS(SELECT FROM wc.feed_pending WHERE consumer='rolling_activity') changes_pending,
 EXISTS(SELECT FROM wc.rolling_member WHERE next_day<=(now() AT TIME ZONE 'UTC')::date-date '1970-01-01') expiry_due
FROM wc.rolling_bootstrap;
SELECT c.relname,t.spcname,pg_relation_size(c.oid) bytes,i.indisvalid,i.indisready
FROM pg_class c LEFT JOIN pg_tablespace t ON t.oid=c.reltablespace
LEFT JOIN pg_index i ON i.indexrelid=c.oid
WHERE c.relnamespace='wc'::regnamespace AND c.relkind IN ('r','i')
AND (c.relname LIKE 'rolling_%' OR c.relname='character_identity_merge_parent') ORDER BY 1;
WITH required(tbl,idx,keys) AS (VALUES
 ('character_location_observations','rolling_location_identity_day','game, source_game, character_key, observed_at'),
 ('forever_armory_profiles','rolling_forever_profile_identity','identity_id'),
 ('external_verified_characters','rolling_verified_identity','identity_id'),
 ('external_who_sightings','rolling_who_identity','identity_id'),
 ('ingest_seller_observations','rolling_seller_identity','source_game, identity_id'))
SELECT tbl,idx,pg_relation_size(to_regclass('marketlens_import.'||tbl)) heap_bytes,
 coalesce(i.indisready AND i.indisvalid AND i.indpred IS NULL AND i.indexprs IS NULL
 AND pg_get_indexdef(i.indexrelid)='CREATE INDEX '||idx||' ON marketlens_import.'||tbl||' USING btree ('||keys||')',false) matches
FROM required LEFT JOIN pg_index i ON i.indexrelid=to_regclass('marketlens_import.'||idx)
 AND i.indrelid=to_regclass('marketlens_import.'||tbl);
COMMIT;
