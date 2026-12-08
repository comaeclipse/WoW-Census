-- Armory characters the census has never seen become census characters, so every census page (realm list,
-- race and class pages, guild rosters, the seen-recently banner, the homepage) counts /who sightings and
-- Blizzard Armory profiles together, each character once.
--
-- armory_census_add(max_check) takes up to max_check Armory profiles not checked before (newest login first),
-- and for each one without a census row of the same edition, region, realm and name (character_key, in the
-- region collection_region_at() gives the row; a region-less row counts as the same character) adds a row:
--   game        the edition's region bucket for that realm and faction ("realm:us:retail:Stormrage-Alliance"),
--               an existing one when there is one, else a new one (listed in armory_census_games and datasets);
--   race, class, level and guild from the Armory; first_seen = last_seen = the Armory's last login.
-- Census rows already there are left to tools/reconcile-armory-characters-pg.py (newer guild, level, login).
-- armory_census_checked remembers every profile looked at, so later runs only see new profiles.
-- The characters triggers put the new rows in census_dirty; the next data refresh publishes them. Batches stay
-- below build-census-cache.php's CENSUS_INCREMENTAL_MAX so those builds stay incremental (no full rebuild).
--
-- WoW: Forever (forever_armory_profiles) is matched by region and full name; see the end of the function.
-- Idempotent; run on local and live. /usr/local/bin/wowcensus-armory-spec-counts runs it hourly.
SET search_path TO marketlens_import, public;

CREATE TABLE IF NOT EXISTS armory_census_checked (
  source_game text NOT NULL,
  region text NOT NULL,
  character_id bigint NOT NULL,
  added boolean NOT NULL,
  checked_at timestamptz NOT NULL,
  PRIMARY KEY (source_game, region, character_id)
);

-- Buckets this step created. collection_aliases() leaves them out when it resolves old region-less buckets,
-- so adding them never changes the aliases (which would force a full census build).
CREATE TABLE IF NOT EXISTS armory_census_games (game text PRIMARY KEY);

