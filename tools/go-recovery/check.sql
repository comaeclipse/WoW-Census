-- Private socket on the restored copy only. Output contains no character keys.
SET statement_timeout='90s';
SET enable_seqscan=off;
SELECT current_setting('server_version'),system_identifier,pg_is_in_recovery(),
       pg_current_wal_lsn(),pg_tablespace_location(5867957)
  FROM pg_control_system();
SELECT 1 / (current_setting('listen_addresses')='' AND
  current_setting('port')='55917' AND current_setting('server_version_num')::int/10000=16 AND
  system_identifier=7704766174289969549 AND NOT pg_is_in_recovery() AND
  pg_current_wal_lsn() >= :'end'::pg_lsn AND pg_tablespace_location(5867957)=:'vol')::int
 FROM pg_control_system();
SELECT edition,tracked,seen_7d,prior_7d,calculated_at FROM wc.home_activity_stats ORDER BY edition;
SELECT src,sum(examined),sum(bound) FROM wc.binding_slice GROUP BY src ORDER BY src;
DO $$
DECLARE
  r record;
  n int;
BEGIN
  IF EXISTS(SELECT FROM pg_index WHERE NOT indisvalid OR NOT indisready) THEN
    RAISE EXCEPTION 'invalid index';
  END IF;
  FOR r IN SELECT * FROM (VALUES
    ('marketlens_import.local_auction_snapshots','source_game,game,item_id,captured_at',5867957),
    ('marketlens_import.hourly_armory_queue','source,region,realm_key,name_key',5867957),
    ('marketlens_import.character_observations','game,source_game,character_key,day',0),
    ('wc.character_identity','id',0)
  ) t(tbl,keys,space) LOOP
    IF NOT EXISTS(SELECT FROM pg_index i JOIN pg_class c ON c.oid=i.indrelid
      JOIN pg_class j ON j.oid=i.indexrelid WHERE c.oid=r.tbl::regclass
      AND i.indisprimary AND c.reltablespace=r.space AND pg_relation_size(j.oid)>0
      AND (r.space=0 OR j.reltablespace=r.space)) THEN
      RAISE EXCEPTION 'check placement and primary key of %',r.tbl;
    END IF;
    EXECUTE format('SELECT count(*) FROM (SELECT %s FROM %s ORDER BY %s LIMIT 128) s JOIN %s t USING (%s)',
       r.keys,r.tbl,r.keys,r.tbl,r.keys) INTO n;
    IF n<>128 THEN RAISE EXCEPTION 'key lookup failed %',r.tbl; END IF;
    RAISE NOTICE '% repeated primary key matches %',r.tbl,n;
  END LOOP;
  IF (SELECT count(*) FROM wc.home_activity_stats WHERE tracked>0 AND seen_7d BETWEEN 0 AND tracked
      AND cardinality(daily)=14)<>8 OR (SELECT sum(tracked) FROM wc.home_activity_stats)<8700000
     OR (SELECT sum(bound) FROM wc.binding_slice)<615757 THEN
    RAISE EXCEPTION 'unexpected edition or reconciliation statistics';
  END IF;
END $$;

-- Check visibility maps implicated during replay, only in this private
-- drill. Discard the diagnostic extension and its schema on completion.
BEGIN READ WRITE;
SET LOCAL statement_timeout='15min';
SET LOCAL search_path=pg_catalog;
SELECT 1 / (current_setting('data_directory') =
  current_setting('unix_socket_directories')||'/data' AND
  current_setting('data_directory') ~ '^/mnt/wc-restore/[0-9]{8}T[0-9]{6}Z/data$')::int;
CREATE SCHEMA wc_restore_check;
CREATE EXTENSION pg_visibility WITH SCHEMA wc_restore_check;
CREATE TEMP TABLE vm_check ON COMMIT DROP AS
WITH logs AS (
  SELECT pg_read_file(current_setting('unix_socket_directories')||'/recovery.log') AS body
), paths AS (
  SELECT DISTINCT m[1] AS path FROM logs,
    regexp_matches(body,'writing block [0-9]+ of relation ([^[:space:]]+_vm)','g') m
), objects AS (
  SELECT path,pg_filenode_relation(
    coalesce(substring(path FROM '^pg_tblspc/([0-9]+)/')::oid,0::oid),
    substring(path FROM '/([0-9]+)_vm$')::oid) AS tbl
  FROM paths WHERE path LIKE '%/'||(SELECT oid FROM pg_database WHERE datname=current_database())||'/%'
)
SELECT path,tbl,
 (SELECT count(*) FROM wc_restore_check.pg_check_visible(tbl)) AS bad_visible,
 (SELECT count(*) FROM wc_restore_check.pg_check_frozen(tbl)) AS bad_frozen
FROM objects;
TABLE vm_check;
SELECT 1 / (NOT EXISTS(SELECT FROM vm_check WHERE tbl IS NULL OR bad_visible<>0 OR bad_frozen<>0))::int;
ROLLBACK;
