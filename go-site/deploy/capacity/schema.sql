BEGIN;
SET LOCAL lock_timeout='250ms';
CREATE SCHEMA IF NOT EXISTS wc_capacity;
REVOKE ALL ON SCHEMA wc_capacity FROM PUBLIC;
CREATE TABLE IF NOT EXISTS wc_capacity.backup_status (
 singleton boolean PRIMARY KEY DEFAULT true CHECK (singleton),
 enrolled timestamptz NOT NULL DEFAULT clock_timestamp(),
 generation text, captured timestamptz, verified timestamptz, digest text
);
CREATE TABLE IF NOT EXISTS wc_capacity.sample (
 ts timestamptz PRIMARY KEY, root_free bigint, volume_free bigint,
 root_used bigint, volume_used bigint, spool bigint, logs bigint, recovery bigint,
 wal_disk bigint, tmp_root bigint, tmp_volume bigint, lsn pg_lsn, temp_written bigint,
 postmaster timestamptz, stats_reset timestamptz, examined bigint, bound bigint,
 remaining bigint, rolling_through bigint, rolling_done boolean
);
CREATE TABLE IF NOT EXISTS wc_capacity.object_size (
 ts timestamptz REFERENCES wc_capacity.sample, obj oid, parent_name text,
 object_name text, kind text, fs text, bytes bigint, ins bigint, upd bigint,
 del bigint, live bigint, dead bigint, vacuums bigint, last_vacuum timestamptz,
 PRIMARY KEY(ts,obj)
);
CREATE TABLE IF NOT EXISTS wc_capacity.alarm (
 name text PRIMARY KEY, severity int, changed timestamptz, notified timestamptz
);
CREATE TABLE IF NOT EXISTS wc_capacity.progress (
 ts timestamptz PRIMARY KEY REFERENCES wc_capacity.sample,
 change_examined bigint, change_bound bigint, rolling_cursor bigint,
 bundle_active boolean, backlog_estimate bigint
);
CREATE OR REPLACE VIEW wc_capacity.objects AS
SELECT o.*, CASE
 WHEN parent_name ~ '^wc\.(binding_|.*bootstrap)' THEN 'reconciliation/bootstrap'
 WHEN parent_name ~ '^wc\.rolling_' THEN 'rolling/mixed'
 WHEN parent_name ~ '(receipt|acknowledg|ledger|job_|alert|queue|pending|watermark|health_sample|ingest_chunks|_checked|_evidence|_misses)' OR parent_name LIKE 'wc_capacity.%' THEN 'operations'
 WHEN parent_name ~ '(legacy_identity|character_identity|character_name|external_.*characters|activity_identity|character_inspects|armory_profiles)' THEN 'identity/shared'
 WHEN parent_name ~ '(armory|blizzard|talent|profession|profile_|gear|inspect)' THEN 'armory'
 WHEN parent_name ~ '(auction|\.history$|\.items$|seller)' THEN 'auction'
 WHEN parent_name ~ '(census|character_observations|character_location_observations|\.characters$|population_sweep|pop_samples|activity_day)' THEN 'census'
 ELSE 'other/shared' END AS workload
FROM wc_capacity.object_size o;
-- Use one row per OID, even across a tablespace move. New/dropped objects
-- count only when absent from a successful, complete catalog snapshot.
CREATE OR REPLACE FUNCTION wc_capacity.delta(a timestamptz,b timestamptz)
RETURNS TABLE (obj oid, object_name text, parent_name text, kind text, workload text,
 fs text, bytes bigint, root_delta bigint, volume_delta bigint,
 inserts bigint, updates bigint, deletes bigint, dead_change bigint, event text)
LANGUAGE sql STABLE AS $$
 WITH old AS (SELECT * FROM wc_capacity.objects WHERE ts=a),
 cur AS (SELECT * FROM wc_capacity.objects WHERE ts=b)
 SELECT coalesce(y.obj,x.obj),coalesce(y.object_name,x.object_name),
 coalesce(y.parent_name,x.parent_name),coalesce(y.kind,x.kind),coalesce(y.workload,x.workload),
 coalesce(y.fs,x.fs),coalesce(y.bytes,0)-coalesce(x.bytes,0),
 coalesce(y.bytes*(y.fs='root')::int,0)-coalesce(x.bytes*(x.fs='root')::int,0),
 coalesce(y.bytes*(y.fs='volume')::int,0)-coalesce(x.bytes*(x.fs='volume')::int,0),
 CASE WHEN y.ins>=x.ins THEN y.ins-x.ins END,CASE WHEN y.upd>=x.upd THEN y.upd-x.upd END,
 CASE WHEN y.del>=x.del THEN y.del-x.del END,y.dead-x.dead,
 CASE WHEN x.obj IS NULL THEN 'created' WHEN y.obj IS NULL THEN 'dropped'
 WHEN x.fs<>y.fs THEN 'moved' WHEN y.ins<x.ins OR y.upd<x.upd OR y.del<x.del THEN 'counter reset'
 ELSE 'existing' END
 FROM old x FULL JOIN cur y USING(obj)
 WHERE a<b AND EXISTS(SELECT FROM wc_capacity.sample WHERE ts=a)
 AND EXISTS(SELECT FROM wc_capacity.sample WHERE ts=b)
$$;
CREATE OR REPLACE VIEW wc_capacity.intervals AS
 WITH t AS (SELECT *,lag(ts) OVER(ORDER BY ts) AS prev FROM wc_capacity.sample)
 SELECT t.ts,t.prev,t.ts-t.prev elapsed,p.root_free-t.root_free root_growth,
 p.volume_free-t.volume_free volume_growth,t.spool-p.spool spool_growth,
 t.logs-p.logs log_growth,t.recovery-p.recovery recovery_growth,
 t.wal_disk-p.wal_disk wal_on_disk,t.tmp_root+t.tmp_volume-p.tmp_root-p.tmp_volume tmp_on_disk,
 t.lsn-p.lsn wal_generated,t.temp_written-p.temp_written temp_generated,
 t.examined-p.examined examined,t.bound-p.bound newly_bound,t.remaining,
 t.rolling_through-p.rolling_through rolling_progress,t.rolling_done,
 t.postmaster<>p.postmaster OR t.stats_reset IS DISTINCT FROM p.stats_reset AS reset
 FROM t JOIN wc_capacity.sample p ON p.ts=t.prev;
COMMIT;
