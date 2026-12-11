-- Forward-only corrections. Source identity moves and deletes must invalidate
-- the previous owner even if the current row no longer exists when consumed.
CREATE FUNCTION marketlens_import.ingest_previous_identity_feed() RETURNS trigger
LANGUAGE plpgsql AS $$
DECLARE edition text; kind text;
BEGIN
 IF TG_OP='UPDATE' AND OLD.identity_id IS NOT DISTINCT FROM NEW.identity_id THEN RETURN NEW; END IF;
  CASE TG_ARGV[0]
  WHEN 'source_game' THEN edition:=OLD.source_game;
  WHEN 'source' THEN edition:=OLD.source;
  ELSE edition:=TG_ARGV[0];
 END CASE;
 FOREACH kind IN ARRAY TG_ARGV[1:] LOOP
  IF OLD.identity_id IS NOT NULL THEN
   PERFORM wc.feed_emit(kind,edition,ARRAY[OLD.identity_id::text]);
  END IF;
  IF TG_OP='UPDATE' AND NEW.identity_id IS NOT NULL THEN
   PERFORM wc.feed_emit(kind,edition,ARRAY[NEW.identity_id::text]);
  END IF;
 END LOOP;
 RETURN NULL;
END $$;
CREATE TRIGGER ingest_previous_identity_update AFTER UPDATE OF identity_id ON marketlens_import.character_armory_profiles
 FOR EACH ROW WHEN (OLD.identity_id IS DISTINCT FROM NEW.identity_id)
 EXECUTE FUNCTION marketlens_import.ingest_previous_identity_feed('source_game','character','armory_profile','inspect','profession');
CREATE TRIGGER ingest_deleted_identity AFTER DELETE ON marketlens_import.character_armory_profiles
 FOR EACH ROW EXECUTE FUNCTION marketlens_import.ingest_previous_identity_feed('source_game','character','armory_profile','inspect','profession');
CREATE TRIGGER ingest_previous_identity_update AFTER UPDATE OF identity_id ON marketlens_import.forever_armory_profiles
 FOR EACH ROW WHEN (OLD.identity_id IS DISTINCT FROM NEW.identity_id)
 EXECUTE FUNCTION marketlens_import.ingest_previous_identity_feed('forever','character','armory_profile','inspect','profession');
CREATE TRIGGER ingest_deleted_identity AFTER DELETE ON marketlens_import.forever_armory_profiles
 FOR EACH ROW EXECUTE FUNCTION marketlens_import.ingest_previous_identity_feed('forever','character','armory_profile','inspect','profession');
CREATE TRIGGER ingest_previous_identity_update AFTER UPDATE OF identity_id ON marketlens_import.character_inspects
 FOR EACH ROW WHEN (OLD.identity_id IS DISTINCT FROM NEW.identity_id)
 EXECUTE FUNCTION marketlens_import.ingest_previous_identity_feed('source_game','inspect');
CREATE TRIGGER ingest_deleted_identity AFTER DELETE ON marketlens_import.character_inspects
 FOR EACH ROW EXECUTE FUNCTION marketlens_import.ingest_previous_identity_feed('source_game','inspect');
CREATE TRIGGER ingest_previous_identity_update AFTER UPDATE OF identity_id ON marketlens_import.blizzard_guild_rosters
 FOR EACH ROW WHEN (OLD.identity_id IS DISTINCT FROM NEW.identity_id)
 EXECUTE FUNCTION marketlens_import.ingest_previous_identity_feed('source_game','guild');
CREATE TRIGGER ingest_deleted_identity AFTER DELETE ON marketlens_import.blizzard_guild_rosters
 FOR EACH ROW EXECUTE FUNCTION marketlens_import.ingest_previous_identity_feed('source_game','guild');
CREATE TRIGGER ingest_previous_identity_update AFTER UPDATE OF identity_id ON marketlens_import.blizzard_character_discoveries
 FOR EACH ROW WHEN (OLD.identity_id IS DISTINCT FROM NEW.identity_id)
 EXECUTE FUNCTION marketlens_import.ingest_previous_identity_feed('source','character');
CREATE TRIGGER ingest_deleted_identity AFTER DELETE ON marketlens_import.blizzard_character_discoveries
 FOR EACH ROW EXECUTE FUNCTION marketlens_import.ingest_previous_identity_feed('source','character');
CREATE TRIGGER ingest_previous_identity_update AFTER UPDATE OF identity_id ON marketlens_import.raiderio_character_discoveries
 FOR EACH ROW WHEN (OLD.identity_id IS DISTINCT FROM NEW.identity_id)
 EXECUTE FUNCTION marketlens_import.ingest_previous_identity_feed('retail','character');
CREATE TRIGGER ingest_deleted_identity AFTER DELETE ON marketlens_import.raiderio_character_discoveries
 FOR EACH ROW EXECUTE FUNCTION marketlens_import.ingest_previous_identity_feed('retail','character');
