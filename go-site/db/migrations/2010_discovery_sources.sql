CREATE TABLE IF NOT EXISTS marketlens_import.blizzard_character_discoveries (
 source text NOT NULL,region text NOT NULL,realm_key text NOT NULL,name_key text NOT NULL,character_id bigint,
 feed text NOT NULL,evidence text NOT NULL,discovered_at timestamptz NOT NULL DEFAULT now(),PRIMARY KEY(source,region,realm_key,name_key));
CREATE TABLE IF NOT EXISTS marketlens_import.raiderio_character_discoveries (
 region text NOT NULL,realm_key text NOT NULL,name_key text NOT NULL,raiderio_id bigint NOT NULL,season text NOT NULL,
 discovered_at timestamptz NOT NULL DEFAULT now(),PRIMARY KEY(region,realm_key,name_key));
CREATE TABLE IF NOT EXISTS marketlens_import.raiderio_discovery_cursor(region text PRIMARY KEY,season text NOT NULL,next_page integer NOT NULL);
CREATE TABLE IF NOT EXISTS marketlens_import.blizzard_discovery_guild_checks (
 source text NOT NULL,region text NOT NULL,realm text NOT NULL,slug text NOT NULL,status integer NOT NULL,
 checked_at timestamptz NOT NULL,PRIMARY KEY(source,region,realm,slug));
CREATE TABLE IF NOT EXISTS marketlens_import.blizzard_guild_rosters (
 source_game text NOT NULL,region text NOT NULL,realm_key text NOT NULL,name_key text NOT NULL,faction text NOT NULL,
 members jsonb NOT NULL,fetched_at timestamptz NOT NULL DEFAULT now(),PRIMARY KEY(source_game,region,realm_key,name_key,faction));
CREATE TABLE marketlens_import.ingest_discovery_guild_queue (
 source text NOT NULL,region text NOT NULL,realm text NOT NULL,slug text NOT NULL,due_at timestamptz NOT NULL DEFAULT '-infinity',
 PRIMARY KEY(source,region,realm,slug));
CREATE INDEX ingest_discovery_guild_due ON marketlens_import.ingest_discovery_guild_queue(source,region,due_at,realm,slug);
CREATE INDEX IF NOT EXISTS ingest_armory_discovery_name ON marketlens_import.character_armory_profiles(source_game,region,lower(name),realm_slug);
CREATE INDEX IF NOT EXISTS ingest_miss_discovery_name ON marketlens_import.character_armory_misses(source_game,region,lower(realm),lower(name));
ALTER TABLE marketlens_import.blizzard_character_discoveries ADD COLUMN IF NOT EXISTS identity_id bigint;
ALTER TABLE marketlens_import.raiderio_character_discoveries ADD COLUMN IF NOT EXISTS identity_id bigint;
GRANT SELECT,INSERT,UPDATE,DELETE ON marketlens_import.blizzard_character_discoveries,marketlens_import.raiderio_character_discoveries,
 marketlens_import.raiderio_discovery_cursor,marketlens_import.blizzard_discovery_guild_checks,marketlens_import.blizzard_guild_rosters,
 marketlens_import.ingest_discovery_guild_queue TO wc_ingest,wc_maint;
GRANT SELECT ON marketlens_import.blizzard_character_discoveries,marketlens_import.raiderio_character_discoveries,
 marketlens_import.blizzard_guild_rosters TO wc_worker;
