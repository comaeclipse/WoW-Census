-- Publish the completed snapshot, independently of earlier source invalidations.
-- Only the stable routes with a known model may be sent to the edge.
CREATE FUNCTION wc.census_cache_root(ed text) RETURNS text
LANGUAGE sql IMMUTABLE PARALLEL SAFE AS $$
  SELECT '/'||CASE ed WHEN 'classic-progression' THEN 'tbc' WHEN 'classic-beta' THEN 'forever-beta'
        WHEN 'mop-classic' THEN 'mop' WHEN 'classic' THEN ed WHEN 'forever' THEN ed
        WHEN 'sod' THEN ed WHEN 'hardcore' THEN ed WHEN 'retail' THEN ed END||'/';
$$;

CREATE FUNCTION wc.publish_census_cache() RETURNS trigger
LANGUAGE plpgsql SECURITY DEFINER SET search_path=pg_catalog,wc AS $$
DECLARE
  kind text; ed text; root text; k text; paths text[]; keys text[];
BEGIN
  IF TG_TABLE_NAME='home_activity_stats' THEN
    IF TG_OP='UPDATE' AND NEW.tracked IS NOT DISTINCT FROM OLD.tracked
       AND NEW.seen_7d=OLD.seen_7d AND NEW.prior_7d=OLD.prior_7d
       AND NEW.daily=OLD.daily AND NEW.last_observed=OLD.last_observed THEN RETURN NULL; END IF;
    keys:=ARRAY['skin:home']; paths:=ARRAY['/'];
  ELSE
    kind:=split_part(NEW.key,':',1);
    ed:=split_part(NEW.key,':',2);
    IF kind NOT IN ('census','realms','combos','guilds') OR NEW.key<>kind||':'||ed THEN RETURN NULL; END IF;
    root:=wc.census_cache_root(ed);
    IF root IS NULL THEN RETURN NULL; END IF;
    IF TG_OP='UPDATE' AND (NEW.body-'Stamp')=(OLD.body-'Stamp') THEN RETURN NULL; END IF;
    k:='skin:'||CASE kind WHEN 'census' THEN 'census3' WHEN 'realms' THEN 'realms2'
                      WHEN 'guilds' THEN 'guildsindex' ELSE 'combos' END||':'||ed;
    keys:=ARRAY[k];
    paths:=ARRAY[root||CASE WHEN kind='census' THEN '' ELSE kind END];
    IF kind='census' THEN
      keys:=keys||ARRAY['censusjson:'||ed,'skin:geography:'||ed];
      paths:=paths||ARRAY[root||'census.json',root||'geography'];
    ELSIF kind='realms' THEN
      -- Include removed as well as added and changed realm detail pages.
      WITH prev AS (SELECT v->>'path' p,v FROM jsonb_array_elements(
         CASE WHEN TG_OP='UPDATE' AND jsonb_typeof(OLD.body->'Rows')='array' THEN OLD.body->'Rows' ELSE '[]' END) v),
      cur AS (SELECT v->>'path' p,v FROM jsonb_array_elements(
         CASE WHEN jsonb_typeof(NEW.body->'Rows')='array' THEN NEW.body->'Rows' ELSE '[]' END) v)
      SELECT paths||ARRAY(SELECT DISTINCT p FROM prev FULL JOIN cur USING(p)
          WHERE prev.v IS DISTINCT FROM cur.v AND p LIKE root||'realms/%'
          AND p ~ '^/[a-z-]+/realms/[a-z]+/([a-zA-Z0-9_-]|%[89A-Fa-f][0-9A-Fa-f])+$') INTO paths;
    END IF;
  END IF;
  PERFORM wc.invalidate('census_publish',keys);
  INSERT INTO marketlens_import.hourly_armory_cache AS q(path,queued_at)
    SELECT DISTINCT p,statement_timestamp() FROM unnest(paths) p ORDER BY p
    ON CONFLICT(path) DO UPDATE SET queued_at=greatest(q.queued_at+interval '1 microsecond',excluded.queued_at);
  RETURN NULL;
END $$;
REVOKE ALL ON FUNCTION wc.publish_census_cache() FROM PUBLIC;
CREATE TRIGGER publish_census_cache AFTER INSERT OR UPDATE OF body ON wc.serve_page
FOR EACH ROW EXECUTE FUNCTION wc.publish_census_cache();
CREATE TRIGGER publish_home_cache AFTER INSERT OR UPDATE OR DELETE ON wc.home_activity_stats
FOR EACH ROW EXECUTE FUNCTION wc.publish_census_cache();

-- Direct readers have no stored page. One event per edition per changed
-- statement, including removal of the last zone or sample.
CREATE FUNCTION wc.publish_census_direct() RETURNS trigger
LANGUAGE plpgsql SECURITY DEFINER SET search_path=pg_catalog,wc AS $$
DECLARE ed text; root text;
BEGIN
  FOR ed IN SELECT DISTINCT edition FROM changed ORDER BY edition LOOP
    root:=wc.census_cache_root(ed);
    IF root IS NULL THEN CONTINUE; END IF;
    PERFORM wc.invalidate('census_publish',ARRAY['censusjson:'||ed,'skin:geography:'||ed]);
    INSERT INTO marketlens_import.hourly_armory_cache AS q(path,queued_at)
      VALUES(root||'census.json',statement_timestamp()),(root||'geography',statement_timestamp())
      ON CONFLICT(path) DO UPDATE SET queued_at=greatest(q.queued_at+interval '1 microsecond',excluded.queued_at);
  END LOOP;
  RETURN NULL;
END $$;
REVOKE ALL ON FUNCTION wc.publish_census_direct() FROM PUBLIC;

DO $$
DECLARE rel text; op text;
BEGIN
  FOREACH rel IN ARRAY ARRAY['serve_zone','serve_pop_game'] LOOP
    FOREACH op IN ARRAY ARRAY['insert','update','delete'] LOOP
      EXECUTE format('CREATE TRIGGER publish_census_%s AFTER %s ON wc.%I
          REFERENCING %s TABLE AS changed FOR EACH STATEMENT EXECUTE FUNCTION wc.publish_census_direct()',
          op,op,rel,CASE WHEN op='delete' THEN 'OLD' ELSE 'NEW' END);
    END LOOP;
  END LOOP;
END $$;
