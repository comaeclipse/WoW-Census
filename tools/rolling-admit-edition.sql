-- Only after capture and the combined worker are live, under shared admission.
-- Use -v edition=... with psql -X. The worker freezes one high water for all.
\set ON_ERROR_STOP on
BEGIN;
SET LOCAL statement_timeout='3s';
SET LOCAL lock_timeout='250ms';
SELECT set_config('wc.target_edition', :'edition', true);
DO $$
DECLARE ed text:=current_setting('wc.target_edition');
BEGIN
 PERFORM 1 FROM wc.rolling_bootstrap WHERE id AND NOT done AND after_identity=0 FOR UPDATE;
 IF NOT FOUND OR NOT EXISTS(SELECT FROM wc.home_activity_stats WHERE edition=ed)
 OR NOT EXISTS(SELECT FROM wc.feed_consumer WHERE name='rolling_activity' AND enabled)
 OR NOT EXISTS(SELECT FROM wc.job WHERE name='rolling_expire' AND enabled AND consecutive_failures=0)
 OR EXISTS(SELECT FROM wc.job WHERE name='rolling_bootstrap' AND enabled)
 OR EXISTS(SELECT FROM wc.census_collection_cursor)
 OR EXISTS(SELECT FROM wc.binding_slice WHERE edition=ed AND need60>0 AND NOT done)
 -- This starts a private calculation only. Unknown owners are excluded
 -- from verified membership. Public use requires a separate certificate.
 OR NOT wc.rolling_accepts(ed)
 OR EXISTS(SELECT FROM wc.binding_review WHERE edition=ed AND reason='pending')
 OR EXISTS(SELECT FROM wc.rolling_release WHERE edition=ed)
 OR EXISTS(SELECT FROM wc.rolling_gap g WHERE g.edition IN ('*',ed))
 OR EXISTS(SELECT FROM wc.feed_pending LIMIT 1)
 THEN RAISE EXCEPTION 'edition not eligible %',ed; END IF;
 INSERT INTO wc.rolling_edition_bootstrap(edition) VALUES (ed);
 UPDATE wc.job SET enabled=true WHERE name='rolling_bootstrap';
 IF NOT FOUND THEN RAISE EXCEPTION 'rolling job absent'; END IF;
END $$;
COMMIT;
