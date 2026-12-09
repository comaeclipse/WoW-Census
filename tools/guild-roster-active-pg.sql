-- Active members of every stored Blizzard guild roster, for the guild directories (/<edition>/guilds).
-- A member is active when their Armory profile, a guild-activity login or a census sighting falls on or after
-- the cutoff (GUILD_ACTIVITY_START in GuildMembership.php). Retail holds ~7M roster members: checking them per page
-- render took ~7 minutes on live, so refresh_guild_roster_active_counts() counts them hourly
-- (/usr/local/bin/wowcensus-armory-spec-counts) and the directory reads the result. Idempotent; run on local and live.
SET search_path TO marketlens_import, public;

CREATE TABLE IF NOT EXISTS guild_roster_active_counts (
  source_game text NOT NULL,
  region text NOT NULL,
  realm_key text NOT NULL,
  name_key text NOT NULL,
  faction text NOT NULL,
  fetched_at timestamptz,
  members integer NOT NULL,
  PRIMARY KEY (source_game, region, realm_key, name_key, faction)
);

CREATE TABLE IF NOT EXISTS guild_roster_active_meta (
  source_game text PRIMARY KEY,
  cutoff timestamptz NOT NULL,
  calculated_at timestamptz NOT NULL
);

-- Armory profiles in each guild that logged in on or after the cutoff: the directory's count for guilds with no stored roster.
CREATE TABLE IF NOT EXISTS guild_profile_active_counts (
  source_game text NOT NULL,
  region text NOT NULL,
  realm_key text NOT NULL,
  name_key text NOT NULL,
  faction text NOT NULL,
  members integer NOT NULL,
  PRIMARY KEY (source_game, region, realm_key, name_key, faction)
);

CREATE OR REPLACE FUNCTION marketlens_import.refresh_guild_roster_active_counts(p_cutoff timestamptz) RETURNS void
LANGUAGE plpgsql SET search_path = marketlens_import, public AS $$
DECLARE
  cutoff_epoch bigint := extract(epoch FROM p_cutoff)::bigint;
BEGIN
  -- Every roster member, keyed like guild_roster_character_key() in GuildMembership.php.
  CREATE TEMP TABLE gra_members ON COMMIT DROP AS
  SELECT r.source_game, r.region, r.realm_key, r.name_key, r.faction, (m->'character'->>'id')::bigint character_id,
    lower(CASE WHEN r.source_game = 'forever'
      THEN btrim(COALESCE(m->'character'->>'name_search', COALESCE(m->'character'->>'name', '') || ' ' || COALESCE(m->'character'->>'surname', '')))
      ELSE COALESCE(m->'character'->>'name', '') END) member_name,
    CASE WHEN r.source_game = 'forever' THEN ''
      ELSE regexp_replace(lower(COALESCE(m->'character'->'realm'->>'slug', m->'character'->'realm'->>'name', '')), '[^[:alnum:]]', '', 'g') END member_realm
  FROM blizzard_guild_rosters r
  CROSS JOIN LATERAL jsonb_array_elements(CASE WHEN jsonb_typeof(r.members) = 'array' THEN r.members ELSE '[]'::jsonb END) m
  WHERE m->'character'->>'id' ~ '^[0-9]{1,18}$';
  DELETE FROM gra_members WHERE character_id = 0 OR member_name = '';
  ANALYZE gra_members;

  -- Each distinct member once, with what the Armory says.
  CREATE TEMP TABLE gra_people ON COMMIT DROP AS
  SELECT DISTINCT ON (g.source_game, g.region, g.character_id) g.source_game, g.region, g.character_id,
    (COALESCE(p.last_login_at, fp.last_login_at) >= p_cutoff OR v.last_login_at >= p_cutoff) AS active
  FROM gra_members g
  LEFT JOIN character_armory_profiles p ON g.source_game <> 'forever' AND p.source_game = g.source_game AND p.region = g.region AND p.character_id = g.character_id
  LEFT JOIN forever_armory_profiles fp ON g.source_game = 'forever' AND fp.region = g.region AND fp.character_id = g.character_id
  LEFT JOIN guild_roster_activity v ON v.source_game = g.source_game AND v.region = g.region AND v.character_id = g.character_id
  ORDER BY g.source_game, g.region, g.character_id;
  ANALYZE gra_people;

  -- The rest: a census sighting since the cutoff with the same name (and realm outside Forever) in the same region,
  -- under any name/realm the member is listed with (a member on several rosters can be listed differently).
  CREATE TEMP TABLE gra_sighted ON COMMIT DROP AS
  SELECT DISTINCT c.source_game, lower(c.name) member_name,
    CASE WHEN c.source_game = 'forever' THEN '' ELSE regexp_replace(lower(c.realm), '[^[:alnum:]]', '', 'g') END member_realm,
    collection_region_at(c.game, c.last_seen) region
  FROM characters c
  WHERE c.last_seen >= cutoff_epoch
    AND c.source_game IN (SELECT DISTINCT source_game FROM gra_people)
    AND (c.source_game, lower(c.name)) IN (SELECT m.source_game, m.member_name FROM gra_members m
      JOIN gra_people a ON a.source_game = m.source_game AND a.region = m.region AND a.character_id = m.character_id AND a.active IS NOT TRUE);
  ANALYZE gra_sighted;

  UPDATE gra_people g SET active = true
  FROM gra_members m JOIN gra_sighted s ON s.source_game = m.source_game AND s.member_name = m.member_name
    AND s.member_realm = m.member_realm AND s.region = m.region
  WHERE g.active IS NOT TRUE AND m.source_game = g.source_game AND m.region = g.region AND m.character_id = g.character_id;

  DELETE FROM guild_roster_active_counts;
  INSERT INTO guild_roster_active_counts (source_game, region, realm_key, name_key, faction, fetched_at, members)
  SELECT r.source_game, r.region, r.realm_key, r.name_key, r.faction, r.fetched_at, COALESCE(n.members, 0)
  FROM blizzard_guild_rosters r
  LEFT JOIN (
    SELECT g.source_game, g.region, g.realm_key, g.name_key, g.faction, count(DISTINCT g.character_id)::int members
    FROM gra_members g
    JOIN gra_people a ON a.source_game = g.source_game AND a.region = g.region AND a.character_id = g.character_id AND a.active
    GROUP BY 1, 2, 3, 4, 5
  ) n USING (source_game, region, realm_key, name_key, faction);

  DELETE FROM guild_profile_active_counts;
  INSERT INTO guild_profile_active_counts (source_game, region, realm_key, name_key, faction, members)
  SELECT source_game, COALESCE(region, ''),
    regexp_replace(lower(COALESCE(profile_json #>> '{guild,realm,slug}', realm_slug, '')), '[^[:alnum:]]', '', 'g'),
    lower(guild_name), COALESCE(faction, ''), count(*)
  FROM character_armory_profiles
  WHERE last_login_at >= p_cutoff AND COALESCE(guild_name, '') <> ''
  GROUP BY 1, 2, 3, 4, 5;

  DELETE FROM guild_roster_active_meta;
  INSERT INTO guild_roster_active_meta (source_game, cutoff, calculated_at)
  SELECT source_game, p_cutoff, now() FROM blizzard_guild_rosters
  UNION SELECT source_game, p_cutoff, now() FROM guild_profile_active_counts;
END $$;

GRANT SELECT ON guild_roster_active_counts, guild_roster_active_meta, guild_profile_active_counts TO PUBLIC;
