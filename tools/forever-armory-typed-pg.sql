-- Typed copies of the WoW: Forever Armory snapshot data the character pages show, so the raw responses can go
-- (the Forever counterpart of tools/armory-typed-pg.sql).
--
-- forever_armory_snapshots kept every response verbatim (~5 GB on live, 2026-12-09). What reads it now:
--   equipment_json        -> forever_armory_equipped (tools/forever-armory-equipment-pg.sql, gear/item pages)
--                            + forever_armory_gear and forever_armory_item_variants (character page: slot, ilvl,
--                            enchants; each distinct tooltip once). Both hold each character's newest equipment.
--   specializations_json  -> forever_armory_talents, written by tools/sync-forever-armory.py with every snapshot
--   profile_json          -> trimmed to level, last_login_timestamp and active_title.display_string
--                            (the character page title; tools/character-cleanup-pg.sql reads level)
--   appearance_json       -> nothing reads it
-- The other endpoint columns are small and stay.
--
-- The trigger forever_armory_typed (BEFORE INSERT OR UPDATE) fills the typed rows and, when
-- forever_armory_typed_config.drop_raw is true, drops the raw columns on write. It replaces the
-- AFTER trigger forever_armory_equipped, which would only ever see NULL equipment once raw is dropped.
--
-- Idempotent. Run with psql -f (autocommit): the backfill commits per batch and can be stopped and re-run.

SET search_path = marketlens_import, public;
SET lock_timeout = '30s';
\set ON_ERROR_STOP on

DO $$ BEGIN
  IF to_regproc('marketlens_import.armory_gear_rows') IS NULL OR to_regproc('marketlens_import.armory_variant_key') IS NULL THEN
    RAISE EXCEPTION 'armory_gear_rows()/armory_variant_key() missing: create them from tools/armory-typed-pg.sql first';
  END IF;
END $$;

CREATE TABLE IF NOT EXISTS marketlens_import.forever_armory_typed_config (
  id boolean PRIMARY KEY DEFAULT true CHECK (id), drop_raw boolean NOT NULL DEFAULT false);
INSERT INTO marketlens_import.forever_armory_typed_config DEFAULT VALUES ON CONFLICT DO NOTHING;

CREATE TABLE IF NOT EXISTS marketlens_import.forever_armory_item_variants (
  variant_id bigserial PRIMARY KEY,
  variant_key text NOT NULL UNIQUE,
  item_id integer NOT NULL, name text, quality text, inventory_type text, subclass text,
  lines text[] NOT NULL);

CREATE TABLE IF NOT EXISTS marketlens_import.forever_armory_gear (
  region text NOT NULL, character_id bigint NOT NULL,
  ord smallint NOT NULL, slot_type text, slot_name text, item_id integer NOT NULL,
  variant_id bigint NOT NULL, ilvl integer, enchants text[] NOT NULL,
  PRIMARY KEY (region, character_id, ord));

-- Fill one character's equipment rows from a response, if it is at least as new as what is stored.
-- armory_gear_rows() and armory_variant_key() come from tools/armory-typed-pg.sql.
CREATE OR REPLACE FUNCTION marketlens_import.forever_armory_fill_equipment(rg text, cid bigint, at timestamptz, q jsonb)
RETURNS void LANGUAGE plpgsql AS $$
DECLARE current_at timestamptz;
BEGIN
  IF q IS NULL OR jsonb_typeof(q) <> 'object' THEN RETURN; END IF;
  SELECT snapshot_at INTO current_at FROM marketlens_import.forever_armory_equipment_chars
    WHERE region = rg AND character_id = cid FOR UPDATE;
  IF current_at IS NOT NULL AND current_at > at THEN RETURN; END IF;
  INSERT INTO marketlens_import.forever_armory_equipment_chars (region, character_id, snapshot_at)
  VALUES (rg, cid, at)
  ON CONFLICT (region, character_id) DO UPDATE SET snapshot_at = EXCLUDED.snapshot_at;
  DELETE FROM marketlens_import.forever_armory_equipped WHERE region = rg AND character_id = cid;
  INSERT INTO marketlens_import.forever_armory_equipped (region, character_id, slot, item_id, name, quality, enchanted)
  SELECT rg, cid, r.slot, r.item_id, r.name, r.quality, r.enchanted
  FROM marketlens_import.forever_armory_equipped_rows(q) r;

  INSERT INTO marketlens_import.forever_armory_item_variants (variant_key, item_id, name, quality, inventory_type, subclass, lines)
  SELECT DISTINCT ON (k) k, g.item_id, g.name, g.quality, g.inventory_type, g.subclass, g.lines
  FROM marketlens_import.armory_gear_rows(q) g, marketlens_import.armory_variant_key(g.item_id, g.name, g.quality, g.inventory_type, g.subclass, g.lines) k
  ON CONFLICT (variant_key) DO NOTHING;
  DELETE FROM marketlens_import.forever_armory_gear WHERE region = rg AND character_id = cid;
  INSERT INTO marketlens_import.forever_armory_gear (region, character_id, ord, slot_type, slot_name, item_id, variant_id, ilvl, enchants)
  SELECT rg, cid, g.ord, g.slot_type, g.slot_name, g.item_id, v.variant_id, g.ilvl, g.enchants
  FROM marketlens_import.armory_gear_rows(q) g
  JOIN marketlens_import.forever_armory_item_variants v
    ON v.variant_key = marketlens_import.armory_variant_key(g.item_id, g.name, g.quality, g.inventory_type, g.subclass, g.lines);
