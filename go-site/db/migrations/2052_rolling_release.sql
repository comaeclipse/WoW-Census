-- No default routes. Only the UTC seen summary has compatible facets.
-- A certificate attests to the reviewed source inventory (including retained
-- snapshots), independent reference comparison and reader deployment.
CREATE TABLE wc.rolling_release (
 edition text PRIMARY KEY CHECK(edition<>'' AND edition<>'*'),
 day int NOT NULL, through_identity bigint NOT NULL CHECK(through_identity>0),
 evidence_sha256 text NOT NULL CHECK(evidence_sha256 ~ '^[0-9a-f]{64}$'),
 coverage_ok boolean NOT NULL DEFAULT false, parity_ok boolean NOT NULL DEFAULT false,
 reader_ok boolean NOT NULL DEFAULT false, published boolean NOT NULL DEFAULT false,
 CHECK(NOT published OR (coverage_ok AND parity_ok AND reader_ok))
);
CREATE TABLE wc.rolling_catchup(edition text PRIMARY KEY);
-- Indirect changes cannot safely fan out to millions of rows in a writer.
-- Each transaction has its own ticket, including late commits. Never clear a
-- ticket until the affected keys are reconciled and revalidated.
CREATE TABLE wc.rolling_gap (
 edition text NOT NULL, source text NOT NULL, writer bigint NOT NULL DEFAULT txid_current(),
 created_at timestamptz NOT NULL DEFAULT clock_timestamp(),
 PRIMARY KEY(edition,source,writer)
);
-- Shadow only. Install before enabling the consumer and freezing its cursor.
-- Statement transition tables retain both sides of moves, even after DELETE.
-- Use fixed projections only. Never interpolate source data or trigger arguments.
CREATE OR REPLACE FUNCTION wc.rolling_capture() RETURNS trigger LANGUAGE plpgsql
 SECURITY DEFINER SET search_path=pg_catalog,wc AS $$
DECLARE projection text; q text; changes text;
BEGIN
 IF NOT EXISTS (SELECT FROM wc.feed_consumer WHERE name='rolling_activity' AND enabled)
 THEN RETURN NULL; END IF;
 CASE TG_TABLE_NAME
 WHEN 'character_identity' THEN
  projection:='SELECT edition,unnest(ARRAY[id,merged_into]) id FROM %s';
 WHEN 'legacy_identity' THEN
  projection:='SELECT source_game edition,id FROM %s';
 WHEN 'ingest_character_identity' THEN
  -- A new binding shadows a legacy owner. Deletion exposes it again.
  projection:='SELECT x.source_game edition,unnest(ARRAY[x.identity_id,l.id]) id
   FROM %s x LEFT JOIN wc.legacy_identity l USING(game,source_game,character_key)';
 WHEN 'characters','character_observations','character_location_observations' THEN
  projection:='SELECT x.source_game edition,coalesce(n.identity_id,l.id) id FROM %s x
   LEFT JOIN marketlens_import.ingest_character_identity n USING(game,source_game,character_key)
   LEFT JOIN wc.legacy_identity l USING(game,source_game,character_key)';
 WHEN 'character_armory_snapshots' THEN
  projection:='SELECT x.source_game edition,p.identity_id id FROM %s x
   LEFT JOIN marketlens_import.character_armory_profiles p USING(source_game,region,character_id)';
 WHEN 'forever_armory_snapshots' THEN
  projection:='SELECT ''forever'' edition,p.identity_id id FROM %s x
   LEFT JOIN marketlens_import.forever_armory_profiles p USING(region,character_id)';
 WHEN 'ingest_seller_history' THEN
  projection:='SELECT x.source_game edition,p.identity_id id FROM %s x
   LEFT JOIN marketlens_import.ingest_seller_observations p USING(source_game,game,owner,observed_at)';
 WHEN 'external_who_batches' THEN
  projection:='SELECT ''forever'' edition,p.identity_id id FROM %s x
   LEFT JOIN marketlens_import.external_who_sightings p USING(scope_id,batch_id)';
 WHEN 'forever_armory_profiles','external_classicplus_characters','external_tw_characters',
      'external_verified_characters','external_who_sightings' THEN
  projection:='SELECT ''forever'' edition,identity_id id FROM %s';
 WHEN 'character_armory_profiles','character_inspects','ingest_guild_member_observations',
      'ingest_seller_observations' THEN
  projection:='SELECT source_game edition,identity_id id FROM %s';
 ELSE RAISE EXCEPTION 'unknown rolling source %', TG_TABLE_NAME;
 END CASE;
 changes:=concat_ws(' UNION ALL ',
  CASE WHEN TG_OP<>'INSERT' THEN format(projection,'rolling_old') END,
  CASE WHEN TG_OP<>'DELETE' THEN format(projection,'rolling_new') END);
 -- A missing owner in a joined source is not a successful delivery.
 -- A review ticket also covers a mapping committed by a concurrent writer
 -- that is invisible to this statement. NULL merge targets and absent
 -- shadowed legacy rows are expected. Seven keyed sources already have binding_review.
 q:='WITH facts AS MATERIALIZED ('||changes||'), gaps AS (
    INSERT INTO wc.rolling_gap(edition,source)
    SELECT DISTINCT coalesce(edition,''*''),$1 FROM facts
    WHERE id IS NULL AND $1 IN (''characters'',''character_observations'',''character_location_observations'',
     ''character_armory_snapshots'',''forever_armory_snapshots'',''ingest_seller_history'',
     ''ingest_seller_observations'',''ingest_guild_member_observations'')
    ON CONFLICT DO NOTHING
  ) INSERT INTO wc.feed_pending AS f(consumer,kind,edition,key)
  SELECT DISTINCT ''rolling_activity'',''rolling_identity'',edition,id::text FROM facts
  WHERE id>0 ORDER BY 3,4 ON CONFLICT(consumer,kind,edition,key)
  DO UPDATE SET version=f.version+1,changed_at=now()';
 EXECUTE q USING TG_TABLE_NAME::text;
 RETURN NULL;
