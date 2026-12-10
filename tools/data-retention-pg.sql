-- Nightly retention for tables nothing reads in full (run by wowcensus-auction-retention, 09:20 UTC).
--
--   history                   item price per realm per UTC day (ts = unix day). The site only counts its
--                             days; item charts read local_auction_snapshots. Same rule as the auction
--                             scans: every day for `keep_days`, then one row per item per realm per month
--                             (the latest).
--   character_observations    per character per day sightings. The homepage reads 14 days; imports
--                             upsert today's row. Rows older than 30 days go.
--   character_pull_receipts   upload receipts. Acks and the profile watermark read them within hours of
--                             an upload. Rows older than 30 days go.
--
-- character_observations carries census_dirty triggers, but the census does not read it, so the caller
-- deletes with session_replication_role = replica (postgres only) to avoid marking characters dirty.
--
-- One-time: history.ts was written two ways (add-on imports used YYYYMMDD, the Retail API unix days).
-- tools/import-functions.py now writes unix days; the DO block below converts the old rows, dropping a
-- YYYYMMDD row where the same item, realm and day already has a unix-day row.

DO $$
DECLARE g text; n bigint; total bigint := 0;
BEGIN
  FOR g IN SELECT DISTINCT game FROM marketlens_import.history WHERE ts >= 19000101 LOOP
    DELETE FROM marketlens_import.history d
    WHERE d.game = g AND d.ts >= 19000101
      AND EXISTS (SELECT 1 FROM marketlens_import.history e WHERE e.game = d.game AND e.id = d.id
                  AND e.ts = to_date(d.ts::text, 'YYYYMMDD') - date '1970-01-01');
    UPDATE marketlens_import.history SET ts = to_date(ts::text, 'YYYYMMDD') - date '1970-01-01'
    WHERE game = g AND ts >= 19000101;
    GET DIAGNOSTICS n = ROW_COUNT; total := total + n;
  END LOOP;
  RAISE NOTICE 'history rows converted to unix days: %', total;
END $$;

CREATE OR REPLACE PROCEDURE marketlens_import.data_retention(keep_days integer DEFAULT 7, full_history boolean DEFAULT false)
LANGUAGE plpgsql AS $$
DECLARE
  today bigint := extract(epoch FROM now())::bigint / 86400;
  cutoff bigint := today - keep_days;
  lower_day bigint := CASE WHEN full_history THEN 0 ELSE
    (date_trunc('month', (now() - make_interval(days => keep_days + 31)) AT TIME ZONE 'UTC')::date - date '1970-01-01') END;
  g text; n bigint; hist bigint := 0; obs bigint; rec bigint;
BEGIN
  FOR g IN SELECT DISTINCT game FROM marketlens_import.history ORDER BY 1 LOOP
    DELETE FROM marketlens_import.history h
    USING (
      SELECT id, ts, row_number() OVER (PARTITION BY id, date_trunc('month', date '1970-01-01' + ts::integer) ORDER BY ts DESC) rn
      FROM marketlens_import.history WHERE game = g AND ts >= lower_day AND ts < cutoff AND ts < 19000101
    ) x
    WHERE x.rn > 1 AND h.game = g AND h.id = x.id AND h.ts = x.ts;
    GET DIAGNOSTICS n = ROW_COUNT; hist := hist + n;
    COMMIT;
  END LOOP;

  DELETE FROM marketlens_import.character_observations WHERE day < today - 30;
  GET DIAGNOSTICS obs = ROW_COUNT;
  COMMIT;
  DELETE FROM marketlens_import.character_pull_receipts WHERE received_at < now() - interval '30 days';
  GET DIAGNOSTICS rec = ROW_COUNT;
  COMMIT;
  RAISE NOTICE 'retention: history % rows, daily sightings % rows, upload receipts % rows', hist, obs, rec;
END $$;
ALTER PROCEDURE marketlens_import.data_retention(integer, boolean) OWNER TO wowcensus;
