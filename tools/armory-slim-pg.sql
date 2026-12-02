-- Slim copies of Armory snapshots for aggregate pages and Retail character pages.
--
-- character_armory_snapshots keeps Blizzard's responses verbatim. A Retail
-- specializations response carries every spec, every saved loadout and full
-- tooltip text: ~95 KB per character, ~10 GB for Retail. Pages only need the
-- active loadout's talent ids, ranks, names and descriptions, and the equipped
-- items' slot, id, name, quality and whether they are enchanted.
--
-- character_armory_slim holds exactly that, in the same JSON shape as the
-- original (so the PHP parsers are unchanged): one specialization (the active one,
-- else the first) with one loadout (the active one, else the first), and trimmed
-- talents and items. A BEFORE trigger fills it for every snapshot insert or update and,
-- since 2026-12-02, drops Retail's raw specializations_json (stored copies are nulled
-- below): Retail talents exist only here and in armory_talent_text.
--
-- Talent descriptions: 85% of Retail talent uses have one fixed text per spell;
-- the rest are damage spells whose numbers Blizzard computes from the character's
-- stats. armory_talent_text keeps one text per spell id (the most common one at
-- backfill, else the first seen). A slim talent carries its own
-- tooltip.spell_tooltip.description only when it differs from that shared text;
-- pages fill the rest from armory_talent_text (armory_talent_texts() in PHP).
--
-- character_armory_slim.version: 1 = no descriptions, 2 = current shape.
--
-- Idempotent; run on local and live PostgreSQL. It seeds the shared texts (while
-- version-1 rows remain), backfills missing slim rows and rewrites version-1 rows in batches.
-- Run it with psql -f (autocommit), not inside a transaction: the rewrite commits
-- per batch.

SET search_path = marketlens_import, public;
SET lock_timeout = '30s';

CREATE TABLE IF NOT EXISTS marketlens_import.character_armory_slim (
  source_game text NOT NULL, region text NOT NULL, character_id bigint NOT NULL,
  snapshot_at timestamptz NOT NULL,
  specializations jsonb, equipment jsonb,
  PRIMARY KEY (source_game, region, character_id, snapshot_at));
ALTER TABLE marketlens_import.character_armory_slim ADD COLUMN IF NOT EXISTS version smallint NOT NULL DEFAULT 1;

CREATE TABLE IF NOT EXISTS marketlens_import.armory_talent_text (
  spell_id bigint PRIMARY KEY,
  description text NOT NULL);

