-- Additive review metadata only. No character/profile/history tables are changed.
CREATE TABLE IF NOT EXISTS marketlens_import.character_cleanup_evidence (
  source_game text NOT NULL CHECK(source_game='forever'),
  region text NOT NULL CHECK(region IN ('us','eu','kr','tw')),
  realm_key text NOT NULL DEFAULT '',name_key text NOT NULL,name text NOT NULL,
  evidence jsonb NOT NULL DEFAULT '{}'::jsonb,
  updated_at timestamptz NOT NULL DEFAULT clock_timestamp(),
  PRIMARY KEY(source_game,region,realm_key,name_key)
);
ALTER TABLE marketlens_import.character_cleanup_evidence OWNER TO wowcensus;
CREATE INDEX IF NOT EXISTS character_cleanup_name ON marketlens_import.character_cleanup_evidence(region,lower(name));

CREATE OR REPLACE FUNCTION marketlens_import.character_cleanup_observe(
  e jsonb,observed_level integer,observed_id bigint,activity_at bigint,checked_at bigint)
RETURNS jsonb LANGUAGE sql IMMUTABLE PARALLEL SAFE AS $$
  WITH facts AS (
    SELECT coalesce(e,'{}'::jsonb) old,
      coalesce(checked_at,activity_at,0) observed_at,
      (SELECT coalesce(jsonb_agg(id ORDER BY id),'[]'::jsonb) FROM (
        SELECT DISTINCT v::bigint id FROM jsonb_array_elements_text(coalesce(e->'character_ids','[]'::jsonb)) v
        UNION SELECT observed_id WHERE observed_id IS NOT NULL
      ) ids) ids
  ) SELECT old || jsonb_build_object(
    'max_level',greatest(coalesce((old->>'max_level')::int,0),coalesce(observed_level,0)),
    'last_activity',greatest(coalesce((old->>'last_activity')::bigint,0),coalesce(activity_at,0)),
    'last_success',greatest(coalesce((old->>'last_success')::bigint,0),coalesce(checked_at,0)),
    'identity_verified',coalesce((old->>'identity_verified')::boolean,false) OR observed_at>0,
    'api_verified',coalesce((old->>'api_verified')::boolean,false) OR (coalesce(checked_at,0)>0 AND observed_id IS NOT NULL),
    'character_ids',ids,
    'level1_first',CASE WHEN observed_level=1 AND observed_at>0 THEN
      least(coalesce(nullif((old->>'level1_first')::bigint,0),observed_at),observed_at)
      ELSE coalesce((old->>'level1_first')::bigint,0) END,
    'level1_last',CASE WHEN observed_level=1 AND observed_at>0 THEN
      greatest(coalesce((old->>'level1_last')::bigint,0),observed_at)
      ELSE coalesce((old->>'level1_last')::bigint,0) END)
  FROM facts
$$;

CREATE OR REPLACE FUNCTION marketlens_import.character_cleanup_decision(e jsonb, as_of bigint)
RETURNS jsonb LANGUAGE sql IMMUTABLE PARALLEL SAFE AS $$
  WITH facts AS (
    SELECT coalesce((e->>'max_level')::int,0) max_level,
      coalesce((e->>'last_activity')::bigint,0) last_activity,
      coalesce((e->>'last_success')::bigint,0) last_success,
      coalesce((e->>'level1_first')::bigint,0) first_level1,
      coalesce((e->>'level1_last')::bigint,0) last_level1,
      coalesce((e->>'identity_verified')::boolean,false) verified,
      coalesce((e->>'api_verified')::boolean,false) api_verified,
      jsonb_array_length(coalesce(e->'character_ids','[]'::jsonb))>1 changed
  ), failures AS (
    SELECT count(DISTINCT t/86400) n,min(t) first_miss,max(t) last_miss
    FROM jsonb_array_elements_text(coalesce(e->'failures','[]'::jsonb)) v
    CROSS JOIN LATERAL (SELECT v::bigint t) x CROSS JOIN facts f
    WHERE t>greatest(f.last_success,f.last_activity) AND t<=as_of
  ), reasons AS (
    SELECT f.*,m.n,
      array_remove(ARRAY[
        CASE WHEN m.n>=3 AND m.last_miss-m.first_miss>=2592000 AND f.verified AND f.api_verified AND NOT f.changed THEN 'repeated_404' END,
        CASE WHEN f.max_level=1 AND f.last_level1-f.first_level1>=2592000
          AND f.last_activity>0 AND as_of-f.last_activity>=7776000 AND f.verified AND NOT f.changed THEN 'level_1' END
      ],NULL) eligible,
      array_remove(ARRAY[
        CASE WHEN m.n>0 OR coalesce((e->>'legacy_miss_at')::bigint,0)>greatest(f.last_success,f.last_activity)
          OR (coalesce((e->>'legacy_404')::boolean,false) AND f.last_success=0) THEN 'repeated_404' END,
        CASE WHEN f.max_level=1 THEN 'level_1' END
      ],NULL) watch,
      array_remove(ARRAY[CASE WHEN f.changed THEN 'identity_changed' END,
        CASE WHEN NOT f.verified THEN 'identity_unverified' END],NULL) holds
    FROM facts f CROSS JOIN failures m
  ) SELECT jsonb_build_object('state',CASE WHEN cardinality(eligible)>0 THEN 'eligible'
      WHEN cardinality(watch)>0 THEN 'watch' ELSE 'clear' END,
    'reasons',to_jsonb(eligible),'watch_reasons',to_jsonb(watch),'holds',to_jsonb(holds),
    'confirmations_404',n,'max_level',max_level,'last_activity',last_activity,'policy','forever-cleanup-v1')
  FROM reasons
