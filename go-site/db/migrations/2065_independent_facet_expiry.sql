-- Realm deadlines move with game observations. The homepage clock moving
-- between two expiry ticks must not reactivate a legacy realm calculation.
CREATE VIEW wc.facet_base_ready AS
 SELECT r.edition FROM wc.rolling_ready r JOIN wc.rolling_facet_release f USING(edition)
 WHERE r.published AND f.published
 AND (SELECT count(*) FROM pg_trigger WHERE tgfoid='wc.facet_capture()'::regprocedure AND tgenabled IN ('O','A'))=8;
CREATE VIEW wc.realm_ready AS
 SELECT edition FROM wc.facet_base_ready r
 WHERE NOT EXISTS(SELECT FROM wc.rolling_realm_due d WHERE d.edition=r.edition);
CREATE VIEW wc.home_ready AS
 SELECT edition FROM wc.facet_base_ready r
 WHERE NOT EXISTS(SELECT FROM wc.rolling_home h WHERE h.edition=r.edition
 AND h.due<=floor(extract(epoch FROM statement_timestamp()))::bigint);
GRANT SELECT ON wc.realm_ready,wc.home_ready TO wc_worker,wc_maint;
-- Keep facets_ready as the joint certificate check for initial publication.
DO $change$
DECLARE fn regprocedure; orig text; f text;
BEGIN
 FOREACH fn IN ARRAY ARRAY['wc.read_realm(text)'::regprocedure,'wc.census_realm_windows(text)'::regprocedure,
                            'wc.read_home()'::regprocedure,'wc.home_activity_windows(text)'::regprocedure] LOOP
  orig:=pg_get_functiondef(fn);
  f:=replace(orig,'wc.facets_ready',CASE WHEN fn::text LIKE '%realm%' THEN 'wc.realm_ready' ELSE 'wc.home_ready' END);
  IF orig=f THEN RAISE EXCEPTION 'unexpected reader or calculation %',fn; END IF;
  EXECUTE f;
 END LOOP;
END $change$;
