-- Guild discovery is independent of census sightings. Install once; every importer
-- writing character profiles or official rosters then registers guilds atomically.
BEGIN;
CREATE TABLE IF NOT EXISTS marketlens_import.armory_guild_catalog (
 source_game text NOT NULL, region text NOT NULL, realm_key text NOT NULL,
 name_key text NOT NULL, faction text NOT NULL, realm_name text NOT NULL,
 guild_name text NOT NULL, authoritative boolean NOT NULL DEFAULT false,
 updated_at timestamptz NOT NULL DEFAULT now(),
 PRIMARY KEY(source_game,region,realm_key,name_key,faction)
);
CREATE OR REPLACE FUNCTION marketlens_import.register_armory_guild() RETURNS trigger
LANGUAGE plpgsql SET search_path=marketlens_import,public AS $$
DECLARE r text; n text; f text; rk text; auth boolean;
BEGIN
 IF NEW.source_game='forever' THEN RETURN NEW; END IF;
 auth := TG_TABLE_NAME='character_armory_profiles';
 IF auth THEN
   r := coalesce(NEW.profile_json #>> '{guild,realm,name}', NEW.realm_name);
   n := NEW.profile_json #>> '{guild,name}';
   f := NEW.faction;
   rk := regexp_replace(lower(coalesce(NEW.profile_json #>> '{guild,realm,slug}',NEW.realm_slug)), '[^[:alnum:]]','','g');
 ELSE
   rk := NEW.realm_key; n := NEW.name_key; f := NEW.faction;
   SELECT coalesce(m #>> '{character,realm,name}',m #>> '{character,realm,slug}') INTO r
   FROM jsonb_array_elements(NEW.members) m
   WHERE regexp_replace(lower(m #>> '{character,realm,slug}'),'[^[:alnum:]]','','g')=rk LIMIT 1;
 END IF;
 IF coalesce(r,'')='' OR coalesce(n,'')='' OR coalesce(rk,'')='' OR f NOT IN ('Alliance','Horde') THEN RETURN NEW; END IF;
 INSERT INTO armory_guild_catalog(source_game,region,realm_key,name_key,faction,realm_name,guild_name,authoritative)
 VALUES(NEW.source_game,NEW.region,rk,lower(n),f,r,n,auth)
 ON CONFLICT(source_game,region,realm_key,name_key,faction) DO UPDATE SET
 realm_name=CASE WHEN excluded.authoritative THEN excluded.realm_name ELSE armory_guild_catalog.realm_name END,
 guild_name=CASE WHEN excluded.authoritative THEN excluded.guild_name ELSE armory_guild_catalog.guild_name END,
 authoritative=armory_guild_catalog.authoritative OR excluded.authoritative, updated_at=now();
 RETURN NEW;
END $$;
DROP TRIGGER IF EXISTS register_armory_guild ON marketlens_import.character_armory_profiles;
CREATE TRIGGER register_armory_guild AFTER INSERT OR UPDATE OF profile_json ON marketlens_import.character_armory_profiles
 FOR EACH ROW EXECUTE FUNCTION marketlens_import.register_armory_guild();
DROP TRIGGER IF EXISTS register_armory_guild ON marketlens_import.blizzard_guild_rosters;
CREATE TRIGGER register_armory_guild AFTER INSERT OR UPDATE OF members ON marketlens_import.blizzard_guild_rosters
 FOR EACH ROW EXECUTE FUNCTION marketlens_import.register_armory_guild();
GRANT SELECT ON marketlens_import.armory_guild_catalog TO wowcensus;

-- Backfill existing imports without rewriting character profiles or census data.
UPDATE marketlens_import.blizzard_guild_rosters SET members=members WHERE source_game<>'forever';
INSERT INTO marketlens_import.armory_guild_catalog
 (source_game,region,realm_key,name_key,faction,realm_name,guild_name,authoritative)
SELECT DISTINCT ON (source_game,region,rk,lower(n),faction)
 source_game,region,rk,lower(n),faction,r,n,true FROM (
 SELECT p.*, coalesce(profile_json #>> '{guild,realm,name}',realm_name) r,
 profile_json #>> '{guild,name}' n,
 regexp_replace(lower(coalesce(profile_json #>> '{guild,realm,slug}',realm_slug)),'[^[:alnum:]]','','g') rk
 FROM marketlens_import.character_armory_profiles p
) p WHERE coalesce(n,'')<>'' AND coalesce(r,'')<>'' AND coalesce(rk,'')<>''
 AND faction IN ('Alliance','Horde')
ORDER BY source_game,region,rk,lower(n),faction,fetched_at DESC
ON CONFLICT(source_game,region,realm_key,name_key,faction) DO UPDATE SET
 realm_name=excluded.realm_name,guild_name=excluded.guild_name,authoritative=true,updated_at=now();

-- Reuse the Armory worker's durable refresh/purge queue for future imports.
CREATE OR REPLACE FUNCTION marketlens_import.queue_armory_guild_page() RETURNS trigger
LANGUAGE plpgsql SET search_path=marketlens_import,public AS $$
DECLARE edition text; prefix text; game text; pid text;
BEGIN
 edition := CASE NEW.source_game WHEN 'classic' THEN 'classic-era'
 WHEN 'classic-progression' THEN 'tbc-anniversary' ELSE NEW.source_game END;
 prefix := CASE NEW.source_game WHEN 'classic-progression' THEN 'tbc'
 WHEN 'mop-classic' THEN 'mop' ELSE NEW.source_game END;
 game := 'realm:'||NEW.region||':'||edition||':'||NEW.realm_name||'-'||NEW.faction;
 pid := (100000000000 + (('x'||substr(encode(sha256(convert_to(NEW.source_game||E'\n'||game||E'\n'||NEW.guild_name,'UTF8')),'hex'),1,13))::bit(52)::bigint % 900000000000))::text;
 INSERT INTO hourly_armory_cache(path) VALUES ('/'||prefix||'/guilds/'||pid||'/'),('/'||prefix||'/guilds')
 ON CONFLICT(path) DO UPDATE SET queued_at=excluded.queued_at;
 RETURN NEW;
END $$;
DROP TRIGGER IF EXISTS queue_armory_guild_page ON marketlens_import.armory_guild_catalog;
CREATE TRIGGER queue_armory_guild_page AFTER INSERT OR UPDATE ON marketlens_import.armory_guild_catalog
 FOR EACH ROW EXECUTE FUNCTION marketlens_import.queue_armory_guild_page();
COMMIT;
