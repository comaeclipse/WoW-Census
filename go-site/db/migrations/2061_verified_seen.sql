-- Explicit certification of the population with canonical owners. The
-- default certificate still requires full coverage. Never infer a match.
ALTER TABLE wc.rolling_release ADD COLUMN verified_only boolean NOT NULL DEFAULT false;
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
 AND wc.rolling_accepts(r.edition)
 AND r.coverage_ok AND r.parity_ok AND r.reader_ok
 AND NOT EXISTS(SELECT FROM wc.rolling_gap g WHERE g.edition IN ('*',r.edition))
 AND NOT EXISTS(SELECT FROM wc.census_collection_cursor c WHERE c.edition=r.edition)
 AND NOT EXISTS(SELECT FROM wc.binding_slice s WHERE s.edition=r.edition AND s.need60>0 AND NOT s.done)
 AND NOT EXISTS(SELECT FROM wc.binding_review q WHERE q.reason='pending' AND q.edition=r.edition)
 AND (r.verified_only OR NOT EXISTS(SELECT FROM wc.binding_walk w CROSS JOIN LATERAL (SELECT 1 FROM wc.binding_review q WHERE q.src=w.src AND q.edition=r.edition LIMIT 1) q))
 AND NOT EXISTS(SELECT FROM wc.feed_pending p WHERE p.consumer='rolling_activity' AND p.edition=r.edition)
 AND NOT EXISTS(SELECT FROM wc.rolling_member m WHERE m.next_day<=r.day AND m.edition=r.edition)
 AND EXISTS(SELECT FROM wc.rolling_scope s WHERE s.edition=r.edition AND s.kind='edition' AND s.key=r.edition);

-- Same statement snapshot as read_seen. NULL identifies a legacy result.
-- Count unlinked source rows, not missing players. The public note names
-- the two measured sources and never extrapolates beyond them.
CREATE FUNCTION wc.seen_unlinked(ed text) RETURNS bigint LANGUAGE plpgsql STABLE
 SECURITY DEFINER SET search_path=pg_catalog,wc AS $$
BEGIN
 IF NOT EXISTS(SELECT FROM wc.rolling_ready r JOIN wc.rolling_release c USING(edition)
   WHERE r.edition=ed AND r.published AND c.verified_only) THEN RETURN NULL; END IF;
 RETURN (SELECT count(*) FROM marketlens_import.character_inspects WHERE source_game=ed AND identity_id IS NULL)
       +(SELECT count(*) FROM marketlens_import.character_armory_profiles WHERE source_game=ed AND identity_id IS NULL);
END $$;
REVOKE ALL ON FUNCTION wc.seen_unlinked(text) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION wc.seen_unlinked(text) TO wc_web,wc_maint;

-- Realm and home require their own parity signoff. A scoped skip leaves
-- legacy tables available. Mark a skipped realm for the quiet-day catchup.
ALTER TABLE wc.rolling_facet_release ADD COLUMN realm_skipped boolean NOT NULL DEFAULT false;
GRANT SELECT ON wc.rolling_facet_release TO wc_worker;
DO $change$
DECLARE f text; orig text;
BEGIN
 orig:=pg_get_functiondef('wc.census_realm_windows(text)'::regprocedure);
 f:=replace(orig,'CREATE TEMP TABLE IF NOT EXISTS rw_new',
  'IF EXISTS(SELECT FROM wc.facets_ready WHERE edition=p_edition) THEN
     UPDATE wc.rolling_facet_release SET realm_skipped=true WHERE edition=p_edition AND NOT realm_skipped;
     RETURN 0;
   END IF;
   UPDATE wc.rolling_facet_release SET realm_skipped=false WHERE edition=p_edition AND realm_skipped;
   CREATE TEMP TABLE IF NOT EXISTS rw_new');
 IF orig=f THEN RAISE EXCEPTION 'realm function drift'; END IF;
 EXECUTE f;
 orig:=pg_get_functiondef('wc.home_activity_windows(text)'::regprocedure);
 f:=replace(orig,'GET DIAGNOSTICS pruned = ROW_COUNT;',
  'GET DIAGNOSTICS pruned = ROW_COUNT;
   IF EXISTS(SELECT FROM wc.facets_ready WHERE edition=p_edition) THEN RETURN pruned; END IF;');
 IF orig=f THEN RAISE EXCEPTION 'home function drift'; END IF;
 EXECUTE f;
END $change$;
