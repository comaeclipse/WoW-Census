\set ON_ERROR_STOP on
\if :{?hours}
\else
\set hours 24
\endif
SET statement_timeout='15s';
SET lock_timeout='250ms';
SET TIME ZONE 'UTC';
SELECT min(ts) AS a,max(ts) AS b FROM wc_capacity.sample
 WHERE ts >= (SELECT max(ts) FROM wc_capacity.sample)-make_interval(hours=>:hours)-interval '2 minutes' \gset
SELECT :'a' AS start_utc, :'b' AS end_utc, :'b'::timestamptz-:'a'::timestamptz elapsed;
SELECT object_name,parent_name,kind,workload,fs,bytes AS growth_bytes,round(bytes/1048576.0,3) AS growth_mib,event
FROM wc_capacity.delta(:'a',:'b') WHERE bytes>0 ORDER BY bytes DESC,object_name LIMIT 20;
SELECT workload,sum(bytes) net_bytes,sum(root_delta) root_bytes,sum(volume_delta) volume_bytes,
 sum(inserts) AS ins,sum(updates) AS upd,sum(deletes) AS del,sum(dead_change) estimated_dead_change
FROM wc_capacity.delta(:'a',:'b') GROUP BY 1 ORDER BY 2 DESC;
SELECT parent_name,sum(bytes) net_bytes,sum(inserts) ins,sum(updates) upd,sum(deletes) del,sum(dead_change) estimated_dead_change
FROM wc_capacity.delta(:'a',:'b')
WHERE parent_name ~ '\.(history|character_observations|local_auction_snapshots|character_pull_receipts|ingest_receipts|job_run|ingest_acknowledgements|character_cleanup_evidence|binding_applied|binding_review)$'
GROUP BY 1 ORDER BY 1;
SELECT job,count(*) runs, count(*) FILTER(WHERE NOT ok) failures,max(started_at) latest,sum(rows_in) reported_rows
FROM wc.job_run WHERE started_at >= :'a' AND started_at < :'b' AND job IN
 ('data_retention','auction_retention','ingest_prune','job_run_retention','daily_auctions','hourly_armory','ingest_submissions')
GROUP BY job ORDER BY job;
SELECT i.ts,i.elapsed,i.root_growth,i.volume_growth,i.spool_growth,i.log_growth,i.recovery_growth,
 i.wal_on_disk,i.tmp_on_disk,i.wal_generated,i.temp_generated,i.examined,i.newly_bound,i.remaining,
 p.change_examined-q.change_examined change_examined,p.change_bound-q.change_bound change_bound,
 p.rolling_cursor-q.rolling_cursor rolling_advance,p.bundle_active,p.backlog_estimate,i.reset
FROM wc_capacity.intervals i LEFT JOIN wc_capacity.progress p ON p.ts=i.ts
LEFT JOIN wc_capacity.progress q ON q.ts=i.prev WHERE i.prev>=:'a' ORDER BY i.ts;
SELECT ts,root_free,volume_free,round(root_free/1073741824.0-12,2) root_margin_gib,
 round(volume_free/1073741824.0-5,2) volume_margin_gib FROM wc_capacity.sample ORDER BY ts DESC LIMIT 1;
-- Whole UTC days with all 24 hourly intervals. Flag active migrations instead
-- of subtracting all writes to shared tables and calling the remainder normal.
WITH days AS (
 SELECT date_trunc('day',i.prev) AS day,
 sum(i.root_growth-i.wal_on_disk-c.tmp_root+o.tmp_root) AS root_b,
 sum(i.volume_growth-c.tmp_volume+o.tmp_volume) AS volume_b,
 bool_or(i.reset OR p.ts IS NULL OR q.ts IS NULL OR p.bundle_active OR q.bundle_active
   OR i.examined<>0 OR p.rolling_cursor IS DISTINCT FROM q.rolling_cursor
   OR i.remaining>0 OR NOT i.rolling_done) AS unsettled
 FROM wc_capacity.intervals i JOIN wc_capacity.sample c ON c.ts=i.ts JOIN wc_capacity.sample o ON o.ts=i.prev
 LEFT JOIN wc_capacity.progress p ON p.ts=i.ts LEFT JOIN wc_capacity.progress q ON q.ts=i.prev
 WHERE i.prev>=now()-interval '15 days'
 GROUP BY 1 HAVING count(*)=24 AND bool_and(elapsed BETWEEN interval '55 min' AND interval '65 min')
), recent AS (SELECT * FROM days WHERE NOT unsettled ORDER BY day DESC LIMIT 7),
rates AS (SELECT count(*) days,avg(root_b) r,avg(volume_b) v FROM recent)
SELECT days,round(r/1073741824,3) root_gib_per_day,round(v/1073741824,3) volume_gib_per_day,
 CASE WHEN r>0 THEN round((root_free-12*1073741824::bigint)/r,1) END root_days,
 CASE WHEN v>0 THEN round((volume_free-5*1073741824::bigint)/v,1) END volume_days
FROM rates CROSS JOIN (SELECT * FROM wc_capacity.sample ORDER BY ts DESC LIMIT 1) s WHERE days>=3;