END $$;
REVOKE ALL ON FUNCTION wc.rolling_capture() FROM PUBLIC;

CREATE FUNCTION wc.rolling_indirect() RETURNS trigger LANGUAGE plpgsql
 SECURITY DEFINER SET search_path=pg_catalog,wc AS $$
DECLARE scope text;
BEGIN
 IF NOT EXISTS(SELECT FROM wc.feed_consumer WHERE name='rolling_activity' AND enabled)
 THEN RETURN NULL; END IF;
 IF TG_OP='TRUNCATE' OR TG_TABLE_NAME='collection_alias' THEN
  scope:='*';
 ELSIF TG_TABLE_NAME IN ('external_classicplus_sources','external_who_sources') THEN
  scope:='forever';
 ELSE
  IF TG_OP<>'INSERT' THEN
   INSERT INTO wc.rolling_gap(edition,source) SELECT DISTINCT coalesce(source_game,'*'),TG_TABLE_NAME FROM prior_rows
    ON CONFLICT DO NOTHING;
  END IF;
  IF TG_OP<>'DELETE' THEN
   INSERT INTO wc.rolling_gap(edition,source) SELECT DISTINCT coalesce(source_game,'*'),TG_TABLE_NAME FROM next_rows
    ON CONFLICT DO NOTHING;
  END IF;
  RETURN NULL;
 END IF;
 IF TG_OP='INSERT' THEN IF NOT EXISTS(SELECT FROM next_rows) THEN RETURN NULL; END IF;
 ELSIF TG_OP='DELETE' THEN IF NOT EXISTS(SELECT FROM prior_rows) THEN RETURN NULL; END IF;
 ELSIF TG_OP='UPDATE' THEN IF NOT EXISTS(SELECT FROM next_rows) THEN RETURN NULL; END IF;
 END IF;
 INSERT INTO wc.rolling_gap(edition,source) VALUES(scope,TG_TABLE_NAME) ON CONFLICT DO NOTHING;
 RETURN NULL;
END $$;
REVOKE ALL ON FUNCTION wc.rolling_indirect() FROM PUBLIC;
DO $$ DECLARE t regclass; BEGIN
 FOREACH t IN ARRAY ARRAY['wc.collection_alias','marketlens_import.datasets',
   'marketlens_import.census_collection_realms','marketlens_import.external_classicplus_sources',
   'marketlens_import.external_who_sources']::regclass[] LOOP
  EXECUTE format('CREATE TRIGGER rolling_meta_i AFTER INSERT ON %s REFERENCING NEW TABLE AS next_rows FOR EACH STATEMENT EXECUTE FUNCTION wc.rolling_indirect()',t);
  EXECUTE format('CREATE TRIGGER rolling_meta_u AFTER UPDATE ON %s REFERENCING OLD TABLE AS prior_rows NEW TABLE AS next_rows FOR EACH STATEMENT EXECUTE FUNCTION wc.rolling_indirect()',t);
  EXECUTE format('CREATE TRIGGER rolling_meta_d AFTER DELETE ON %s REFERENCING OLD TABLE AS prior_rows FOR EACH STATEMENT EXECUTE FUNCTION wc.rolling_indirect()',t);
 END LOOP;
 FOR t IN SELECT DISTINCT tgrelid::regclass FROM pg_trigger WHERE tgfoid IN
 ('wc.rolling_indirect()'::regprocedure,'wc.rolling_capture()'::regprocedure) LOOP
  EXECUTE format('CREATE TRIGGER rolling_truncate AFTER TRUNCATE ON %s FOR EACH STATEMENT EXECUTE FUNCTION wc.rolling_indirect()',t);
 END LOOP;
