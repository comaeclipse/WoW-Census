-- Trim the raw Blizzard JSON that is still stored in full but read for only a few keys (2026-12-09: ~5.5 GB on live).
--
--   character_armory_profiles.profile_json  (~3.2 GB)  kept: guild.name, guild.realm.{name,slug}, guild.key.href,
--       active_spec.id - the keys GuildMembership.php, ArmoryCharacters.php, the guild catalog trigger,
--       armory-census-add, armory-spec-counts, guild-roster-active and discover-blizzard-characters.py read.
--   forever_armory_profiles.profile_json    (~1.1 GB)  nothing reads it; trimmed like the Forever snapshots with
--       forever_armory_slim_profile() (level, last_login_timestamp, active_title.display_string).
--   forever_armory_talents.talent_json      (~1.3 GB)  each row's spell tooltip moves to forever_talent_tooltips
--       (typed, ~36k distinct tooltips for 3.4M rows; the damage numbers vary per character) and talent_json
--       becomes NULL. The talent id/name/rank and spell id were already typed columns.
--
-- Writers are unchanged: BEFORE INSERT OR UPDATE triggers trim each row as it arrives. The two profile
-- tables keep a slim JSON (not typed columns) because their writers upsert with
-- `profile_json = excluded.profile_json`, so the kept keys have to travel in that column.
--
-- Idempotent. Run with psql -f as a superuser (autocommit): the backfills commit per batch and can be
-- stopped and re-run. Then VACUUM FULL the three tables to give the space back to the disk (each takes an
-- exclusive lock for a minute or two).

SET search_path = marketlens_import, public;
SET lock_timeout = '30s';
\set ON_ERROR_STOP on

DO $$ BEGIN
  IF to_regproc('marketlens_import.forever_armory_slim_profile') IS NULL THEN
    RAISE EXCEPTION 'forever_armory_slim_profile() missing: create it from tools/forever-armory-typed-pg.sql first';
  END IF;
END $$;

-- ---------------------------------------------------------------- character_armory_profiles