CREATE OR REPLACE FUNCTION marketlens_import.armory_slim_spell_id(x jsonb) RETURNS bigint
LANGUAGE sql IMMUTABLE AS $$
  SELECT CASE WHEN (x#>>'{tooltip,spell_tooltip,spell,id}') ~ '^[0-9]{1,18}$'
              THEN (x#>>'{tooltip,spell_tooltip,spell,id}')::bigint END
$$;

-- The loadout pages show: the active spec's active loadout, else the first of each.
CREATE OR REPLACE FUNCTION marketlens_import.armory_slim_loadout(s jsonb) RETURNS TABLE (spec jsonb, loadout jsonb)
LANGUAGE sql IMMUTABLE AS $$
  WITH a AS (
    SELECT CASE WHEN (s#>>'{active_specialization,id}') ~ '^-?[0-9]+$'
             THEN (s#>>'{active_specialization,id}')::bigint ELSE 0 END active_id),
  sp AS (
    SELECT x FROM a, jsonb_array_elements(CASE WHEN jsonb_typeof(s->'specializations') = 'array'
                                               THEN s->'specializations' ELSE '[]'::jsonb END) WITH ORDINALITY e(x, o)
    ORDER BY (CASE WHEN (x#>>'{specialization,id}') ~ '^-?[0-9]+$'
                   THEN (x#>>'{specialization,id}')::bigint ELSE 0 END) = a.active_id DESC, o
    LIMIT 1)
  SELECT sp.x, (SELECT l FROM jsonb_array_elements(CASE WHEN jsonb_typeof(sp.x->'loadouts') = 'array'
                                                        THEN sp.x->'loadouts' ELSE '[]'::jsonb END) WITH ORDINALITY e(l, o)
                ORDER BY COALESCE((l->'is_active') = 'true'::jsonb, false) DESC, o LIMIT 1)
  FROM sp
$$;

-- Every talent of the shown loadout, with its spell id and description.
CREATE OR REPLACE FUNCTION marketlens_import.armory_slim_loadout_talents(s jsonb) RETURNS TABLE (spell_id bigint, description text)
LANGUAGE sql IMMUTABLE AS $$
  SELECT marketlens_import.armory_slim_spell_id(x), x#>>'{tooltip,spell_tooltip,description}'
  FROM marketlens_import.armory_slim_loadout(s) l,
       LATERAL (SELECT x FROM jsonb_array_elements(CASE WHEN jsonb_typeof(l.loadout->'selected_class_talents') = 'array' THEN l.loadout->'selected_class_talents' ELSE '[]'::jsonb END) x
                UNION ALL SELECT x FROM jsonb_array_elements(CASE WHEN jsonb_typeof(l.loadout->'selected_spec_talents') = 'array' THEN l.loadout->'selected_spec_talents' ELSE '[]'::jsonb END) x
                UNION ALL SELECT x FROM jsonb_array_elements(CASE WHEN jsonb_typeof(l.loadout->'selected_hero_talents') = 'array' THEN l.loadout->'selected_hero_talents' ELSE '[]'::jsonb END) x) t
  WHERE s IS NOT NULL AND jsonb_typeof(s) = 'object'
$$;

-- Seed the shared texts with each spell's most common description, before the trigger below starts adding
-- first-seen ones, and only while version-1 slim rows remain (a fresh table, or this upgrade not yet done).
INSERT INTO marketlens_import.armory_talent_text (spell_id, description)
SELECT DISTINCT ON (spell_id) spell_id, description
FROM (SELECT t.spell_id, t.description, count(*) n
      FROM marketlens_import.character_armory_snapshots s,
           marketlens_import.armory_slim_loadout_talents(s.specializations_json) t
      WHERE s.specializations_json IS NOT NULL AND t.spell_id IS NOT NULL AND t.description IS NOT NULL
        AND (NOT EXISTS (SELECT 1 FROM marketlens_import.armory_talent_text)
             OR EXISTS (SELECT 1 FROM marketlens_import.character_armory_slim WHERE version < 2))
      GROUP BY 1, 2) c
ORDER BY spell_id, n DESC, description
ON CONFLICT (spell_id) DO NOTHING;
ANALYZE marketlens_import.armory_talent_text;

CREATE OR REPLACE FUNCTION marketlens_import.armory_slim_talents(t jsonb) RETURNS jsonb
LANGUAGE sql STABLE AS $$
  SELECT COALESCE(jsonb_agg(jsonb_strip_nulls(jsonb_build_object(
      'id', x->'id', 'rank', x->'rank', 'default_points', x->'default_points',
      'tooltip', jsonb_build_object(
        'talent', jsonb_build_object('id', x#>'{tooltip,talent,id}', 'name', x#>'{tooltip,talent,name}'),
        'spell_tooltip', jsonb_build_object(
          'spell', jsonb_build_object('id', x#>'{tooltip,spell_tooltip,spell,id}', 'name', x#>'{tooltip,spell_tooltip,spell,name}'),
          'description', CASE WHEN x#>>'{tooltip,spell_tooltip,description}' IS DISTINCT FROM
                                   (SELECT d.description FROM marketlens_import.armory_talent_text d
                                    WHERE d.spell_id = marketlens_import.armory_slim_spell_id(x))
                              THEN x#>'{tooltip,spell_tooltip,description}' END))))
    ORDER BY o), '[]'::jsonb)
  FROM jsonb_array_elements(CASE WHEN jsonb_typeof(t) = 'array' THEN t ELSE '[]'::jsonb END) WITH ORDINALITY e(x, o)
$$;

CREATE OR REPLACE FUNCTION marketlens_import.armory_slim_specializations(s jsonb) RETURNS jsonb
LANGUAGE sql STABLE AS $$
  SELECT CASE WHEN s IS NULL OR jsonb_typeof(s) <> 'object' THEN NULL ELSE jsonb_strip_nulls(jsonb_build_object(
    'active_specialization', jsonb_build_object('id', s#>'{active_specialization,id}', 'name', s#>'{active_specialization,name}'),
    'specializations', COALESCE((SELECT jsonb_build_array(jsonb_build_object(
        'specialization', jsonb_build_object('id', l.spec#>'{specialization,id}'),
        'loadouts', CASE WHEN l.loadout IS NULL THEN '[]'::jsonb ELSE jsonb_build_array(jsonb_build_object(
            'is_active', l.loadout->'is_active',
            'selected_class_talent_tree', jsonb_build_object('name', l.loadout#>'{selected_class_talent_tree,name}'),
            'selected_hero_talent_tree', jsonb_build_object('name', l.loadout#>'{selected_hero_talent_tree,name}'),
            'selected_class_talents', marketlens_import.armory_slim_talents(l.loadout->'selected_class_talents'),
            'selected_spec_talents', marketlens_import.armory_slim_talents(l.loadout->'selected_spec_talents'),
            'selected_hero_talents', marketlens_import.armory_slim_talents(l.loadout->'selected_hero_talents'))) END))
      FROM marketlens_import.armory_slim_loadout(s) l), '[]'::jsonb))) END
$$;

CREATE OR REPLACE FUNCTION marketlens_import.armory_slim_equipment(q jsonb) RETURNS jsonb
LANGUAGE sql IMMUTABLE AS $$
  SELECT CASE WHEN q IS NULL OR jsonb_typeof(q) <> 'object' THEN NULL ELSE jsonb_build_object('equipped_items',
    COALESCE((SELECT jsonb_agg(jsonb_strip_nulls(jsonb_build_object(
        'slot', jsonb_build_object('type', x#>'{slot,type}'),
        'item', jsonb_build_object('id', x#>'{item,id}'),
        'name', x->'name',
        'quality', jsonb_build_object('type', x#>'{quality,type}'),
        'enchantments', CASE WHEN x->'enchantments' IS NULL
                               OR x->'enchantments' IN ('[]'::jsonb, '{}'::jsonb, 'null'::jsonb, 'false'::jsonb, '0'::jsonb, '""'::jsonb)
                             THEN NULL ELSE 'true'::jsonb END)) ORDER BY o)
      FROM jsonb_array_elements(CASE WHEN jsonb_typeof(q->'equipped_items') = 'array'
                                     THEN q->'equipped_items' ELSE '[]'::jsonb END) WITH ORDINALITY e(x, o)), '[]'::jsonb)) END
$$;

-- A slim specializations copy back in the raw shape, with every shared description filled in: what
-- tools/push-armory-pg.py sends for a Retail snapshot whose raw response is gone, so the receiving
-- database's trigger rebuilds the same slim row against its own shared texts.
CREATE OR REPLACE FUNCTION marketlens_import.armory_slim_expand(s jsonb) RETURNS jsonb
LANGUAGE sql STABLE AS $$
  SELECT CASE WHEN s IS NULL OR jsonb_typeof(s#>'{specializations,0,loadouts,0}') <> 'object' THEN s ELSE
    jsonb_set(s, '{specializations,0,loadouts,0}', (
      SELECT (s#>'{specializations,0,loadouts,0}') || COALESCE(jsonb_object_agg(k, (
          SELECT COALESCE(jsonb_agg(CASE WHEN x#>'{tooltip,spell_tooltip,description}' IS NULL AND d.description IS NOT NULL
                                         THEN jsonb_set(x, '{tooltip,spell_tooltip,description}', to_jsonb(d.description))
                                         ELSE x END ORDER BY o), '[]'::jsonb)
          FROM jsonb_array_elements(s#>ARRAY['specializations', '0', 'loadouts', '0', k]) WITH ORDINALITY e(x, o)
          LEFT JOIN marketlens_import.armory_talent_text d ON d.spell_id = marketlens_import.armory_slim_spell_id(x))), '{}'::jsonb)
      FROM unnest(ARRAY['selected_class_talents', 'selected_spec_talents', 'selected_hero_talents']) k
      WHERE jsonb_typeof(s#>ARRAY['specializations', '0', 'loadouts', '0', k]) = 'array')) END
$$;

-- BEFORE the row is stored: fill the slim row, then drop a Retail snapshot's raw specializations response
-- (~95 KB of every spec, loadout and tooltip) - the slim copy plus armory_talent_text is all pages read.
-- A snapshot arriving without one (an update of equipment only, or a push from a database that already
-- dropped it) keeps the slim talents it has.
CREATE OR REPLACE FUNCTION marketlens_import.character_armory_slim_trg() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
  IF NEW.specializations_json IS NOT NULL THEN
    -- New spells take this character's text as the shared one.
    INSERT INTO marketlens_import.armory_talent_text (spell_id, description)
    SELECT DISTINCT ON (spell_id) spell_id, description
    FROM marketlens_import.armory_slim_loadout_talents(NEW.specializations_json)
    WHERE spell_id IS NOT NULL AND description IS NOT NULL
    ORDER BY spell_id
    ON CONFLICT (spell_id) DO NOTHING;
  END IF;

  INSERT INTO marketlens_import.character_armory_slim
    (source_game, region, character_id, snapshot_at, specializations, equipment, version)
  VALUES (NEW.source_game, NEW.region, NEW.character_id, NEW.snapshot_at,
          marketlens_import.armory_slim_specializations(NEW.specializations_json),
          marketlens_import.armory_slim_equipment(NEW.equipment_json), 2)
  ON CONFLICT (source_game, region, character_id, snapshot_at) DO UPDATE
    SET specializations = COALESCE(EXCLUDED.specializations, character_armory_slim.specializations),
        equipment = COALESCE(EXCLUDED.equipment, character_armory_slim.equipment), version = 2;

  IF NEW.source_game = 'retail' THEN NEW.specializations_json := NULL; END IF;
  RETURN NEW;
END $$;

BEGIN;
DROP TRIGGER IF EXISTS character_armory_slim ON marketlens_import.character_armory_snapshots;
CREATE TRIGGER character_armory_slim
  BEFORE INSERT OR UPDATE OF specializations_json, equipment_json ON marketlens_import.character_armory_snapshots
  FOR EACH ROW EXECUTE FUNCTION marketlens_import.character_armory_slim_trg();
COMMIT;

-- Backfill snapshots that have no slim row yet.
INSERT INTO marketlens_import.character_armory_slim
  (source_game, region, character_id, snapshot_at, specializations, equipment, version)
SELECT s.source_game, s.region, s.character_id, s.snapshot_at,
       marketlens_import.armory_slim_specializations(s.specializations_json),
       marketlens_import.armory_slim_equipment(s.equipment_json), 2
FROM marketlens_import.character_armory_snapshots s
WHERE NOT EXISTS (SELECT 1 FROM marketlens_import.character_armory_slim x
  WHERE x.source_game = s.source_game AND x.region = s.region
    AND x.character_id = s.character_id AND x.snapshot_at = s.snapshot_at);

-- Rewrite version-1 slim rows (no descriptions, no class tree name), 2,000 per commit.
DO $$
DECLARE done bigint;
BEGIN
  LOOP
    WITH batch AS (
      SELECT x.source_game, x.region, x.character_id, x.snapshot_at FROM marketlens_import.character_armory_slim x
      WHERE x.version < 2 LIMIT 2000)
    UPDATE marketlens_import.character_armory_slim x
    SET specializations = COALESCE(marketlens_import.armory_slim_specializations(s.specializations_json), x.specializations),
        equipment = COALESCE(marketlens_import.armory_slim_equipment(s.equipment_json), x.equipment), version = 2
    FROM batch b LEFT JOIN marketlens_import.character_armory_snapshots s
      ON s.source_game = b.source_game AND s.region = b.region AND s.character_id = b.character_id AND s.snapshot_at = b.snapshot_at
    WHERE x.source_game = b.source_game AND x.region = b.region AND x.character_id = b.character_id AND x.snapshot_at = b.snapshot_at;
    GET DIAGNOSTICS done = ROW_COUNT;
    COMMIT;
    EXIT WHEN done = 0;
  END LOOP;
END $$;

ANALYZE marketlens_import.character_armory_slim;

-- Drop raw Retail specializations responses already stored, 2,000 per commit, only where a current slim row
-- holds the talents. The trigger above keeps those slim rows (it sees NULL and leaves them). The space goes
-- back to the OS only after VACUUM FULL or pg_repack of character_armory_snapshots.
DO $$
DECLARE done bigint;
BEGIN
  LOOP
    WITH batch AS (
      SELECT s.region, s.character_id, s.snapshot_at FROM marketlens_import.character_armory_snapshots s
      WHERE s.source_game = 'retail' AND s.specializations_json IS NOT NULL
        AND EXISTS (SELECT 1 FROM marketlens_import.character_armory_slim x
          WHERE x.source_game = s.source_game AND x.region = s.region AND x.character_id = s.character_id
            AND x.snapshot_at = s.snapshot_at AND x.version = 2 AND x.specializations IS NOT NULL)
      LIMIT 2000)
    UPDATE marketlens_import.character_armory_snapshots s SET specializations_json = NULL
    FROM batch b
    WHERE s.source_game = 'retail' AND s.region = b.region AND s.character_id = b.character_id AND s.snapshot_at = b.snapshot_at;
    GET DIAGNOSTICS done = ROW_COUNT;
    COMMIT;
    EXIT WHEN done = 0;
  END LOOP;
END $$;