$$;

CREATE OR REPLACE VIEW marketlens_import.character_cleanup_review AS
SELECT e.source_game,e.region,e.realm_key,e.name_key,e.name,x.evidence,e.updated_at,
  marketlens_import.character_cleanup_decision(x.evidence,floor(extract(epoch FROM now()))::bigint) decision
FROM marketlens_import.character_cleanup_evidence e
LEFT JOIN marketlens_import.forever_armory_profiles p ON p.region=e.region AND lower(p.full_name)=lower(e.name)
LEFT JOIN LATERAL (
  SELECT max((s.profile_json->>'level')::integer) highest_level
  FROM marketlens_import.forever_armory_snapshots s
  WHERE s.region=e.region AND s.character_id=coalesce(p.character_id,(e.evidence#>>'{character_ids,0}')::bigint)
    AND coalesce((e.evidence->>'max_level')::integer,0)<=1
) h ON true
CROSS JOIN LATERAL (SELECT marketlens_import.character_cleanup_observe(e.evidence,greatest(p.level,h.highest_level),p.character_id,
  floor(extract(epoch FROM p.last_login_at))::bigint,floor(extract(epoch FROM p.fetched_at))::bigint) evidence) x;
ALTER VIEW marketlens_import.character_cleanup_review OWNER TO wowcensus;

-- Keep existing watch records current even when another importer writes profiles
-- or new census sightings. No extra local copy of census/history is required.
-- Rows are written only when the merged evidence changes (migration 3023).
CREATE OR REPLACE FUNCTION marketlens_import.character_cleanup_profile_observation()
RETURNS trigger LANGUAGE plpgsql SET search_path TO marketlens_import,public AS $$
DECLARE login bigint := floor(extract(epoch FROM NEW.last_login_at))::bigint;
        checked bigint := floor(extract(epoch FROM NEW.fetched_at))::bigint;
BEGIN
  UPDATE character_cleanup_evidence
     SET evidence=character_cleanup_observe(evidence,NEW.level,NEW.character_id,login,checked),
         updated_at=clock_timestamp()
   WHERE region=NEW.region AND lower(name)=lower(NEW.full_name)
     AND evidence IS DISTINCT FROM character_cleanup_observe(evidence,NEW.level,NEW.character_id,login,checked);
  RETURN NEW;
END $$;
DROP TRIGGER IF EXISTS character_cleanup_profile_observation ON marketlens_import.forever_armory_profiles;
CREATE TRIGGER character_cleanup_profile_observation AFTER INSERT OR UPDATE ON marketlens_import.forever_armory_profiles
FOR EACH ROW EXECUTE FUNCTION marketlens_import.character_cleanup_profile_observation();

CREATE OR REPLACE FUNCTION marketlens_import.character_cleanup_census_observation()
RETURNS trigger LANGUAGE plpgsql SET search_path TO marketlens_import,public AS $$
BEGIN
  IF NEW.source_game<>'forever' THEN
    RETURN NEW;
  END IF;
  IF TG_OP='UPDATE' AND NEW.level IS NOT DISTINCT FROM OLD.level
      AND NEW.last_seen IS NOT DISTINCT FROM OLD.last_seen THEN
    RETURN NEW;
  END IF;
  UPDATE character_cleanup_evidence
     SET evidence=character_cleanup_observe(evidence,NEW.level::integer,NULL::bigint,NEW.last_seen::bigint,NULL::bigint),
         updated_at=clock_timestamp()
   WHERE region=collection_region_at(NEW.game,NEW.last_seen) AND lower(name)=lower(NEW.name)
     AND evidence IS DISTINCT FROM
         character_cleanup_observe(evidence,NEW.level::integer,NULL::bigint,NEW.last_seen::bigint,NULL::bigint);
  RETURN NEW;
END $$;
DO $$ BEGIN
  IF to_regprocedure('marketlens_import.collection_region_at(text,bigint)') IS NOT NULL
      AND EXISTS(SELECT 1 FROM information_schema.columns WHERE table_schema='marketlens_import'
        AND table_name='characters' AND column_name='level') THEN
    DROP TRIGGER IF EXISTS character_cleanup_census_observation ON marketlens_import.characters;
    CREATE TRIGGER character_cleanup_census_observation AFTER INSERT OR UPDATE OF level,last_seen ON marketlens_import.characters
      FOR EACH ROW EXECUTE FUNCTION marketlens_import.character_cleanup_census_observation();
  END IF;
END $$;