CREATE OR REPLACE FUNCTION marketlens_import.armory_slim_profile(p jsonb) RETURNS jsonb
LANGUAGE sql IMMUTABLE AS $$
  SELECT CASE WHEN p IS NULL OR jsonb_typeof(p) <> 'object' THEN p ELSE jsonb_strip_nulls(jsonb_build_object(
    'guild', CASE WHEN jsonb_typeof(p -> 'guild') = 'object' THEN jsonb_strip_nulls(jsonb_build_object(
      'name', p #> '{guild,name}',
      'realm', CASE WHEN jsonb_typeof(p #> '{guild,realm}') = 'object'
        THEN jsonb_strip_nulls(jsonb_build_object('name', p #> '{guild,realm,name}', 'slug', p #> '{guild,realm,slug}')) END,
      'key', CASE WHEN p #> '{guild,key,href}' IS NOT NULL THEN jsonb_build_object('href', p #> '{guild,key,href}') END)) END,
    'active_spec', CASE WHEN p #> '{active_spec,id}' IS NOT NULL THEN jsonb_build_object('id', p #> '{active_spec,id}') END)) END
$$;

CREATE OR REPLACE FUNCTION marketlens_import.character_armory_profile_slim_trg() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
  NEW.profile_json := marketlens_import.armory_slim_profile(NEW.profile_json);
  RETURN NEW;
END $$;

BEGIN;
DROP TRIGGER IF EXISTS character_armory_profile_slim ON marketlens_import.character_armory_profiles;
CREATE TRIGGER character_armory_profile_slim BEFORE INSERT OR UPDATE OF profile_json ON marketlens_import.character_armory_profiles
  FOR EACH ROW EXECUTE FUNCTION marketlens_import.character_armory_profile_slim_trg();
COMMIT;

-- ---------------------------------------------------------------- forever_armory_profiles

CREATE OR REPLACE FUNCTION marketlens_import.forever_armory_profile_slim_trg() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
  NEW.profile_json := marketlens_import.forever_armory_slim_profile(NEW.profile_json);
  RETURN NEW;
END $$;

BEGIN;
DROP TRIGGER IF EXISTS forever_armory_profile_slim ON marketlens_import.forever_armory_profiles;
CREATE TRIGGER forever_armory_profile_slim BEFORE INSERT OR UPDATE OF profile_json ON marketlens_import.forever_armory_profiles
  FOR EACH ROW EXECUTE FUNCTION marketlens_import.forever_armory_profile_slim_trg();
COMMIT;

-- ---------------------------------------------------------------- forever_armory_talents

CREATE TABLE IF NOT EXISTS marketlens_import.forever_talent_tooltips (
  tooltip_id serial PRIMARY KEY,
  tooltip_key text NOT NULL UNIQUE,
  spell_id integer, spell_name text, cast_time text, power_cost text, cooldown text, range text, description text);

ALTER TABLE marketlens_import.forever_armory_talents ADD COLUMN IF NOT EXISTS tooltip_id integer;
ALTER TABLE marketlens_import.forever_armory_talents ALTER COLUMN talent_json DROP NOT NULL;

-- A tooltip's identity: every field the character page can show, so equal tooltips share one row.
CREATE OR REPLACE FUNCTION marketlens_import.forever_talent_tooltip_key(t jsonb) RETURNS text
LANGUAGE sql IMMUTABLE AS $$
  SELECT md5(concat_ws(E'\x1f', t #>> '{spell,id}', t #>> '{spell,name}', t ->> 'cast_time', t ->> 'power_cost',
    t ->> 'cooldown', t ->> 'range', t ->> 'description'))
$$;

CREATE OR REPLACE FUNCTION marketlens_import.forever_talent_tooltip_id(t jsonb) RETURNS integer
LANGUAGE plpgsql AS $$
DECLARE k text; id integer;
BEGIN
  IF t IS NULL OR jsonb_typeof(t) <> 'object' THEN RETURN NULL; END IF;
  k := marketlens_import.forever_talent_tooltip_key(t);
  SELECT tooltip_id INTO id FROM marketlens_import.forever_talent_tooltips WHERE tooltip_key = k;
  IF id IS NULL THEN
    INSERT INTO marketlens_import.forever_talent_tooltips (tooltip_key, spell_id, spell_name, cast_time, power_cost, cooldown, range, description)
    VALUES (k, NULLIF(t #>> '{spell,id}', '')::integer, t #>> '{spell,name}', t ->> 'cast_time', t ->> 'power_cost',
      t ->> 'cooldown', t ->> 'range', t ->> 'description')
    ON CONFLICT (tooltip_key) DO NOTHING RETURNING tooltip_id INTO id;
    IF id IS NULL THEN SELECT tooltip_id INTO id FROM marketlens_import.forever_talent_tooltips WHERE tooltip_key = k; END IF;
  END IF;
  RETURN id;
END $$;

CREATE OR REPLACE FUNCTION marketlens_import.forever_armory_talent_slim_trg() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
  IF NEW.talent_json IS NOT NULL THEN
    NEW.talent_id := coalesce(NEW.talent_id, NULLIF(NEW.talent_json #>> '{talent,id}', '')::integer);
    NEW.talent_name := coalesce(NEW.talent_name, NEW.talent_json #>> '{talent,name}');
    NEW.talent_rank := coalesce(NEW.talent_rank, NULLIF(NEW.talent_json ->> 'talent_rank', '')::integer);
    NEW.spell_id := coalesce(NEW.spell_id, NULLIF(NEW.talent_json #>> '{spell_tooltip,spell,id}', '')::integer);
    NEW.tooltip_id := marketlens_import.forever_talent_tooltip_id(NEW.talent_json -> 'spell_tooltip');
    NEW.talent_json := NULL;
  END IF;
  RETURN NEW;
END $$;

BEGIN;
DROP TRIGGER IF EXISTS forever_armory_talent_slim ON marketlens_import.forever_armory_talents;
CREATE TRIGGER forever_armory_talent_slim BEFORE INSERT OR UPDATE OF talent_json ON marketlens_import.forever_armory_talents
  FOR EACH ROW EXECUTE FUNCTION marketlens_import.forever_armory_talent_slim_trg();
COMMIT;

-- Live's site role must own new objects (created as postgres they break its reads).
DO $$ BEGIN
  IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'wowcensus') THEN
    ALTER TABLE marketlens_import.forever_talent_tooltips OWNER TO wowcensus;
  END IF;
END $$;

-- ---------------------------------------------------------------- backfills (per batch, re-runnable)

-- Every distinct tooltip first, in one pass, so the row backfill below only looks ids up.
INSERT INTO marketlens_import.forever_talent_tooltips (tooltip_key, spell_id, spell_name, cast_time, power_cost, cooldown, range, description)
SELECT DISTINCT ON (k) k, NULLIF(t #>> '{spell,id}', '')::integer, t #>> '{spell,name}', t ->> 'cast_time', t ->> 'power_cost',
  t ->> 'cooldown', t ->> 'range', t ->> 'description'
FROM (SELECT talent_json -> 'spell_tooltip' t FROM marketlens_import.forever_armory_talents
      WHERE talent_json IS NOT NULL AND jsonb_typeof(talent_json -> 'spell_tooltip') = 'object') x,
  LATERAL marketlens_import.forever_talent_tooltip_key(x.t) k
ORDER BY k
ON CONFLICT (tooltip_key) DO NOTHING;
ANALYZE marketlens_import.forever_talent_tooltips;

-- The backfills set the trimmed values directly with triggers off (replica role): the row triggers would
-- do the same work one call at a time, and the AFTER triggers have nothing new to see.
SET session_replication_role = replica;

-- Keyset batches along each primary key: ids are sparse (up to ~270M), so fixed id ranges would be mostly empty.
DO $$
DECLARE k_rg text := ''; k_id bigint := -1; n_rg text; n_id bigint; n bigint := 0; done bigint;
BEGIN
  LOOP
    n_rg := NULL; n_id := NULL;
    SELECT region, character_id INTO n_rg, n_id FROM marketlens_import.forever_armory_talents
      WHERE (region, character_id) > (k_rg, k_id) ORDER BY region, character_id OFFSET 60000 LIMIT 1;
    UPDATE marketlens_import.forever_armory_talents t SET
      talent_id = coalesce(t.talent_id, NULLIF(t.talent_json #>> '{talent,id}', '')::integer),
      talent_name = coalesce(t.talent_name, t.talent_json #>> '{talent,name}'),
      talent_rank = coalesce(t.talent_rank, NULLIF(t.talent_json ->> 'talent_rank', '')::integer),
      spell_id = coalesce(t.spell_id, NULLIF(t.talent_json #>> '{spell_tooltip,spell,id}', '')::integer),
      tooltip_id = (SELECT tooltip_id FROM marketlens_import.forever_talent_tooltips x
                    WHERE x.tooltip_key = marketlens_import.forever_talent_tooltip_key(t.talent_json -> 'spell_tooltip')),
      talent_json = NULL
    WHERE t.talent_json IS NOT NULL AND (t.region, t.character_id) > (k_rg, k_id)
      AND (n_rg IS NULL OR (t.region, t.character_id) < (n_rg, n_id));
    GET DIAGNOSTICS done = ROW_COUNT;
    n := n + done;
    COMMIT;
    EXIT WHEN n_rg IS NULL;
    k_rg := n_rg; k_id := n_id - 1;
    IF n % 500000 < done THEN RAISE NOTICE 'talents %', n; END IF;
  END LOOP;
  RAISE NOTICE 'talents done %', n;
END $$;

DO $$
DECLARE k_rg text := ''; k_id bigint := -1; n_rg text; n_id bigint; n bigint := 0; done bigint;
BEGIN
  LOOP
    n_rg := NULL; n_id := NULL;
    SELECT region, character_id INTO n_rg, n_id FROM marketlens_import.forever_armory_profiles
      WHERE (region, character_id) > (k_rg, k_id) ORDER BY region, character_id OFFSET 20000 LIMIT 1;
    UPDATE marketlens_import.forever_armory_profiles SET profile_json = marketlens_import.forever_armory_slim_profile(profile_json)
    WHERE (region, character_id) > (k_rg, k_id) AND (n_rg IS NULL OR (region, character_id) < (n_rg, n_id))
      AND profile_json IS DISTINCT FROM marketlens_import.forever_armory_slim_profile(profile_json);
    GET DIAGNOSTICS done = ROW_COUNT;
    n := n + done;
    COMMIT;
    EXIT WHEN n_rg IS NULL;
    k_rg := n_rg; k_id := n_id - 1;
    IF n % 200000 < done THEN RAISE NOTICE 'forever profiles %', n; END IF;
  END LOOP;
  RAISE NOTICE 'forever profiles done %', n;
END $$;

DO $$
DECLARE k_sg text := ''; k_rg text := ''; k_id bigint := -1; n_sg text; n_rg text; n_id bigint; n bigint := 0; done bigint;
BEGIN
  LOOP
    n_sg := NULL; n_rg := NULL; n_id := NULL;
    SELECT source_game, region, character_id INTO n_sg, n_rg, n_id FROM marketlens_import.character_armory_profiles
      WHERE (source_game, region, character_id) > (k_sg, k_rg, k_id) ORDER BY source_game, region, character_id OFFSET 20000 LIMIT 1;
    UPDATE marketlens_import.character_armory_profiles SET profile_json = marketlens_import.armory_slim_profile(profile_json)
    WHERE (source_game, region, character_id) > (k_sg, k_rg, k_id)
      AND (n_sg IS NULL OR (source_game, region, character_id) < (n_sg, n_rg, n_id))
      AND profile_json IS DISTINCT FROM marketlens_import.armory_slim_profile(profile_json);
    GET DIAGNOSTICS done = ROW_COUNT;
    n := n + done;
    COMMIT;
    EXIT WHEN n_sg IS NULL;
    k_sg := n_sg; k_rg := n_rg; k_id := n_id - 1;
    IF n % 200000 < done THEN RAISE NOTICE 'armory profiles %', n; END IF;
  END LOOP;
  RAISE NOTICE 'armory profiles done %', n;
END $$;

RESET session_replication_role;