CREATE TRIGGER ingest_previous_identity_update AFTER UPDATE OF identity_id ON marketlens_import.external_verified_characters
 FOR EACH ROW WHEN (OLD.identity_id IS DISTINCT FROM NEW.identity_id)
 EXECUTE FUNCTION marketlens_import.ingest_previous_identity_feed('forever','character');
CREATE TRIGGER ingest_deleted_identity AFTER DELETE ON marketlens_import.external_verified_characters
 FOR EACH ROW EXECUTE FUNCTION marketlens_import.ingest_previous_identity_feed('forever','character');
CREATE TRIGGER ingest_previous_identity_update AFTER UPDATE OF identity_id ON marketlens_import.external_who_sightings
 FOR EACH ROW WHEN (OLD.identity_id IS DISTINCT FROM NEW.identity_id)
 EXECUTE FUNCTION marketlens_import.ingest_previous_identity_feed('forever','character');
CREATE TRIGGER ingest_deleted_identity AFTER DELETE ON marketlens_import.external_who_sightings
 FOR EACH ROW EXECUTE FUNCTION marketlens_import.ingest_previous_identity_feed('forever','character');
CREATE TRIGGER ingest_previous_identity_update AFTER UPDATE OF identity_id ON marketlens_import.external_classicplus_characters
 FOR EACH ROW WHEN (OLD.identity_id IS DISTINCT FROM NEW.identity_id)
 EXECUTE FUNCTION marketlens_import.ingest_previous_identity_feed('forever','character');
CREATE TRIGGER ingest_deleted_identity AFTER DELETE ON marketlens_import.external_classicplus_characters
 FOR EACH ROW EXECUTE FUNCTION marketlens_import.ingest_previous_identity_feed('forever','character');
CREATE TRIGGER ingest_previous_identity_update AFTER UPDATE OF identity_id ON marketlens_import.external_tw_characters
 FOR EACH ROW WHEN (OLD.identity_id IS DISTINCT FROM NEW.identity_id)
 EXECUTE FUNCTION marketlens_import.ingest_previous_identity_feed('forever','character');
CREATE TRIGGER ingest_deleted_identity AFTER DELETE ON marketlens_import.external_tw_characters
 FOR EACH ROW EXECUTE FUNCTION marketlens_import.ingest_previous_identity_feed('forever','character');
CREATE TRIGGER ingest_previous_identity_update AFTER UPDATE OF identity_id ON marketlens_import.ingest_character_identity
 FOR EACH ROW WHEN (OLD.identity_id IS DISTINCT FROM NEW.identity_id)
 EXECUTE FUNCTION marketlens_import.ingest_previous_identity_feed('source_game','character');
CREATE TRIGGER ingest_deleted_identity AFTER DELETE ON marketlens_import.ingest_character_identity
 FOR EACH ROW EXECUTE FUNCTION marketlens_import.ingest_previous_identity_feed('source_game','character');

-- 2019 already types profile.active_spec. The specialization endpoint is also
-- authoritative; profile responses that omit active_spec must preserve it.
ALTER TABLE marketlens_import.character_armory_profiles ADD COLUMN IF NOT EXISTS active_spec_id integer;
CREATE OR REPLACE FUNCTION marketlens_import.armory_profile_typed_trg() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
 IF NEW.profile_json IS NOT NULL THEN
  NEW.guild_realm_name:=NEW.profile_json #>> '{guild,realm,name}';
  NEW.guild_realm_slug:=NEW.profile_json #>> '{guild,realm,slug}';
  NEW.guild_href:=NEW.profile_json #>> '{guild,key,href}';
  IF NEW.profile_json ? 'active_spec' THEN
   NEW.active_spec_id:=CASE WHEN NEW.profile_json #>> '{active_spec,id}' ~ '^[0-9]{1,9}$'
    THEN (NEW.profile_json #>> '{active_spec,id}')::integer END;
  END IF;
  IF TG_ARGV[0]='drop' AND (TG_OP='UPDATE' OR NOT EXISTS(
   SELECT 1 FROM marketlens_import.character_armory_profiles p
   WHERE (p.source_game,p.region,p.character_id)=(NEW.source_game,NEW.region,NEW.character_id))) THEN
   NEW.profile_json:=NULL;
  END IF;
 END IF;
 RETURN NEW;
END $$;
-- The shared feed accepts kind strings; this is the ingest-owned contract
-- registration, not an enabled serving subscription or a new worker.
CREATE TABLE marketlens_import.ingest_feed_kinds(
 kind text PRIMARY KEY, edition text NOT NULL, key_scope text NOT NULL);
INSERT INTO marketlens_import.ingest_feed_kinds VALUES('dungeon_catalog','forever','catalog or guide scope; never a file hash');
GRANT SELECT ON marketlens_import.ingest_feed_kinds TO wc_ingest,wc_worker,wc_web,wc_maint;
