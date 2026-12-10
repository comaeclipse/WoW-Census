-- Indexes for the slowest repeated Armory page queries (pg_stat_statements, 2026-12-10).
-- Built CONCURRENTLY: reads and writes continue while they build. Run outside a transaction.
--
-- Aggregate cut (Data.php: newest ARMORY_AGGREGATE_LIMIT logins per edition):
--   SELECT last_login_at FROM character_armory_profiles WHERE source_game=? ORDER BY last_login_at DESC NULLS LAST OFFSET n LIMIT 1
--   SELECT last_login_at FROM forever_armory_profiles ORDER BY last_login_at DESC NULLS LAST OFFSET n LIMIT 1
-- Guild roster (GuildMembership.php): profiles of one guild by source, region, guild name, faction and home realm.

SET lock_timeout = '10s';
CREATE INDEX CONCURRENTLY IF NOT EXISTS character_armory_profiles_last_login
  ON marketlens_import.character_armory_profiles (source_game, last_login_at DESC NULLS LAST);
CREATE INDEX CONCURRENTLY IF NOT EXISTS forever_armory_profiles_last_login
  ON marketlens_import.forever_armory_profiles (last_login_at DESC NULLS LAST);
CREATE INDEX CONCURRENTLY IF NOT EXISTS character_armory_profiles_guild
  ON marketlens_import.character_armory_profiles (source_game, region, guild_name, faction,
     (regexp_replace(lower(guild_realm_slug), '[^[:alnum:]]', '', 'g')))
  WHERE guild_name IS NOT NULL;
-- Exact copy of pop_samples_pkey (game, t).
DROP INDEX CONCURRENTLY IF EXISTS marketlens_import.idx_pop_game;