CREATE OR REPLACE FUNCTION marketlens_import.armory_census_add(max_check integer)
RETURNS TABLE (source_game text, checked bigint, added bigint)
LANGUAGE plpgsql SET search_path = marketlens_import, public AS $$
BEGIN
  -- Imports and reconciles write characters under this lock.
  PERFORM pg_advisory_xact_lock(hashtext('marketlens-import'));

  CREATE TEMP TABLE aca_prof ON COMMIT DROP AS
  SELECT p.source_game, p.region, p.character_id, p.name, p.realm_name, p.faction, p.race_name, p.class_name, p.level,
    CASE p.class_id WHEN 1 THEN 'WARRIOR' WHEN 2 THEN 'PALADIN' WHEN 3 THEN 'HUNTER' WHEN 4 THEN 'ROGUE' WHEN 5 THEN 'PRIEST'
      WHEN 6 THEN 'DEATHKNIGHT' WHEN 7 THEN 'SHAMAN' WHEN 8 THEN 'MAGE' WHEN 9 THEN 'WARLOCK' WHEN 10 THEN 'MONK'
      WHEN 11 THEN 'DRUID' WHEN 12 THEN 'DEMONHUNTER' WHEN 13 THEN 'EVOKER' END class_file,
    NULLIF(TRIM(COALESCE(p.guild_name, '')), '') guild, p.profile_json->'guild'->'realm'->>'name' grealm,
    EXTRACT(EPOCH FROM COALESCE(p.last_login_at, p.fetched_at))::bigint t,
    lower(regexp_replace(p.realm_name, '[[:space:]''-]', '', 'g')) slug,
    p.source_game || ':' || lower(regexp_replace(p.realm_name, '[[:space:]''-]', '', 'g')) || ':' || lower(p.name) ckey
  FROM character_armory_profiles p
  WHERE p.source_game IN ('retail', 'mop-classic', 'classic-progression', 'classic', 'sod', 'hardcore')
    AND NOT EXISTS (SELECT 1 FROM armory_census_checked k
      WHERE k.source_game = p.source_game AND k.region = p.region AND k.character_id = p.character_id)
  ORDER BY p.last_login_at DESC NULLS LAST, p.region, p.character_id
  LIMIT max_check;
  ANALYZE aca_prof;

  -- Census identities of those editions: character key and region.
  CREATE TEMP TABLE aca_known ON COMMIT DROP AS
  SELECT DISTINCT c.source_game, c.character_key, collection_region_at(c.game, c.last_seen) region
  FROM characters c
  WHERE c.source_game IN (SELECT DISTINCT x.source_game FROM aca_prof x)
    AND c.character_key IN (SELECT x.ckey FROM aca_prof x);
  ANALYZE aca_known;

  -- One profile per character (a name reused after a delete keeps the newest login); usable ones only.
  CREATE TEMP TABLE aca_new ON COMMIT DROP AS
  SELECT DISTINCT ON (p.source_game, p.region, p.ckey) p.*
  FROM aca_prof p
  WHERE p.faction IN ('Alliance', 'Horde') AND p.class_file IS NOT NULL AND COALESCE(p.race_name, '') <> ''
    AND COALESCE(p.name, '') <> '' AND p.slug <> '' AND p.t > 0
    AND NOT EXISTS (SELECT 1 FROM aca_known k WHERE k.source_game = p.source_game AND k.character_key = p.ckey
      AND (k.region = p.region OR k.region IS NULL))
  ORDER BY p.source_game, p.region, p.ckey, p.t DESC;

  -- The edition's region bucket for the realm and faction: an existing one (its realm spelling), else a new one.
  CREATE TEMP TABLE aca_bucket ON COMMIT DROP AS
  SELECT DISTINCT ON (n.source_game, n.region, n.slug, n.faction) n.source_game, n.region, n.slug, n.faction,
    COALESCE(b.game, 'realm:' || n.region || ':' || f.tag || ':' || n.realm_name || '-' || n.faction) game,
    COALESCE(b.realm, n.realm_name) realm
  FROM (SELECT DISTINCT x.source_game, x.region, x.slug, x.faction, x.realm_name FROM aca_new x) n
  JOIN (VALUES ('retail', 'retail'), ('mop-classic', 'mop-classic'), ('classic-progression', 'tbc-anniversary'),
               ('classic', 'classic-era'), ('sod', 'sod'), ('hardcore', 'hardcore')) f(source_game, tag) USING (source_game)
  LEFT JOIN (SELECT d.source_game, d.game, split_part(d.game, ':', 2) region,
               regexp_replace(regexp_replace(d.game, '^realm:[a-z]{2}:[^:]+:', ''), '-(Alliance|Horde|Neutral)$', '') realm,
               substring(d.game from '-(Alliance|Horde)$') faction
             FROM datasets d WHERE d.game ~ '^realm:(us|eu|kr|tw|cn):[^:]+:') b
    ON b.source_game = n.source_game AND b.region = n.region AND b.faction = n.faction
   AND lower(regexp_replace(b.realm, '[[:space:]''-]', '', 'g')) = n.slug
  ORDER BY n.source_game, n.region, n.slug, n.faction, b.game NULLS LAST, n.realm_name;

  INSERT INTO armory_census_games (game)
  SELECT b.game FROM aca_bucket b WHERE NOT EXISTS (SELECT 1 FROM datasets d WHERE d.game = b.game)
  ON CONFLICT DO NOTHING;
  INSERT INTO datasets (game, source_game, updated_at)
  SELECT DISTINCT b.game, b.source_game, to_char(now() AT TIME ZONE 'UTC', 'YYYY-MM-DD"T"HH24:MI:SS"Z"')
  FROM aca_bucket b WHERE NOT EXISTS (SELECT 1 FROM datasets d WHERE d.game = b.game);

  CREATE TEMP TABLE aca_added ON COMMIT DROP AS
  WITH ins AS (
    INSERT INTO characters (game, source_game, character_key, full_name, name, realm, guild, level, race, class, class_file,
                            zone, first_seen, last_seen, seen_count)
    SELECT b.game, n.source_game, n.ckey, n.name || '-' || b.realm, n.name, b.realm,
      CASE WHEN n.guild IS NULL THEN NULL
           WHEN n.grealm IS NULL OR lower(regexp_replace(n.grealm, '[[:space:]''-]', '', 'g')) = n.slug THEN n.guild
           ELSE n.guild || '-' || n.grealm END,
      n.level, n.race_name, n.class_name, n.class_file, NULL, n.t, n.t, 1
    FROM aca_new n JOIN aca_bucket b USING (source_game, region, slug, faction)
    ON CONFLICT DO NOTHING
    RETURNING characters.source_game, characters.character_key, characters.game)
  SELECT DISTINCT ins.source_game, ins.character_key, b.region FROM ins JOIN aca_bucket b ON b.game = ins.game AND b.source_game = ins.source_game;
  CREATE INDEX ON aca_added (source_game, character_key, region);
  ANALYZE aca_added;

  INSERT INTO armory_census_checked (source_game, region, character_id, added, checked_at)
  SELECT p.source_game, p.region, p.character_id,
    EXISTS (SELECT 1 FROM aca_added a WHERE a.source_game = p.source_game AND a.character_key = p.ckey AND a.region = p.region), now()
  FROM aca_prof p
  ON CONFLICT DO NOTHING;

  RETURN QUERY SELECT p.source_game, count(*), count(*) FILTER (WHERE EXISTS (SELECT 1 FROM aca_added a
      WHERE a.source_game = p.source_game AND a.character_key = p.ckey AND a.region = p.region))
    FROM aca_prof p GROUP BY 1 ORDER BY 1;

  -- WoW: Forever. A character is one full name ("Name Surname") per region; its census rows sit in hidden
  -- collector realms the Armory does not name. An Armory-only character goes into one bucket per region,
  -- ruleset and faction, "CAMWOW US0 Realm 0 PvE" (forever_realm_display() labels it), so it counts in its
  -- region and ruleset group (US PvE, EU PvP, ...) on every Forever page.
  CREATE TEMP TABLE afo_prof ON COMMIT DROP AS
  SELECT p.region, p.character_id, NULLIF(TRIM(p.full_name), '') full_name, p.faction, p.race_name, p.class_name, p.level,
    CASE p.class_id WHEN 1 THEN 'WARRIOR' WHEN 2 THEN 'PALADIN' WHEN 3 THEN 'HUNTER' WHEN 4 THEN 'ROGUE' WHEN 5 THEN 'PRIEST'
      WHEN 7 THEN 'SHAMAN' WHEN 8 THEN 'MAGE' WHEN 9 THEN 'WARLOCK' WHEN 11 THEN 'DRUID' END class_file,
    NULLIF(TRIM(COALESCE(p.guild_name, '')), '') guild,
    CASE p.ruleset_name WHEN 'Normal' THEN 'PvE' WHEN 'PvP' THEN 'PvP' WHEN 'Roleplay' THEN 'RP' WHEN 'Roleplay PvP' THEN 'RP PvP' END rtype,
    EXTRACT(EPOCH FROM COALESCE(p.last_login_at, p.fetched_at))::bigint t,
    lower(TRIM(p.full_name)) lname
  FROM forever_armory_profiles p
  WHERE p.region IN ('us', 'eu', 'kr', 'tw')
    AND NOT EXISTS (SELECT 1 FROM armory_census_checked k
      WHERE k.source_game = 'forever' AND k.region = p.region AND k.character_id = p.character_id)
  ORDER BY p.last_login_at DESC NULLS LAST, p.region, p.character_id
  LIMIT max_check;
  ANALYZE afo_prof;

  CREATE TEMP TABLE afo_known ON COMMIT DROP AS
  SELECT DISTINCT lower(c.name) lname, collection_region_at(c.game, c.last_seen) region
  FROM characters c
  WHERE c.source_game = 'forever' AND lower(c.name) IN (SELECT x.lname FROM afo_prof x WHERE x.lname IS NOT NULL);
  ANALYZE afo_known;

  CREATE TEMP TABLE afo_new ON COMMIT DROP AS
  SELECT DISTINCT ON (p.region, p.lname) p.*,
    'CAMWOW ' || upper(p.region) || '0 Realm 0 ' || p.rtype realm,
    'realm:' || p.region || ':forever:CAMWOW ' || upper(p.region) || '0 Realm 0 ' || p.rtype || '-' || p.faction game,
    'forever:camwow' || p.region || '0realm0' || lower(replace(p.rtype, ' ', '')) || ':' || p.lname ckey
  FROM afo_prof p
  WHERE p.full_name IS NOT NULL AND p.faction IN ('Alliance', 'Horde') AND p.class_file IS NOT NULL
    AND p.rtype IS NOT NULL AND COALESCE(p.race_name, '') <> '' AND p.t > 0
    AND NOT EXISTS (SELECT 1 FROM afo_known k WHERE k.lname = p.lname AND (k.region = p.region OR k.region IS NULL))
  ORDER BY p.region, p.lname, p.t DESC;

  INSERT INTO armory_census_games (game)
  SELECT DISTINCT n.game FROM afo_new n WHERE NOT EXISTS (SELECT 1 FROM datasets d WHERE d.game = n.game)
  ON CONFLICT DO NOTHING;
  INSERT INTO datasets (game, source_game, updated_at)
  SELECT DISTINCT n.game, 'forever', to_char(now() AT TIME ZONE 'UTC', 'YYYY-MM-DD"T"HH24:MI:SS"Z"')
  FROM afo_new n WHERE NOT EXISTS (SELECT 1 FROM datasets d WHERE d.game = n.game);

  CREATE TEMP TABLE afo_added ON COMMIT DROP AS
  WITH ins AS (
    INSERT INTO characters (game, source_game, character_key, full_name, name, realm, guild, level, race, class, class_file,
                            zone, first_seen, last_seen, seen_count)
    SELECT n.game, 'forever', n.ckey, n.full_name || '-' || n.realm, n.full_name, n.realm, n.guild, n.level,
      n.race_name, n.class_name, n.class_file, NULL, n.t, n.t, 1
    FROM afo_new n
    ON CONFLICT DO NOTHING
    RETURNING characters.character_key)
  SELECT DISTINCT ins.character_key FROM ins;
  CREATE INDEX ON afo_added (character_key);
  ANALYZE afo_added;

  INSERT INTO armory_census_checked (source_game, region, character_id, added, checked_at)
  SELECT 'forever', p.region, p.character_id, EXISTS (SELECT 1 FROM afo_new n JOIN afo_added a ON a.character_key = n.ckey
      WHERE n.region = p.region AND n.character_id = p.character_id), now()
  FROM afo_prof p
  ON CONFLICT DO NOTHING;

  RETURN QUERY SELECT 'forever'::text, (SELECT count(*) FROM afo_prof),
    (SELECT count(*) FROM afo_new n JOIN afo_added a ON a.character_key = n.ckey);
END $$;

GRANT SELECT ON armory_census_games, armory_census_checked TO PUBLIC;
