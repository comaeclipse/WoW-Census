-- Empty by default. An operator admits a reviewed edition before the global
-- walk begins. Reuse the singleton's immutable high water and scheduler lease.
CREATE TABLE wc.rolling_edition_bootstrap (
 edition text PRIMARY KEY CHECK (edition<>''),
 after_identity bigint NOT NULL DEFAULT 0 CHECK (after_identity>=0),
 done boolean NOT NULL DEFAULT false,
 admitted_at timestamptz NOT NULL DEFAULT clock_timestamp()
);
GRANT SELECT,UPDATE(after_identity,done) ON wc.rolling_edition_bootstrap TO wc_worker;
GRANT SELECT,INSERT(edition) ON wc.rolling_edition_bootstrap TO wc_maint;
-- A scoped certificate must cover the full frozen range. Preserve all the
-- coverage, evidence, publication, feed and calendar checks from 2052.
CREATE OR REPLACE VIEW wc.rolling_ready AS
 SELECT r.edition,r.day,r.published FROM wc.rolling_release r
 JOIN wc.rolling_bootstrap b ON b.id AND b.through_identity>=r.through_identity
  AND (b.after_identity>=r.through_identity OR
    (b.through_identity=r.through_identity AND EXISTS (
      SELECT FROM wc.rolling_edition_bootstrap x WHERE x.edition=r.edition
       AND x.done AND x.after_identity=b.through_identity)))
 JOIN wc.feed_consumer f ON f.name='rolling_activity' AND f.enabled
 JOIN wc.job j ON j.name='rolling_expire' AND j.enabled AND j.consecutive_failures=0
 WHERE r.day=(statement_timestamp() AT TIME ZONE 'UTC')::date-date '1970-01-01'
 AND (SELECT count(*) FROM pg_trigger WHERE tgfoid='wc.rolling_capture()'::regprocedure AND tgenabled IN ('O','A'))=57
 AND (SELECT count(*) FROM pg_trigger WHERE tgfoid='wc.rolling_indirect()'::regprocedure AND tgenabled IN ('O','A'))=39
 AND r.coverage_ok AND r.parity_ok AND r.reader_ok
 AND NOT EXISTS(SELECT FROM wc.rolling_gap g WHERE g.edition IN ('*',r.edition))
 AND NOT EXISTS(SELECT FROM wc.census_collection_cursor c WHERE c.edition=r.edition)
 AND NOT EXISTS(SELECT FROM wc.binding_slice s WHERE s.edition=r.edition AND s.need60>0 AND NOT s.done)
 AND NOT EXISTS(SELECT FROM wc.binding_walk w CROSS JOIN LATERAL (SELECT 1 FROM wc.binding_review q WHERE q.src=w.src AND q.edition=r.edition LIMIT 1) q)
 AND NOT EXISTS(SELECT FROM wc.feed_pending p WHERE p.consumer='rolling_activity' AND p.edition=r.edition)
 AND NOT EXISTS(SELECT FROM wc.rolling_member m WHERE m.next_day<=r.day AND m.edition=r.edition)
 AND EXISTS(SELECT FROM wc.rolling_scope s WHERE s.edition=r.edition AND s.kind='edition' AND s.key=r.edition);
