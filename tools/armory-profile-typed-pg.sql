-- Armory profile JSON -> typed columns.
--
-- character_armory_profiles.profile_json had been trimmed (tools/armory-json-slim-pg.sql) to the four values
-- readers used. They are now columns:
--   guild_realm_name  profile_json #>> '{guild,realm,name}'
--   guild_realm_slug  profile_json #>> '{guild,realm,slug}'
--   guild_href        profile_json #>> '{guild,key,href}'
--   active_spec_id    profile_json #>> '{active_spec,id}'
-- (guild_name was already a column and always equals profile_json #>> '{guild,name}').
-- forever_armory_profiles.profile_json is read by nothing: every value it held is already a column.
--
-- Writers still send profile_json and upsert with profile_json = excluded.profile_json, listing no new
-- column. The BEFORE trigger fills the columns from the JSON. With argument 'drop' it also clears the JSON,
-- but on INSERT only when no row with that key exists: if the INSERT turns into its ON CONFLICT UPDATE,
-- EXCLUDED must still carry the JSON so the UPDATE's trigger run can type it (and clear it there).
-- armory_profile_json() rebuilds the JSON shape for tools/push-armory-pg.py.
--
-- Run in this order (each step is idempotent):
--   1. this file with :mode = keep   -- columns, functions, trigger that only fills; backfill the columns
--   2. release the readers that use the columns
--   3. this file with :mode = drop   -- trigger clears the JSON; existing JSON cleared in batches
--   psql -v mode=keep -f tools/armory-profile-typed-pg.sql

\set ON_ERROR_STOP on
SET search_path = marketlens_import, public;
SET lock_timeout = '30s';

ALTER TABLE marketlens_import.character_armory_profiles
  ADD COLUMN IF NOT EXISTS guild_realm_name text, ADD COLUMN IF NOT EXISTS guild_realm_slug text,
  ADD COLUMN IF NOT EXISTS guild_href text, ADD COLUMN IF NOT EXISTS active_spec_id integer;
ALTER TABLE marketlens_import.character_armory_profiles ALTER COLUMN profile_json DROP NOT NULL;
ALTER TABLE marketlens_import.forever_armory_profiles ALTER COLUMN profile_json DROP NOT NULL;

CREATE OR REPLACE FUNCTION marketlens_import.armory_profile_typed_trg() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
  IF NEW.profile_json IS NOT NULL THEN
    NEW.guild_realm_name := NEW.profile_json #>> '{guild,realm,name}';
    NEW.guild_realm_slug := NEW.profile_json #>> '{guild,realm,slug}';
    NEW.guild_href := NEW.profile_json #>> '{guild,key,href}';
    NEW.active_spec_id := CASE WHEN NEW.profile_json #>> '{active_spec,id}' ~ '^[0-9]{1,9}$'
                               THEN (NEW.profile_json #>> '{active_spec,id}')::integer END;
    IF TG_ARGV[0] = 'drop' AND (TG_OP = 'UPDATE' OR NOT EXISTS (
        SELECT 1 FROM marketlens_import.character_armory_profiles p
        WHERE (p.source_game, p.region, p.character_id) = (NEW.source_game, NEW.region, NEW.character_id))) THEN
      NEW.profile_json := NULL;
    END IF;
  END IF;
  RETURN NEW;
END $$;

CREATE OR REPLACE FUNCTION marketlens_import.forever_armory_profile_typed_trg() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
  IF TG_ARGV[0] = 'drop' AND (TG_OP = 'UPDATE' OR NOT EXISTS (
      SELECT 1 FROM marketlens_import.forever_armory_profiles p
      WHERE (p.region, p.character_id) = (NEW.region, NEW.character_id))) THEN
    NEW.profile_json := NULL;
  END IF;
  RETURN NEW;
END $$;

CREATE OR REPLACE FUNCTION marketlens_import.armory_profile_json(p marketlens_import.character_armory_profiles)
RETURNS jsonb LANGUAGE sql STABLE AS $$
  SELECT COALESCE(p.profile_json, jsonb_strip_nulls(jsonb_build_object(
    'guild', CASE WHEN COALESCE(p.guild_name, p.guild_realm_name, p.guild_realm_slug, p.guild_href) IS NOT NULL THEN jsonb_build_object(
      'name', p.guild_name, 'realm', jsonb_build_object('name', p.guild_realm_name, 'slug', p.guild_realm_slug),
      'key', jsonb_build_object('href', p.guild_href)) END,
    'active_spec', CASE WHEN p.active_spec_id IS NOT NULL THEN jsonb_build_object('id', p.active_spec_id) END)))
$$;

BEGIN;
-- Replaces the trimming triggers of tools/armory-json-slim-pg.sql.
DROP TRIGGER IF EXISTS character_armory_profile_slim ON marketlens_import.character_armory_profiles;
DROP TRIGGER IF EXISTS character_armory_profile_typed ON marketlens_import.character_armory_profiles;
CREATE TRIGGER character_armory_profile_typed BEFORE INSERT OR UPDATE ON marketlens_import.character_armory_profiles
  FOR EACH ROW EXECUTE FUNCTION marketlens_import.armory_profile_typed_trg(:'mode');
DROP TRIGGER IF EXISTS forever_armory_profile_slim ON marketlens_import.forever_armory_profiles;
DROP TRIGGER IF EXISTS forever_armory_profile_typed ON marketlens_import.forever_armory_profiles;
CREATE TRIGGER forever_armory_profile_typed BEFORE INSERT OR UPDATE ON marketlens_import.forever_armory_profiles
  FOR EACH ROW EXECUTE FUNCTION marketlens_import.forever_armory_profile_typed_trg(:'mode');
COMMIT;

-- Backfill: fill the columns of rows that still hold JSON (and, in drop mode, clear it), in primary-key
-- batches. Triggers of other kinds stay off for these rewrites: only these columns change.
SET session_replication_role = replica;
SET wowcensus.profile_mode = :'mode';
DO $$
DECLARE k_sg text := ''; k_rg text := ''; k_id bigint := -1; n_sg text; n_rg text; n_id bigint; n bigint := 0; done bigint;
        drop_json boolean := current_setting('wowcensus.profile_mode') = 'drop';
BEGIN
  LOOP
    n_sg := NULL;
    SELECT source_game, region, character_id INTO n_sg, n_rg, n_id FROM marketlens_import.character_armory_profiles
    WHERE (source_game, region, character_id) > (k_sg, k_rg, k_id)
    ORDER BY source_game, region, character_id OFFSET 20000 LIMIT 1;
    UPDATE marketlens_import.character_armory_profiles SET
      guild_realm_name = profile_json #>> '{guild,realm,name}',
      guild_realm_slug = profile_json #>> '{guild,realm,slug}',
      guild_href = profile_json #>> '{guild,key,href}',
      active_spec_id = CASE WHEN profile_json #>> '{active_spec,id}' ~ '^[0-9]{1,9}$' THEN (profile_json #>> '{active_spec,id}')::integer END,
      profile_json = CASE WHEN drop_json THEN NULL ELSE profile_json END
    WHERE profile_json IS NOT NULL AND (source_game, region, character_id) > (k_sg, k_rg, k_id)
      AND (n_sg IS NULL OR (source_game, region, character_id) < (n_sg, n_rg, n_id))
      AND (drop_json OR (guild_realm_name, guild_realm_slug, guild_href, active_spec_id) IS DISTINCT FROM
           (profile_json #>> '{guild,realm,name}', profile_json #>> '{guild,realm,slug}', profile_json #>> '{guild,key,href}',
            CASE WHEN profile_json #>> '{active_spec,id}' ~ '^[0-9]{1,9}$' THEN (profile_json #>> '{active_spec,id}')::integer END));
    GET DIAGNOSTICS done = ROW_COUNT;
    n := n + done;
    COMMIT;
    EXIT WHEN n_sg IS NULL;
    k_sg := n_sg; k_rg := n_rg; k_id := n_id - 1;
  END LOOP;
  RAISE NOTICE 'armory profiles %', n;

  IF drop_json THEN
    n := 0; k_rg := ''; k_id := -1;
    LOOP
      n_rg := NULL;
      SELECT region, character_id INTO n_rg, n_id FROM marketlens_import.forever_armory_profiles
      WHERE (region, character_id) > (k_rg, k_id) ORDER BY region, character_id OFFSET 20000 LIMIT 1;
      UPDATE marketlens_import.forever_armory_profiles SET profile_json = NULL
      WHERE profile_json IS NOT NULL AND (region, character_id) > (k_rg, k_id)
        AND (n_rg IS NULL OR (region, character_id) < (n_rg, n_id));
      GET DIAGNOSTICS done = ROW_COUNT;
      n := n + done;
      COMMIT;
      EXIT WHEN n_rg IS NULL;
      k_rg := n_rg; k_id := n_id - 1;
    END LOOP;
    RAISE NOTICE 'forever profiles %', n;
  END IF;
END $$;
RESET session_replication_role;
