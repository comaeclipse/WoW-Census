-- Run under existing scheduler maintenance admission, never from cron.
-- Apply once before the first frozen range. No cursor resets.
\set ON_ERROR_STOP on
BEGIN;
SET LOCAL lock_timeout='250ms';
SET LOCAL statement_timeout='4s';
DO $$
DECLARE tr record; n int:=0;
BEGIN
 IF EXISTS(SELECT FROM wc.rolling_bootstrap WHERE through_identity IS NOT NULL OR done OR published)
 OR EXISTS(SELECT FROM wc.rolling_release)
 OR EXISTS(SELECT FROM wc.census_collection_cursor)
 OR EXISTS(SELECT FROM wc.feed_consumer WHERE name='rolling_activity' AND enabled)
 OR EXISTS(SELECT FROM wc.job WHERE name IN ('rolling_bootstrap','rolling_expire') AND enabled)
 OR (SELECT count(*) FROM wc.schema_migrations WHERE version IN (1032,1035,2039,2040,2048,2051,2052,2053))<>8
 THEN RAISE EXCEPTION 'first admission blocked'; END IF;
 FOR tr IN SELECT tgrelid::regclass tbl,tgname FROM pg_trigger WHERE tgfoid IN
  ('wc.rolling_capture()'::regprocedure,'wc.rolling_indirect()'::regprocedure,'wc.facet_capture()'::regprocedure) ORDER BY tgrelid,tgname LOOP
  EXECUTE format('ALTER TABLE %s ENABLE TRIGGER %I',tr.tbl,tr.tgname);
  n:=n+1;
 END LOOP;
 IF n<>104 THEN RAISE EXCEPTION 'expected 104 capture triggers, found %',n; END IF;
 UPDATE wc.feed_consumer SET enabled=true WHERE name='rolling_activity';
 IF NOT FOUND THEN RAISE EXCEPTION 'no rolling consumer'; END IF;
END $$;
COMMIT;
