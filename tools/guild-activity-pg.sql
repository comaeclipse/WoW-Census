CREATE TABLE IF NOT EXISTS marketlens_import.guild_roster_activity (
  source_game text NOT NULL,
  region text NOT NULL,
  character_id bigint NOT NULL,
  last_login_at timestamptz NOT NULL,
  PRIMARY KEY (source_game, region, character_id)
);

CREATE INDEX CONCURRENTLY IF NOT EXISTS characters_guild_activity_lookup
  ON marketlens_import.characters (source_game, lower(name), last_seen DESC);
