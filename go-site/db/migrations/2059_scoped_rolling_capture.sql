-- NULL is the existing all-edition mode. The pilot selects editions before
-- freezing its range. Never silently widen that range after capture starts.
ALTER TABLE wc.rolling_bootstrap ADD COLUMN capture_editions text[]
 CHECK (capture_editions IS NULL OR (cardinality(capture_editions)>0 AND array_position(capture_editions,NULL) IS NULL));
CREATE FUNCTION wc.rolling_accepts(ed text) RETURNS boolean
 LANGUAGE sql STABLE SECURITY DEFINER SET search_path=pg_catalog,wc AS $$
 SELECT EXISTS(SELECT FROM wc.rolling_bootstrap WHERE id AND
   (capture_editions IS NULL OR ed=ANY(capture_editions)))
$$;
REVOKE ALL ON FUNCTION wc.rolling_accepts(text) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION wc.rolling_accepts(text) TO wc_worker,wc_maint;

CREATE FUNCTION wc.guard_capture_editions() RETURNS trigger LANGUAGE plpgsql
 SET search_path=pg_catalog,wc AS $$
BEGIN
 IF TG_TABLE_NAME='rolling_bootstrap' THEN
  IF OLD.capture_editions IS DISTINCT FROM NEW.capture_editions AND
     (OLD.through_identity IS NOT NULL OR EXISTS(SELECT FROM wc.feed_consumer WHERE name='rolling_activity' AND enabled))
  THEN RAISE EXCEPTION 'capture scope frozen'; END IF;
 ELSIF NOT wc.rolling_accepts(NEW.edition) THEN
  RAISE EXCEPTION 'edition outside frozen capture';
 END IF;
 RETURN NEW;
END $$;
CREATE TRIGGER rolling_capture_scope BEFORE UPDATE OF capture_editions ON wc.rolling_bootstrap
 FOR EACH ROW EXECUTE FUNCTION wc.guard_capture_editions();
CREATE TRIGGER rolling_scoped_admission BEFORE INSERT OR UPDATE OF edition ON wc.rolling_edition_bootstrap
 FOR EACH ROW EXECUTE FUNCTION wc.guard_capture_editions();

-- Keep the deployed transition-table projections and grants. Refuse to
-- apply on schema drift. Filter BEFORE the source joins as well as generic
-- feed fanout. Global metadata gaps continue to fail closed.
DO $m$
DECLARE f text; before text;
BEGIN
 f:=pg_get_functiondef('wc.rolling_capture()'::regprocedure);
 before:=f;
 f:=replace(f,' changes:=concat_ws(', $add$
 IF TG_TABLE_NAME IN ('forever_armory_profiles','forever_armory_snapshots',
   'external_who_batches','external_classicplus_characters','external_tw_characters',
   'external_verified_characters','external_who_sightings') THEN
   IF NOT wc.rolling_accepts('forever') THEN RETURN NULL; END IF;
 ELSIF EXISTS(SELECT FROM wc.rolling_bootstrap WHERE id AND capture_editions IS NOT NULL) THEN
   projection:=replace(replace(projection,'FROM %s x','FROM %s'),'FROM %s', 'FROM (SELECT * FROM %s WHERE '||
     CASE WHEN TG_TABLE_NAME='character_identity' THEN 'edition' ELSE 'source_game' END||
     ' = ANY(ARRAY(SELECT unnest(capture_editions) FROM wc.rolling_bootstrap WHERE id))) x');
 END IF;
 changes:=concat_ws($add$);
 IF f=before THEN RAISE EXCEPTION 'capture projection drift'; END IF;
 EXECUTE f;
 f:=pg_get_functiondef('wc.facet_capture()'::regprocedure);
 before:=f;
 f:=replace(f,' ORDER BY 3,4 ON CONFLICT',' WHERE wc.rolling_accepts(edition) ORDER BY 3,4 ON CONFLICT');
 IF f=before THEN RAISE EXCEPTION 'facet capture drift'; END IF;
 EXECUTE f;
 f:=pg_get_functiondef('wc.feed_emit(text,text,text[])'::regprocedure);
 before:=f;
 f:=replace(f,'AND k IS NOT NULL','AND k IS NOT NULL AND (c.name<>''rolling_activity'' OR wc.rolling_accepts(p_edition))');
 IF f=before THEN RAISE EXCEPTION 'feed routing drift'; END IF;
 EXECUTE f;
END $m$;