END $$;

-- Edition high water can be certified separately while later IDs are being
-- walked. The operator must prove no pre-freeze key above this ID belongs
-- to the edition. Newer commits arrive via the durable consumer.
CREATE VIEW wc.rolling_ready AS
 SELECT r.edition,r.day,r.published FROM wc.rolling_release r
 JOIN wc.rolling_bootstrap b ON b.id AND b.through_identity>=r.through_identity
  AND b.after_identity>=r.through_identity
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
CREATE FUNCTION wc.read_seen(ed text) RETURNS TABLE(
 last_day int,n7 bigint,p7 bigint,n30 bigint,p30 bigint,nall bigint,pall bigint,
 span text,day int,n bigint) LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path=pg_catalog,wc AS $$
DECLARE anchor int;
BEGIN
 SELECT r.day INTO anchor FROM wc.rolling_ready r WHERE r.edition=ed AND r.published;
 IF NOT FOUND THEN
  RETURN QUERY SELECT s.last_day,s.n7,s.p7,s.n30,s.p30,s.nall,s.pall,c.span,c.day,c.n
   FROM wc.census_seen_spans s LEFT JOIN wc.census_seen_window c USING(edition) WHERE s.edition=ed ORDER BY c.span,c.day;
 ELSE
  RETURN QUERY SELECT anchor,t.n7,t.p7,t.n30,t.p30,t.nall,t.pall,c.span,c.day,c.n
   FROM wc.rolling_totals t LEFT JOIN LATERAL (
    SELECT h.span,h.day,sum(h.n)::bigint n FROM wc.rolling_cohort h WHERE h.scope=t.id
    AND (h.span<>'day' OR h.day BETWEEN anchor-29 AND anchor)
    GROUP BY h.span,h.day HAVING sum(h.n)>0
   ) c ON true WHERE t.edition=ed AND t.kind='edition' AND t.key=ed ORDER BY c.span,c.day;
 END IF;
END $$;
CREATE FUNCTION wc.run_seen(ed text) RETURNS bigint LANGUAGE plpgsql SECURITY DEFINER SET search_path=pg_catalog,wc AS $$
DECLARE n bigint;
BEGIN
 IF EXISTS(SELECT FROM wc.rolling_ready WHERE edition=ed AND published) THEN
  INSERT INTO wc.rolling_catchup VALUES(ed) ON CONFLICT DO NOTHING;
  RETURN 0;
 END IF;
 n:=wc.census_seen_windows(ed);
 DELETE FROM wc.rolling_catchup WHERE edition=ed;
 RETURN n;
END $$;
CREATE FUNCTION wc.route_changed() RETURNS trigger LANGUAGE plpgsql SECURITY DEFINER SET search_path=pg_catalog,wc AS $$
DECLARE ed text:=coalesce(NEW.edition,OLD.edition);
BEGIN
 IF TG_OP='UPDATE' AND OLD.edition<>NEW.edition THEN RAISE EXCEPTION 'immutable edition'; END IF;
 PERFORM wc.invalidate('page',ARRAY['skin:census3:'||ed,'censusjson:'||ed,'skin:home']);
 RETURN NULL;
END $$;
CREATE TRIGGER rolling_route_change AFTER INSERT OR UPDATE OR DELETE ON wc.rolling_release FOR EACH ROW EXECUTE FUNCTION wc.route_changed();
REVOKE ALL ON FUNCTION wc.read_seen(text),wc.run_seen(text),wc.route_changed() FROM PUBLIC;
GRANT EXECUTE ON FUNCTION wc.read_seen(text) TO wc_web,wc_worker,wc_maint;
GRANT EXECUTE ON FUNCTION wc.run_seen(text) TO wc_worker,wc_maint;
GRANT SELECT ON wc.rolling_ready,wc.rolling_catchup,wc.rolling_release,wc.rolling_gap TO wc_worker,wc_maint;
