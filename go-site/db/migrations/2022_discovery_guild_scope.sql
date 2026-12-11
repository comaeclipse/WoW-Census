CREATE INDEX IF NOT EXISTS ingest_forever_guild_scope
 ON marketlens_import.forever_armory_profiles(region,guild_slug,ruleset_name) WHERE guild_slug<>'';
ALTER TABLE marketlens_import.blizzard_guild_rosters ADD COLUMN IF NOT EXISTS identity_id bigint,
 ADD COLUMN IF NOT EXISTS ruleset text,ADD COLUMN IF NOT EXISTS guild_name text,
 ADD COLUMN IF NOT EXISTS realm_name text,ADD COLUMN IF NOT EXISTS guild_slug text;
CREATE INDEX IF NOT EXISTS ingest_blizzard_guild_identity ON marketlens_import.blizzard_guild_rosters(source_game,identity_id);
