-- Legacy Forever cleanup evidence (tools/character-cleanup-pg.sql) is only
-- read by the PC character tools, but its triggers rewrote the evidence row on
-- every profile or census write, even when nothing changed: replaying current
-- data changed 3 of 19,389 profile rows and 46 of 15,432 census rows.
--
-- Write only when the merged evidence differs. The comparison sits in the
-- WHERE clause, so a concurrently updated row is re-evaluated on its newest
-- version. Census updates that leave level and last_seen unchanged return at
-- once. Only functions change, so no table lock is taken.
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
