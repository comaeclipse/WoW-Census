-- Native Go writers already supply bindings. Older writers and historical
-- corrections can leave them NULL. Never call the live name allocator from
-- a trigger on those rows: it can move a current name during replay.
CREATE OR REPLACE FUNCTION wc.legacy_armory_row() RETURNS trigger
LANGUAGE plpgsql SECURITY DEFINER SET search_path=pg_catalog,wc AS $$
BEGIN
 IF NEW.identity_id IS NULL AND NEW.source_game<>'forever' AND NEW.character_id>0 THEN
  SELECT wc.character_survivor(i.id) INTO NEW.identity_id FROM wc.character_identity i
   WHERE (i.edition,i.region,i.armory_id)=(NEW.source_game,NEW.region,NEW.character_id);
 END IF;
 IF NEW.identity_id IS NOT NULL AND current_setting('wc.armory_seed',true) IS DISTINCT FROM 'on' THEN
  PERFORM wc.feed_emit('armory_profile',NEW.source_game,ARRAY[NEW.identity_id::text]);
 END IF;
 RETURN NEW;
END $$;

-- An absent binding goes to 2049 after the write. Legacy-only lookups can
-- bypass native overrides, aliases, event conflicts and observation dates.
CREATE OR REPLACE FUNCTION wc.legacy_inspect_row() RETURNS trigger
LANGUAGE plpgsql SECURITY DEFINER SET search_path=pg_catalog,wc AS $$
BEGIN
 IF NEW.identity_id IS NOT NULL AND current_setting('wc.armory_seed',true) IS DISTINCT FROM 'on' THEN
  PERFORM wc.feed_emit('inspect',NEW.source_game,ARRAY[NEW.identity_id::text]);
 END IF;
 RETURN NEW;
END $$;

-- New cross-source evidence can unblock precisely one quarantined peer.
-- This only queues a recheck. The consumer re-reads the full evidence.
CREATE FUNCTION wc.binding_peer() RETURNS trigger
LANGUAGE plpgsql SECURITY DEFINER SET search_path=pg_catalog,wc AS $$
BEGIN
 IF TG_TABLE_NAME='external_verified_characters' THEN
  UPDATE wc.binding_review SET reason='pending',queued_at=clock_timestamp()
   WHERE src='forever_armory_profiles' AND k=ARRAY[NEW.region,NEW.blizzard_character_id::text]
     AND reason<>'pending';
 ELSE
  UPDATE wc.binding_review SET reason='pending',queued_at=clock_timestamp()
   WHERE src='external_verified_characters' AND k=ARRAY[NEW.region,NEW.full_name]
     AND reason<>'pending';
 END IF;
 RETURN NULL;
END $$;
REVOKE ALL ON FUNCTION wc.binding_peer() FROM PUBLIC;
CREATE TRIGGER binding_verified_peer AFTER INSERT OR UPDATE OF identity_id,blizzard_character_id,name,region,class,race,faction,last_login_at
 ON marketlens_import.external_verified_characters FOR EACH ROW WHEN (NEW.identity_id IS NOT NULL)
 EXECUTE FUNCTION wc.binding_peer();
CREATE TRIGGER binding_profile_peer AFTER INSERT OR UPDATE OF identity_id,character_id,full_name,region,class_name,race_name,faction,last_login_at
 ON marketlens_import.forever_armory_profiles FOR EACH ROW WHEN (NEW.identity_id IS NOT NULL)
 EXECUTE FUNCTION wc.binding_peer();