END $$;

-- The profile fields still read from a snapshot.
CREATE OR REPLACE FUNCTION marketlens_import.forever_armory_slim_profile(p jsonb) RETURNS jsonb
LANGUAGE sql IMMUTABLE AS $$
  SELECT CASE WHEN p IS NULL OR jsonb_typeof(p) <> 'object' THEN p ELSE jsonb_strip_nulls(jsonb_build_object(
    'level', p -> 'level', 'last_login_timestamp', p -> 'last_login_timestamp',
    'active_title', CASE WHEN p #> '{active_title,display_string}' IS NOT NULL
      THEN jsonb_build_object('display_string', p #> '{active_title,display_string}') END)) END
$$;

CREATE OR REPLACE FUNCTION marketlens_import.forever_armory_typed_trg() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
  PERFORM marketlens_import.forever_armory_fill_equipment(NEW.region, NEW.character_id, NEW.snapshot_at, NEW.equipment_json);
  IF (SELECT drop_raw FROM marketlens_import.forever_armory_typed_config) THEN
    NEW.equipment_json := NULL;
    NEW.specializations_json := NULL;
    NEW.appearance_json := NULL;
    NEW.profile_json := marketlens_import.forever_armory_slim_profile(NEW.profile_json);
  END IF;
  RETURN NEW;
END $$;

BEGIN;
DROP TRIGGER IF EXISTS forever_armory_equipped ON marketlens_import.forever_armory_snapshots;
DROP TRIGGER IF EXISTS forever_armory_typed ON marketlens_import.forever_armory_snapshots;
CREATE TRIGGER forever_armory_typed BEFORE INSERT OR UPDATE ON marketlens_import.forever_armory_snapshots
  FOR EACH ROW EXECUTE FUNCTION marketlens_import.forever_armory_typed_trg();
COMMIT;

-- Backfill the gear rows from each character's newest snapshot with an equipment response.
DO $$
DECLARE r record; n integer := 0;
BEGIN
  FOR r IN
    SELECT c.region, c.character_id, c.snapshot_at
    FROM marketlens_import.forever_armory_equipment_chars c
    WHERE NOT EXISTS (SELECT 1 FROM marketlens_import.forever_armory_gear g
                      WHERE g.region = c.region AND g.character_id = c.character_id)
    ORDER BY c.region, c.character_id
  LOOP
    PERFORM marketlens_import.forever_armory_fill_equipment(r.region, r.character_id, r.snapshot_at,
      (SELECT equipment_json FROM marketlens_import.forever_armory_snapshots x
        WHERE x.region = r.region AND x.character_id = r.character_id AND x.snapshot_at = r.snapshot_at));
    n := n + 1;
    IF n % 5000 = 0 THEN COMMIT; RAISE NOTICE 'equipment %', n; END IF;
  END LOOP;
  COMMIT; RAISE NOTICE 'equipment done %', n;
END $$;

-- Live's site role must own new objects (created as postgres they break its reads).
DO $$ BEGIN
  IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'wowcensus') THEN
    ALTER TABLE marketlens_import.forever_armory_item_variants OWNER TO wowcensus;
    ALTER TABLE marketlens_import.forever_armory_gear OWNER TO wowcensus;
    ALTER TABLE marketlens_import.forever_armory_typed_config OWNER TO wowcensus;
  END IF;
END $$;
ANALYZE marketlens_import.forever_armory_item_variants;
ANALYZE marketlens_import.forever_armory_gear;
