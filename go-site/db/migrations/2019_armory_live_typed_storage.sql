-- Owner: Codex. Live-compatible authoritative typed source projections.
-- No historical backfills, sweeps, role changes or serving/census triggers.
SET LOCAL search_path=marketlens_import,public;
-- Write-time definitions from tools/armory-equipment-pg.sql; historical backfill omitted.
-- Typed equipped-item rows for Armory item pages ("who wears this").
--
-- Item pages need, for one item, the characters wearing it and in which slot.
-- Reading every character's equipment JSON for that is far too large (about
-- 1.5 million slots for Retail), so pages read these two tables instead:
--
--   character_armory_equipment_chars  each character's newest snapshot that has
--                                     an equipment response (one row per character)
--   character_armory_equipped         one row per equipped slot of that snapshot
--
-- A trigger keeps both current for every snapshot insert or update.
-- Idempotent; run on local and live PostgreSQL. The final block backfills.


CREATE TABLE IF NOT EXISTS marketlens_import.character_armory_equipment_chars (
  source_game text NOT NULL, region text NOT NULL, character_id bigint NOT NULL,
  snapshot_at timestamptz NOT NULL,
  PRIMARY KEY (source_game, region, character_id));

CREATE TABLE IF NOT EXISTS marketlens_import.character_armory_equipped (
  source_game text NOT NULL, region text NOT NULL, character_id bigint NOT NULL,
  slot text NOT NULL, item_id integer NOT NULL,
  PRIMARY KEY (source_game, region, character_id, slot));

CREATE INDEX IF NOT EXISTS character_armory_equipped_item
  ON marketlens_import.character_armory_equipped (source_game, item_id);

-- The equipped slots of one equipment response; a repeated slot keeps its last item.
CREATE OR REPLACE FUNCTION marketlens_import.armory_equipped_rows(q jsonb)
RETURNS TABLE (slot text, item_id integer)
LANGUAGE sql IMMUTABLE AS $$
  SELECT DISTINCT ON (s) s, i FROM (
    SELECT x #>> '{slot,type}' s, (x #>> '{item,id}')::int i, o
    FROM jsonb_array_elements(CASE WHEN jsonb_typeof(q -> 'equipped_items') = 'array' THEN q -> 'equipped_items' ELSE '[]'::jsonb END)
      WITH ORDINALITY e(x, o)
    WHERE COALESCE(x #>> '{slot,type}', '') <> '' AND (x #>> '{item,id}') ~ '^[0-9]{1,9}$' AND (x #>> '{item,id}')::int > 0) r
  ORDER BY s, o DESC
$$;

CREATE OR REPLACE FUNCTION marketlens_import.character_armory_equipped_trg() RETURNS trigger
LANGUAGE plpgsql AS $$
DECLARE current_at timestamptz;
BEGIN
  IF NEW.equipment_json IS NULL OR jsonb_typeof(NEW.equipment_json) <> 'object' THEN RETURN NEW; END IF;
  SELECT snapshot_at INTO current_at FROM marketlens_import.character_armory_equipment_chars
    WHERE source_game = NEW.source_game AND region = NEW.region AND character_id = NEW.character_id
    FOR UPDATE;
  IF current_at IS NOT NULL AND current_at > NEW.snapshot_at THEN RETURN NEW; END IF;
  INSERT INTO marketlens_import.character_armory_equipment_chars (source_game, region, character_id, snapshot_at)
  VALUES (NEW.source_game, NEW.region, NEW.character_id, NEW.snapshot_at)
  ON CONFLICT (source_game, region, character_id) DO UPDATE SET snapshot_at = EXCLUDED.snapshot_at;
  DELETE FROM marketlens_import.character_armory_equipped
    WHERE source_game = NEW.source_game AND region = NEW.region AND character_id = NEW.character_id;
  INSERT INTO marketlens_import.character_armory_equipped (source_game, region, character_id, slot, item_id)
  SELECT NEW.source_game, NEW.region, NEW.character_id, r.slot, r.item_id
  FROM marketlens_import.armory_equipped_rows(NEW.equipment_json) r;
  RETURN NEW;
END $$;

DROP TRIGGER IF EXISTS character_armory_equipped ON marketlens_import.character_armory_snapshots;
CREATE TRIGGER character_armory_equipped
  AFTER INSERT OR UPDATE OF equipment_json ON marketlens_import.character_armory_snapshots
  FOR EACH ROW EXECUTE FUNCTION marketlens_import.character_armory_equipped_trg();


-- Write-time definitions from tools/armory-professions-pg.sql; historical backfill omitted.
-- Typed profession rows for the profession census pages.
--
-- character_armory_snapshots keeps Blizzard's professions response verbatim:
-- every known recipe with its name and links, about 1 GB for 86k Retail
-- characters. The profession census needs five numbers per trade, so pages
-- read these two tables instead and never touch professions_json:
--
--   character_armory_profession_chars  each character's newest snapshot that
--                                      has a professions response (one row per
--                                      character, including those with no trade)
--   character_armory_professions       one row per trade of that snapshot
--
-- A trigger keeps both current for every snapshot insert or update.
-- Idempotent; run on local and live PostgreSQL. The final block backfills.


CREATE TABLE IF NOT EXISTS marketlens_import.character_armory_profession_chars (
  source_game text NOT NULL, region text NOT NULL, character_id bigint NOT NULL,
  snapshot_at timestamptz NOT NULL,
  PRIMARY KEY (source_game, region, character_id));

CREATE TABLE IF NOT EXISTS marketlens_import.character_armory_professions (
  source_game text NOT NULL, region text NOT NULL, character_id bigint NOT NULL,
  kind text NOT NULL CHECK (kind IN ('primary', 'secondary')),
  profession text NOT NULL,
  skill integer NOT NULL, max_skill integer NOT NULL, known_recipes integer NOT NULL,
  PRIMARY KEY (source_game, region, character_id, kind, profession));

CREATE INDEX IF NOT EXISTS character_armory_professions_trade
  ON marketlens_import.character_armory_professions (source_game, kind, profession);

-- The trades of one professions response, one row per kind and name.
CREATE OR REPLACE FUNCTION marketlens_import.armory_profession_rows(p jsonb)
RETURNS TABLE (kind text, profession text, skill integer, max_skill integer, known_recipes integer)
LANGUAGE sql IMMUTABLE AS $$
  WITH trades AS (
    SELECT k.kind, k.o * 1000 + e.o AS o, e.x
    FROM (VALUES ('primaries', 'primary', 1), ('secondaries', 'secondary', 2)) k(field, kind, o),
         jsonb_array_elements(CASE WHEN jsonb_typeof(p -> k.field) = 'array' THEN p -> k.field ELSE '[]'::jsonb END)
           WITH ORDINALITY e(x, o)),
  named AS (
    SELECT t.kind, t.o, t.x,
           btrim(COALESCE(t.x #>> '{profession,name}', t.x #>> '{tiers,0,tier,name}', '')) AS profession
    FROM trades t),
  scored AS (
    SELECT n.kind, n.profession,
           COALESCE((SELECT max(CASE WHEN (r ->> 'skill_points') ~ '^-?[0-9]+$' THEN (r ->> 'skill_points')::int END)
                     FROM jsonb_array_elements(CASE WHEN jsonb_typeof(n.x -> 'tiers') = 'array' THEN n.x -> 'tiers' ELSE '[]'::jsonb END) r), 0) AS skill,
           COALESCE((SELECT max(CASE WHEN (r ->> 'max_skill_points') ~ '^-?[0-9]+$' THEN (r ->> 'max_skill_points')::int END)
                     FROM jsonb_array_elements(CASE WHEN jsonb_typeof(n.x -> 'tiers') = 'array' THEN n.x -> 'tiers' ELSE '[]'::jsonb END) r), 0) AS max_skill,
           COALESCE((SELECT sum(CASE WHEN jsonb_typeof(r -> 'known_recipes') = 'array' THEN jsonb_array_length(r -> 'known_recipes') ELSE 0 END)
                     FROM jsonb_array_elements(CASE WHEN jsonb_typeof(n.x -> 'tiers') = 'array' THEN n.x -> 'tiers' ELSE '[]'::jsonb END) r), 0)::int AS known_recipes
    FROM named n WHERE n.profession <> '')
  SELECT kind, profession, max(skill), max(max_skill), sum(known_recipes)::int
  FROM scored GROUP BY kind, profession
$$;

-- Replace a character's rows when a snapshot at least as new as the stored one arrives.
CREATE OR REPLACE FUNCTION marketlens_import.character_armory_professions_trg() RETURNS trigger
LANGUAGE plpgsql AS $$
DECLARE current_at timestamptz;
BEGIN
  IF NEW.professions_json IS NULL OR jsonb_typeof(NEW.professions_json) <> 'object' THEN RETURN NEW; END IF;
  SELECT snapshot_at INTO current_at FROM marketlens_import.character_armory_profession_chars
    WHERE source_game = NEW.source_game AND region = NEW.region AND character_id = NEW.character_id
    FOR UPDATE;
  IF current_at IS NOT NULL AND current_at > NEW.snapshot_at THEN RETURN NEW; END IF;
  INSERT INTO marketlens_import.character_armory_profession_chars (source_game, region, character_id, snapshot_at)
  VALUES (NEW.source_game, NEW.region, NEW.character_id, NEW.snapshot_at)
  ON CONFLICT (source_game, region, character_id) DO UPDATE SET snapshot_at = EXCLUDED.snapshot_at;
  DELETE FROM marketlens_import.character_armory_professions
    WHERE source_game = NEW.source_game AND region = NEW.region AND character_id = NEW.character_id;
  INSERT INTO marketlens_import.character_armory_professions
    (source_game, region, character_id, kind, profession, skill, max_skill, known_recipes)
  SELECT NEW.source_game, NEW.region, NEW.character_id, r.kind, r.profession, r.skill, r.max_skill, r.known_recipes
  FROM marketlens_import.armory_profession_rows(NEW.professions_json) r;
  RETURN NEW;
END $$;

DROP TRIGGER IF EXISTS character_armory_professions ON marketlens_import.character_armory_snapshots;
CREATE TRIGGER character_armory_professions
  AFTER INSERT OR UPDATE OF professions_json ON marketlens_import.character_armory_snapshots
  FOR EACH ROW EXECUTE FUNCTION marketlens_import.character_armory_professions_trg();


-- Write-time definitions from tools/forever-armory-equipment-pg.sql; historical backfill omitted.
-- Typed equipped-item rows for WoW: Forever Armory characters.
--
-- Gear and talent pages and item pages ("who wears this") need each character's
-- newest equipment. Reading every character's equipment JSON for that ran past
-- the 512 MB web worker once the Armory passed 80,000 characters, so pages read
-- these two tables instead:
--
--   forever_armory_equipment_chars  each character's newest snapshot that has an
--                                   equipment response (one row per character)
--   forever_armory_equipped         one row per equipped slot of that snapshot
--
-- A trigger keeps both current for every snapshot insert or update.
-- Idempotent; run on local and live PostgreSQL. The final block backfills.


CREATE TABLE IF NOT EXISTS marketlens_import.forever_armory_equipment_chars (
  region text NOT NULL, character_id bigint NOT NULL,
  snapshot_at timestamptz NOT NULL,
  PRIMARY KEY (region, character_id));

CREATE TABLE IF NOT EXISTS marketlens_import.forever_armory_equipped (
  region text NOT NULL, character_id bigint NOT NULL,
  slot text NOT NULL, item_id integer NOT NULL,
  name text, quality text, enchanted boolean NOT NULL DEFAULT false,
  PRIMARY KEY (region, character_id, slot));

CREATE INDEX IF NOT EXISTS forever_armory_equipped_item
  ON marketlens_import.forever_armory_equipped (item_id);

-- The equipped slots of one equipment response; a repeated slot keeps its last item.
CREATE OR REPLACE FUNCTION marketlens_import.forever_armory_equipped_rows(q jsonb)
RETURNS TABLE (slot text, item_id integer, name text, quality text, enchanted boolean)
LANGUAGE sql IMMUTABLE AS $$
  SELECT DISTINCT ON (s) s, i, n, ql, en FROM (
    SELECT x #>> '{slot,type}' s, (x #>> '{item,id}')::int i, x ->> 'name' n, x #>> '{quality,type}' ql,
      COALESCE(jsonb_typeof(x -> 'enchantments') = 'array' AND jsonb_array_length(x -> 'enchantments') > 0, false) en, o
    FROM jsonb_array_elements(CASE WHEN jsonb_typeof(q -> 'equipped_items') = 'array' THEN q -> 'equipped_items' ELSE '[]'::jsonb END)
      WITH ORDINALITY e(x, o)
    WHERE COALESCE(x #>> '{slot,type}', '') <> '' AND (x #>> '{item,id}') ~ '^[0-9]{1,9}$' AND (x #>> '{item,id}')::int > 0) r
  ORDER BY s, o DESC
$$;

CREATE OR REPLACE FUNCTION marketlens_import.forever_armory_equipped_trg() RETURNS trigger
LANGUAGE plpgsql AS $$
DECLARE current_at timestamptz;
BEGIN
  IF NEW.equipment_json IS NULL OR jsonb_typeof(NEW.equipment_json) <> 'object' THEN RETURN NEW; END IF;
  SELECT snapshot_at INTO current_at FROM marketlens_import.forever_armory_equipment_chars
    WHERE region = NEW.region AND character_id = NEW.character_id
    FOR UPDATE;
  IF current_at IS NOT NULL AND current_at > NEW.snapshot_at THEN RETURN NEW; END IF;
  INSERT INTO marketlens_import.forever_armory_equipment_chars (region, character_id, snapshot_at)
  VALUES (NEW.region, NEW.character_id, NEW.snapshot_at)
  ON CONFLICT (region, character_id) DO UPDATE SET snapshot_at = EXCLUDED.snapshot_at;
  DELETE FROM marketlens_import.forever_armory_equipped
    WHERE region = NEW.region AND character_id = NEW.character_id;
  INSERT INTO marketlens_import.forever_armory_equipped (region, character_id, slot, item_id, name, quality, enchanted)
  SELECT NEW.region, NEW.character_id, r.slot, r.item_id, r.name, r.quality, r.enchanted
  FROM marketlens_import.forever_armory_equipped_rows(NEW.equipment_json) r;
  RETURN NEW;
END $$;

DROP TRIGGER IF EXISTS forever_armory_equipped ON marketlens_import.forever_armory_snapshots;
CREATE TRIGGER forever_armory_equipped
  AFTER INSERT OR UPDATE OF equipment_json ON marketlens_import.forever_armory_snapshots
  FOR EACH ROW EXECUTE FUNCTION marketlens_import.forever_armory_equipped_trg();


-- Write-time definitions from tools/armory-slim-pg.sql; historical backfill omitted.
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
-- Shared descriptions are learned only from incoming snapshots.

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


DROP TRIGGER IF EXISTS character_armory_slim ON marketlens_import.character_armory_snapshots;
CREATE TRIGGER character_armory_slim
  BEFORE INSERT OR UPDATE OF specializations_json, equipment_json ON marketlens_import.character_armory_snapshots
  FOR EACH ROW EXECUTE FUNCTION marketlens_import.character_armory_slim_trg();

-- Write-time definitions from tools/armory-details-pg.sql; historical backfill omitted.
-- Armory snapshot extras (statistics, PvP, reputations, media, achievements) in typed tables.
--
-- character_armory_snapshots kept these Blizzard responses as JSON (~1 GB on live, reputations alone
-- ~690 MB). The character page (armory_character_model() in ArmoryCharacters.php) reads a few values of each:
--   statistics_json      health, power, power_type.name, strength/agility/stamina/intellect/armor .effective,
--                        attack_power, spell_power, melee/ranged/spell crit, dodge, parry .value
--   pvp_summary_json     pvp_rank, honorable_kills, pvp_map_statistics[].world_map.name / match_statistics
--   reputations_json     reputations[].faction.{id,name}, .standing.{name,tier,value,max,raw}
--   character_media_json assets[] avatar and main-raw
--   achievements_json    total_quantity (or the length of achievements)
-- endpoint_status_json is read by nothing.
--
-- character_armory_details holds exactly those values, one row per snapshot; reputations are parallel arrays
-- over armory_factions / armory_standings (268 factions and ~230 standing names across every character).
-- armory_details_json(d, kind) rebuilds each response's read keys in the original shape, so the page's
-- parsing is unchanged: readers select COALESCE(s.<x>_json, armory_details_json(d, '<x>')).
--
-- The BEFORE trigger character_armory_details stores the values of every incoming snapshot, then (with
-- argument 'drop') clears those six JSON columns. It fires first of the snapshot triggers (name order).
-- Writers insert snapshots with ON CONFLICT DO NOTHING or plain INSERT, so nothing needs EXCLUDED's JSON.
--
-- Run with psql -v mode=keep (store only) or -v mode=drop (also clear the JSON, existing rows in batches).




CREATE TABLE IF NOT EXISTS marketlens_import.armory_factions (
  faction_ref serial PRIMARY KEY, faction_key text NOT NULL UNIQUE, faction_id integer, name text);
CREATE TABLE IF NOT EXISTS marketlens_import.armory_standings (
  standing_ref serial PRIMARY KEY, name text NOT NULL UNIQUE);

CREATE TABLE IF NOT EXISTS marketlens_import.character_armory_details (
  source_game text NOT NULL, region text NOT NULL, character_id bigint NOT NULL, snapshot_at timestamptz NOT NULL,
  has_stats boolean NOT NULL DEFAULT false,
  health numeric, power numeric, power_type text, strength numeric, agility numeric, stamina numeric,
  intellect numeric, armor numeric, attack_power numeric, spell_power numeric,
  melee_crit numeric, ranged_crit numeric, spell_crit numeric, dodge numeric, parry numeric,
  has_pvp boolean NOT NULL DEFAULT false, pvp_rank numeric, honorable_kills numeric,
  pvp_maps text[], pvp_played numeric[], pvp_won numeric[], pvp_lost numeric[],
  has_reputations boolean NOT NULL DEFAULT false,
  rep_factions integer[], rep_standings integer[], rep_tiers numeric[], rep_values numeric[], rep_max numeric[], rep_raw numeric[],
  has_media boolean NOT NULL DEFAULT false, avatar_url text, main_raw_url text,
  achievements_total numeric,
  PRIMARY KEY (source_game, region, character_id, snapshot_at));
-- Cleared in drop mode below; it was the one NOT NULL of the six.
ALTER TABLE marketlens_import.character_armory_snapshots ALTER COLUMN endpoint_status_json DROP NOT NULL;



-- A JSON number, or NULL for anything else.
CREATE OR REPLACE FUNCTION marketlens_import.armory_num(v jsonb) RETURNS numeric
LANGUAGE sql IMMUTABLE AS $$ SELECT CASE WHEN jsonb_typeof(v) = 'number' THEN v::text::numeric END $$;

CREATE OR REPLACE FUNCTION marketlens_import.armory_faction_key(f jsonb) RETURNS text
LANGUAGE sql IMMUTABLE AS $$
  SELECT md5(coalesce('i' || (f->>'id'), '-') || E'\x1f' || coalesce('n' || (f->>'name'), '-'))
$$;

CREATE OR REPLACE FUNCTION marketlens_import.armory_details_store(p_sg text, p_rg text, p_id bigint, p_at timestamptz,
    st jsonb, pvp jsonb, rep jsonb, media jsonb, ach jsonb) RETURNS void
LANGUAGE plpgsql AS $$
DECLARE reps jsonb := CASE WHEN jsonb_typeof(rep->'reputations') = 'array' THEN rep->'reputations' ELSE '[]'::jsonb END;
        maps jsonb := CASE WHEN jsonb_typeof(pvp->'pvp_map_statistics') = 'array' THEN pvp->'pvp_map_statistics' ELSE '[]'::jsonb END;
BEGIN
  IF st IS NULL AND pvp IS NULL AND rep IS NULL AND media IS NULL AND ach IS NULL THEN RETURN; END IF;
  INSERT INTO marketlens_import.armory_factions (faction_key, faction_id, name)
  SELECT DISTINCT ON (k) k, (r#>>'{faction,id}')::integer, r#>>'{faction,name}'
  FROM jsonb_array_elements(reps) r, LATERAL (SELECT marketlens_import.armory_faction_key(r->'faction') k) kk
  WHERE NOT EXISTS (SELECT 1 FROM marketlens_import.armory_factions f WHERE f.faction_key = kk.k)
  ON CONFLICT DO NOTHING;
  INSERT INTO marketlens_import.armory_standings (name)
  SELECT DISTINCT r#>>'{standing,name}' FROM jsonb_array_elements(reps) r
  WHERE r#>>'{standing,name}' IS NOT NULL
    AND NOT EXISTS (SELECT 1 FROM marketlens_import.armory_standings s WHERE s.name = r#>>'{standing,name}')
  ON CONFLICT DO NOTHING;

  INSERT INTO marketlens_import.character_armory_details AS d VALUES (p_sg, p_rg, p_id, p_at,
    st IS NOT NULL,
    marketlens_import.armory_num(st->'health'), marketlens_import.armory_num(st->'power'), st#>>'{power_type,name}',
    marketlens_import.armory_num(st#>'{strength,effective}'), marketlens_import.armory_num(st#>'{agility,effective}'),
    marketlens_import.armory_num(st#>'{stamina,effective}'), marketlens_import.armory_num(st#>'{intellect,effective}'),
    marketlens_import.armory_num(st#>'{armor,effective}'), marketlens_import.armory_num(st->'attack_power'),
    marketlens_import.armory_num(st->'spell_power'), marketlens_import.armory_num(st#>'{melee_crit,value}'),
    marketlens_import.armory_num(st#>'{ranged_crit,value}'), marketlens_import.armory_num(st#>'{spell_crit,value}'),
    marketlens_import.armory_num(st#>'{dodge,value}'), marketlens_import.armory_num(st#>'{parry,value}'),
    pvp IS NOT NULL, marketlens_import.armory_num(pvp->'pvp_rank'), marketlens_import.armory_num(pvp->'honorable_kills'),
    (SELECT array_agg(m#>>'{world_map,name}' ORDER BY o) FROM jsonb_array_elements(maps) WITH ORDINALITY e(m, o)),
    (SELECT array_agg(marketlens_import.armory_num(m#>'{match_statistics,played}') ORDER BY o) FROM jsonb_array_elements(maps) WITH ORDINALITY e(m, o)),
    (SELECT array_agg(marketlens_import.armory_num(m#>'{match_statistics,won}') ORDER BY o) FROM jsonb_array_elements(maps) WITH ORDINALITY e(m, o)),
    (SELECT array_agg(marketlens_import.armory_num(m#>'{match_statistics,lost}') ORDER BY o) FROM jsonb_array_elements(maps) WITH ORDINALITY e(m, o)),
    rep IS NOT NULL,
    (SELECT array_agg(f.faction_ref ORDER BY o) FROM jsonb_array_elements(reps) WITH ORDINALITY e(r, o)
       LEFT JOIN marketlens_import.armory_factions f ON f.faction_key = marketlens_import.armory_faction_key(r->'faction')),
    (SELECT array_agg(s.standing_ref ORDER BY o) FROM jsonb_array_elements(reps) WITH ORDINALITY e(r, o)
       LEFT JOIN marketlens_import.armory_standings s ON s.name = r#>>'{standing,name}'),
    (SELECT array_agg(marketlens_import.armory_num(r#>'{standing,tier}') ORDER BY o) FROM jsonb_array_elements(reps) WITH ORDINALITY e(r, o)),
    (SELECT array_agg(marketlens_import.armory_num(r#>'{standing,value}') ORDER BY o) FROM jsonb_array_elements(reps) WITH ORDINALITY e(r, o)),
    (SELECT array_agg(marketlens_import.armory_num(r#>'{standing,max}') ORDER BY o) FROM jsonb_array_elements(reps) WITH ORDINALITY e(r, o)),
    (SELECT array_agg(marketlens_import.armory_num(r#>'{standing,raw}') ORDER BY o) FROM jsonb_array_elements(reps) WITH ORDINALITY e(r, o)),
    media IS NOT NULL,
    (SELECT a->>'value' FROM jsonb_array_elements(CASE WHEN jsonb_typeof(media->'assets') = 'array' THEN media->'assets' ELSE '[]' END) a WHERE a->>'key' = 'avatar' LIMIT 1),
    (SELECT a->>'value' FROM jsonb_array_elements(CASE WHEN jsonb_typeof(media->'assets') = 'array' THEN media->'assets' ELSE '[]' END) a WHERE a->>'key' = 'main-raw' LIMIT 1),
    COALESCE(marketlens_import.armory_num(ach->'total_quantity'),
             CASE WHEN jsonb_typeof(ach->'achievements') = 'array' THEN jsonb_array_length(ach->'achievements') END))
  ON CONFLICT (source_game, region, character_id, snapshot_at) DO UPDATE SET
    has_stats = d.has_stats OR EXCLUDED.has_stats,
    health = CASE WHEN EXCLUDED.has_stats THEN EXCLUDED.health ELSE d.health END,
    power = CASE WHEN EXCLUDED.has_stats THEN EXCLUDED.power ELSE d.power END,
    power_type = CASE WHEN EXCLUDED.has_stats THEN EXCLUDED.power_type ELSE d.power_type END,
    strength = CASE WHEN EXCLUDED.has_stats THEN EXCLUDED.strength ELSE d.strength END,
    agility = CASE WHEN EXCLUDED.has_stats THEN EXCLUDED.agility ELSE d.agility END,
    stamina = CASE WHEN EXCLUDED.has_stats THEN EXCLUDED.stamina ELSE d.stamina END,
    intellect = CASE WHEN EXCLUDED.has_stats THEN EXCLUDED.intellect ELSE d.intellect END,
    armor = CASE WHEN EXCLUDED.has_stats THEN EXCLUDED.armor ELSE d.armor END,
    attack_power = CASE WHEN EXCLUDED.has_stats THEN EXCLUDED.attack_power ELSE d.attack_power END,
    spell_power = CASE WHEN EXCLUDED.has_stats THEN EXCLUDED.spell_power ELSE d.spell_power END,
    melee_crit = CASE WHEN EXCLUDED.has_stats THEN EXCLUDED.melee_crit ELSE d.melee_crit END,
    ranged_crit = CASE WHEN EXCLUDED.has_stats THEN EXCLUDED.ranged_crit ELSE d.ranged_crit END,
    spell_crit = CASE WHEN EXCLUDED.has_stats THEN EXCLUDED.spell_crit ELSE d.spell_crit END,
    dodge = CASE WHEN EXCLUDED.has_stats THEN EXCLUDED.dodge ELSE d.dodge END,
    parry = CASE WHEN EXCLUDED.has_stats THEN EXCLUDED.parry ELSE d.parry END,
    has_pvp = d.has_pvp OR EXCLUDED.has_pvp,
    pvp_rank = CASE WHEN EXCLUDED.has_pvp THEN EXCLUDED.pvp_rank ELSE d.pvp_rank END,
    honorable_kills = CASE WHEN EXCLUDED.has_pvp THEN EXCLUDED.honorable_kills ELSE d.honorable_kills END,
    pvp_maps = CASE WHEN EXCLUDED.has_pvp THEN EXCLUDED.pvp_maps ELSE d.pvp_maps END,
    pvp_played = CASE WHEN EXCLUDED.has_pvp THEN EXCLUDED.pvp_played ELSE d.pvp_played END,
    pvp_won = CASE WHEN EXCLUDED.has_pvp THEN EXCLUDED.pvp_won ELSE d.pvp_won END,
    pvp_lost = CASE WHEN EXCLUDED.has_pvp THEN EXCLUDED.pvp_lost ELSE d.pvp_lost END,
    has_reputations = d.has_reputations OR EXCLUDED.has_reputations,
    rep_factions = CASE WHEN EXCLUDED.has_reputations THEN EXCLUDED.rep_factions ELSE d.rep_factions END,
    rep_standings = CASE WHEN EXCLUDED.has_reputations THEN EXCLUDED.rep_standings ELSE d.rep_standings END,
    rep_tiers = CASE WHEN EXCLUDED.has_reputations THEN EXCLUDED.rep_tiers ELSE d.rep_tiers END,
    rep_values = CASE WHEN EXCLUDED.has_reputations THEN EXCLUDED.rep_values ELSE d.rep_values END,
    rep_max = CASE WHEN EXCLUDED.has_reputations THEN EXCLUDED.rep_max ELSE d.rep_max END,
    rep_raw = CASE WHEN EXCLUDED.has_reputations THEN EXCLUDED.rep_raw ELSE d.rep_raw END,
    has_media = d.has_media OR EXCLUDED.has_media,
    avatar_url = CASE WHEN EXCLUDED.has_media THEN EXCLUDED.avatar_url ELSE d.avatar_url END,
    main_raw_url = CASE WHEN EXCLUDED.has_media THEN EXCLUDED.main_raw_url ELSE d.main_raw_url END,
    achievements_total = COALESCE(EXCLUDED.achievements_total, d.achievements_total);
END $$;

-- The read keys of one response, in its original shape; NULL where the snapshot had no such response.
CREATE OR REPLACE FUNCTION marketlens_import.armory_details_json(d marketlens_import.character_armory_details, kind text)
RETURNS jsonb LANGUAGE sql STABLE AS $$
  SELECT CASE
    WHEN d.source_game IS NULL THEN NULL
    WHEN kind = 'statistics' THEN CASE WHEN d.has_stats THEN jsonb_strip_nulls(jsonb_build_object(
      'health', d.health, 'power', d.power,
      'power_type', CASE WHEN d.power_type IS NOT NULL THEN jsonb_build_object('name', d.power_type) END,
      'strength', jsonb_build_object('effective', d.strength), 'agility', jsonb_build_object('effective', d.agility),
      'stamina', jsonb_build_object('effective', d.stamina), 'intellect', jsonb_build_object('effective', d.intellect),
      'armor', jsonb_build_object('effective', d.armor), 'attack_power', d.attack_power, 'spell_power', d.spell_power,
      'melee_crit', jsonb_build_object('value', d.melee_crit), 'ranged_crit', jsonb_build_object('value', d.ranged_crit),
      'spell_crit', jsonb_build_object('value', d.spell_crit), 'dodge', jsonb_build_object('value', d.dodge),
      'parry', jsonb_build_object('value', d.parry))) END
    WHEN kind = 'pvp_summary' THEN CASE WHEN d.has_pvp THEN jsonb_strip_nulls(jsonb_build_object(
      'pvp_rank', d.pvp_rank, 'honorable_kills', d.honorable_kills,
      'pvp_map_statistics', (SELECT jsonb_agg(jsonb_build_object('world_map', jsonb_build_object('name', d.pvp_maps[i]),
          'match_statistics', jsonb_build_object('played', d.pvp_played[i], 'won', d.pvp_won[i], 'lost', d.pvp_lost[i])) ORDER BY i)
        FROM generate_subscripts(d.pvp_maps, 1) i))) END
    WHEN kind = 'reputations' THEN CASE WHEN d.has_reputations THEN jsonb_build_object('reputations', COALESCE((
      SELECT jsonb_agg(jsonb_strip_nulls(jsonb_build_object(
          'faction', jsonb_build_object('id', f.faction_id, 'name', f.name),
          'standing', jsonb_build_object('name', s.name, 'tier', d.rep_tiers[i], 'value', d.rep_values[i],
                                         'max', d.rep_max[i], 'raw', d.rep_raw[i]))) ORDER BY i)
      FROM generate_subscripts(d.rep_factions, 1) i
      LEFT JOIN marketlens_import.armory_factions f ON f.faction_ref = d.rep_factions[i]
      LEFT JOIN marketlens_import.armory_standings s ON s.standing_ref = d.rep_standings[i]), '[]'::jsonb)) END
    WHEN kind = 'character_media' THEN CASE WHEN d.has_media THEN jsonb_build_object('assets', COALESCE((
      SELECT jsonb_agg(jsonb_build_object('key', k, 'value', v))
      FROM (VALUES ('avatar', d.avatar_url), ('main-raw', d.main_raw_url)) a(k, v) WHERE v IS NOT NULL), '[]'::jsonb)) END
    WHEN kind = 'achievements' THEN CASE WHEN d.achievements_total IS NOT NULL
      THEN jsonb_build_object('total_quantity', d.achievements_total) END
  END
$$;

CREATE OR REPLACE FUNCTION marketlens_import.character_armory_details_trg() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
  IF TG_OP = 'DELETE' THEN
    DELETE FROM marketlens_import.character_armory_details
    WHERE (source_game, region, character_id, snapshot_at) = (OLD.source_game, OLD.region, OLD.character_id, OLD.snapshot_at);
    RETURN OLD;
  END IF;
  PERFORM marketlens_import.armory_details_store(NEW.source_game, NEW.region, NEW.character_id, NEW.snapshot_at,
    NEW.statistics_json, NEW.pvp_summary_json, NEW.reputations_json, NEW.character_media_json, NEW.achievements_json);
  IF TG_ARGV[0] = 'drop' THEN
    NEW.statistics_json := NULL; NEW.pvp_summary_json := NULL; NEW.reputations_json := NULL;
    NEW.character_media_json := NULL; NEW.achievements_json := NULL; NEW.endpoint_status_json := NULL;
  END IF;
  RETURN NEW;
END $$;


DROP TRIGGER IF EXISTS character_armory_details ON marketlens_import.character_armory_snapshots;
CREATE TRIGGER character_armory_details
  BEFORE INSERT OR UPDATE OF statistics_json, pvp_summary_json, reputations_json, character_media_json, achievements_json, endpoint_status_json
  ON marketlens_import.character_armory_snapshots
  FOR EACH ROW EXECUTE FUNCTION marketlens_import.character_armory_details_trg('drop');
DROP TRIGGER IF EXISTS character_armory_details_delete ON marketlens_import.character_armory_snapshots;
CREATE TRIGGER character_armory_details_delete AFTER DELETE ON marketlens_import.character_armory_snapshots
  FOR EACH ROW EXECUTE FUNCTION marketlens_import.character_armory_details_trg('drop');

-- Write-time definitions from tools/armory-typed-pg.sql; historical backfill omitted.
-- Typed copies of the Armory snapshot data the character pages show, so the raw Blizzard responses can go.
--
-- character_armory_snapshots used to keep every response verbatim. Pages read only a little of it:
--   equipment_json   -> character_armory_gear (one row per worn item) + armory_item_variants (each distinct
--                       tooltip once: item, name, quality, type, stat lines; thousands of characters share one)
--   professions_json -> character_armory_profession_tiers (every tier, so the page's first tier and the
--                       aggregate tables' max/sum both come from it)
--   profile_json     -> character_armory_titles; the snapshot keeps only last_login_timestamp
--                       (tools/home-observations-pg.sql reads it)
--   appearance_json  -> nothing reads it
-- character_armory_equipped and character_armory_professions (tools/armory-equipment-pg.sql,
-- tools/armory-professions-pg.sql) are filled here too: their AFTER triggers would only ever see NULL now.
--
-- The trigger character_armory_typed runs BEFORE INSERT OR UPDATE, after character_armory_slim (triggers of
-- one kind fire in name order), so slim still sees the raw equipment. Typed rows hold each character's
-- newest snapshot (guards: character_armory_equipment_chars / character_armory_profession_chars / titles).
-- A row arriving without the data (an already-slimmed copy) leaves the typed rows alone.
--
-- armory_typed_config.drop_raw: false = fill typed tables only; true = also drop the raw columns on write.
-- armory_typed_equipment_json() / armory_typed_professions_json() / armory_typed_profile_json() rebuild
-- the shapes from the typed rows, for anything that copies snapshots between databases.
--
-- Idempotent. Run with psql -f (autocommit): the backfill commits per batch.



CREATE TABLE IF NOT EXISTS marketlens_import.armory_typed_config (
  id boolean PRIMARY KEY DEFAULT true CHECK (id), drop_raw boolean NOT NULL DEFAULT false);
INSERT INTO marketlens_import.armory_typed_config DEFAULT VALUES ON CONFLICT DO NOTHING;

CREATE TABLE IF NOT EXISTS marketlens_import.armory_item_variants (
  variant_id bigserial PRIMARY KEY,
  variant_key text NOT NULL UNIQUE,
  item_id integer NOT NULL, name text, quality text, inventory_type text, subclass text,
  lines text[] NOT NULL);

CREATE TABLE IF NOT EXISTS marketlens_import.character_armory_gear (
  source_game text NOT NULL, region text NOT NULL, character_id bigint NOT NULL,
  ord smallint NOT NULL, slot_type text, slot_name text, item_id integer NOT NULL,
  variant_id bigint NOT NULL, ilvl integer, enchants text[] NOT NULL,
  PRIMARY KEY (source_game, region, character_id, ord));

CREATE TABLE IF NOT EXISTS marketlens_import.character_armory_profession_tiers (
  source_game text NOT NULL, region text NOT NULL, character_id bigint NOT NULL,
  kind text NOT NULL, p_ord smallint NOT NULL, t_ord smallint NOT NULL,
  profession text, tier text, skill integer, max_skill integer, recipes integer NOT NULL,
  PRIMARY KEY (source_game, region, character_id, kind, p_ord, t_ord));

CREATE TABLE IF NOT EXISTS marketlens_import.character_armory_titles (
  source_game text NOT NULL, region text NOT NULL, character_id bigint NOT NULL,
  snapshot_at timestamptz NOT NULL, title text,
  PRIMARY KEY (source_game, region, character_id));

CREATE OR REPLACE FUNCTION marketlens_import.armory_int(v text) RETURNS integer
LANGUAGE sql IMMUTABLE AS $$ SELECT CASE WHEN v ~ '^-?[0-9]{1,9}$' THEN v::integer END $$;

-- One row per worn item, in response order, with the tooltip lines the character page shows.
CREATE OR REPLACE FUNCTION marketlens_import.armory_gear_rows(q jsonb)
RETURNS TABLE (ord smallint, slot_type text, slot_name text, item_id integer, name text, quality text,
               inventory_type text, subclass text, ilvl integer, lines text[], enchants text[])
LANGUAGE sql IMMUTABLE AS $$
  SELECT o::smallint, x #>> '{slot,type}', x #>> '{slot,name}',
         COALESCE(marketlens_import.armory_int(x #>> '{item,id}'), 0), x ->> 'name', x #>> '{quality,type}',
         x #>> '{inventory_type,name}', x #>> '{item_subclass,name}', marketlens_import.armory_int(x #>> '{level,value}'),
         ARRAY(SELECT l FROM (
                 SELECT 0 g, 0 n, x #>> '{armor,display,display_string}' l
                 UNION ALL SELECT 1, n, st #>> '{display,display_string}'
                   FROM jsonb_array_elements(CASE WHEN jsonb_typeof(x -> 'stats') = 'array' THEN x -> 'stats' ELSE '[]'::jsonb END)
                     WITH ORDINALITY s(st, n)
                 UNION ALL SELECT 2, n, sp ->> 'description'
                   FROM jsonb_array_elements(CASE WHEN jsonb_typeof(x -> 'spells') = 'array' THEN x -> 'spells' ELSE '[]'::jsonb END)
                     WITH ORDINALITY s(sp, n)) t
               WHERE COALESCE(l, '') <> '' ORDER BY g, n),
         ARRAY(SELECT COALESCE(en ->> 'display_string', '')
               FROM jsonb_array_elements(CASE WHEN jsonb_typeof(x -> 'enchantments') = 'array' THEN x -> 'enchantments' ELSE '[]'::jsonb END)
                 WITH ORDINALITY s(en, n) ORDER BY n)
  FROM jsonb_array_elements(CASE WHEN jsonb_typeof(q -> 'equipped_items') = 'array' THEN q -> 'equipped_items' ELSE '[]'::jsonb END)
    WITH ORDINALITY e(x, o)
$$;

CREATE OR REPLACE FUNCTION marketlens_import.armory_profession_tier_rows(p jsonb)
RETURNS TABLE (kind text, p_ord smallint, t_ord smallint, profession text, tier text, skill integer, max_skill integer, recipes integer)
LANGUAGE sql IMMUTABLE AS $$
  SELECT k.kind, e.o::smallint, COALESCE(t.o, 0)::smallint, e.x #>> '{profession,name}', t.r #>> '{tier,name}',
         marketlens_import.armory_int(t.r ->> 'skill_points'), marketlens_import.armory_int(t.r ->> 'max_skill_points'),
         CASE WHEN jsonb_typeof(t.r -> 'known_recipes') = 'array' THEN jsonb_array_length(t.r -> 'known_recipes') ELSE 0 END
  FROM (VALUES ('primaries', 'primary'), ('secondaries', 'secondary')) k(field, kind)
  CROSS JOIN LATERAL jsonb_array_elements(CASE WHEN jsonb_typeof(p -> k.field) = 'array' THEN p -> k.field ELSE '[]'::jsonb END)
    WITH ORDINALITY e(x, o)
  LEFT JOIN LATERAL jsonb_array_elements(CASE WHEN jsonb_typeof(e.x -> 'tiers') = 'array' THEN e.x -> 'tiers' ELSE '[]'::jsonb END)
    WITH ORDINALITY t(r, o) ON true
$$;

CREATE OR REPLACE FUNCTION marketlens_import.armory_variant_key(item_id integer, name text, quality text,
  inventory_type text, subclass text, lines text[]) RETURNS text
LANGUAGE sql IMMUTABLE AS $$
  SELECT md5(concat_ws(chr(1), item_id::text, COALESCE(name, chr(3)), COALESCE(quality, chr(3)), COALESCE(inventory_type, chr(3)),
                        COALESCE(subclass, chr(3)), array_to_string(lines, chr(2), chr(3))))
$$;

-- Fill one character's equipment rows from a response, if it is at least as new as what is stored.
CREATE OR REPLACE FUNCTION marketlens_import.armory_fill_equipment(sg text, rg text, cid bigint, at timestamptz, q jsonb)
RETURNS void LANGUAGE plpgsql AS $$
DECLARE current_at timestamptz;
BEGIN
  IF q IS NULL OR jsonb_typeof(q) <> 'object' THEN RETURN; END IF;
  SELECT snapshot_at INTO current_at FROM marketlens_import.character_armory_equipment_chars
    WHERE source_game = sg AND region = rg AND character_id = cid FOR UPDATE;
  IF current_at IS NOT NULL AND current_at > at THEN RETURN; END IF;
  INSERT INTO marketlens_import.character_armory_equipment_chars (source_game, region, character_id, snapshot_at)
  VALUES (sg, rg, cid, at)
  ON CONFLICT (source_game, region, character_id) DO UPDATE SET snapshot_at = EXCLUDED.snapshot_at;
  DELETE FROM marketlens_import.character_armory_equipped WHERE source_game = sg AND region = rg AND character_id = cid;
  INSERT INTO marketlens_import.character_armory_equipped (source_game, region, character_id, slot, item_id)
  SELECT sg, rg, cid, r.slot, r.item_id FROM marketlens_import.armory_equipped_rows(q) r;

  INSERT INTO marketlens_import.armory_item_variants (variant_key, item_id, name, quality, inventory_type, subclass, lines)
  SELECT DISTINCT ON (k) k, g.item_id, g.name, g.quality, g.inventory_type, g.subclass, g.lines
  FROM marketlens_import.armory_gear_rows(q) g, marketlens_import.armory_variant_key(g.item_id, g.name, g.quality, g.inventory_type, g.subclass, g.lines) k
  ON CONFLICT (variant_key) DO NOTHING;
  DELETE FROM marketlens_import.character_armory_gear WHERE source_game = sg AND region = rg AND character_id = cid;
  INSERT INTO marketlens_import.character_armory_gear
    (source_game, region, character_id, ord, slot_type, slot_name, item_id, variant_id, ilvl, enchants)
  SELECT sg, rg, cid, g.ord, g.slot_type, g.slot_name, g.item_id, v.variant_id, g.ilvl, g.enchants
  FROM marketlens_import.armory_gear_rows(q) g
  JOIN marketlens_import.armory_item_variants v
    ON v.variant_key = marketlens_import.armory_variant_key(g.item_id, g.name, g.quality, g.inventory_type, g.subclass, g.lines);
END $$;

CREATE OR REPLACE FUNCTION marketlens_import.armory_fill_professions(sg text, rg text, cid bigint, at timestamptz, p jsonb)
RETURNS void LANGUAGE plpgsql AS $$
DECLARE current_at timestamptz;
BEGIN
  IF p IS NULL OR jsonb_typeof(p) <> 'object' THEN RETURN; END IF;
  SELECT snapshot_at INTO current_at FROM marketlens_import.character_armory_profession_chars
    WHERE source_game = sg AND region = rg AND character_id = cid FOR UPDATE;
  IF current_at IS NOT NULL AND current_at > at THEN RETURN; END IF;
  INSERT INTO marketlens_import.character_armory_profession_chars (source_game, region, character_id, snapshot_at)
  VALUES (sg, rg, cid, at)
  ON CONFLICT (source_game, region, character_id) DO UPDATE SET snapshot_at = EXCLUDED.snapshot_at;
  DELETE FROM marketlens_import.character_armory_professions WHERE source_game = sg AND region = rg AND character_id = cid;
  INSERT INTO marketlens_import.character_armory_professions
    (source_game, region, character_id, kind, profession, skill, max_skill, known_recipes)
  SELECT sg, rg, cid, r.kind, r.profession, r.skill, r.max_skill, r.known_recipes
  FROM marketlens_import.armory_profession_rows(p) r;
  DELETE FROM marketlens_import.character_armory_profession_tiers WHERE source_game = sg AND region = rg AND character_id = cid;
  INSERT INTO marketlens_import.character_armory_profession_tiers
    (source_game, region, character_id, kind, p_ord, t_ord, profession, tier, skill, max_skill, recipes)
  SELECT sg, rg, cid, r.kind, r.p_ord, r.t_ord, r.profession, r.tier, r.skill, r.max_skill, r.recipes
  FROM marketlens_import.armory_profession_tier_rows(p) r;
END $$;

CREATE OR REPLACE FUNCTION marketlens_import.armory_fill_title(sg text, rg text, cid bigint, at timestamptz, pr jsonb)
RETURNS void LANGUAGE sql AS $$
  INSERT INTO marketlens_import.character_armory_titles (source_game, region, character_id, snapshot_at, title)
  SELECT sg, rg, cid, at, pr #>> '{active_title,display_string}'
  WHERE pr IS NOT NULL AND jsonb_typeof(pr) = 'object' AND (pr ? 'active_title' OR pr ? 'name')
  ON CONFLICT (source_game, region, character_id) DO UPDATE SET snapshot_at = EXCLUDED.snapshot_at, title = EXCLUDED.title
  WHERE character_armory_titles.snapshot_at <= EXCLUDED.snapshot_at
$$;

-- The response shapes, rebuilt from the typed rows (enough for every trigger here and in armory-slim-pg.sql).
CREATE OR REPLACE FUNCTION marketlens_import.armory_typed_equipment_json(sg text, rg text, cid bigint) RETURNS jsonb
LANGUAGE sql STABLE AS $$
  SELECT CASE WHEN c.character_id IS NULL THEN NULL ELSE jsonb_build_object('equipped_items', COALESCE((
    SELECT jsonb_agg(jsonb_strip_nulls(jsonb_build_object(
             'slot', jsonb_build_object('type', g.slot_type, 'name', g.slot_name),
             'item', jsonb_build_object('id', g.item_id), 'name', v.name,
             'quality', jsonb_build_object('type', v.quality),
             'level', CASE WHEN g.ilvl IS NOT NULL THEN jsonb_build_object('value', g.ilvl) END,
             'inventory_type', jsonb_build_object('name', v.inventory_type),
             'item_subclass', jsonb_build_object('name', v.subclass),
             'stats', (SELECT jsonb_agg(jsonb_build_object('display', jsonb_build_object('display_string', l)) ORDER BY n)
                       FROM unnest(v.lines) WITH ORDINALITY u(l, n)),
             'enchantments', (SELECT jsonb_agg(jsonb_build_object('display_string', en) ORDER BY n)
                              FROM unnest(g.enchants) WITH ORDINALITY u(en, n)))) ORDER BY g.ord)
    FROM marketlens_import.character_armory_gear g JOIN marketlens_import.armory_item_variants v USING (variant_id)
    WHERE g.source_game = sg AND g.region = rg AND g.character_id = cid), '[]'::jsonb)) END
  FROM (SELECT sg) x LEFT JOIN marketlens_import.character_armory_equipment_chars c
    ON c.source_game = sg AND c.region = rg AND c.character_id = cid
$$;

CREATE OR REPLACE FUNCTION marketlens_import.armory_typed_professions_json(sg text, rg text, cid bigint) RETURNS jsonb
LANGUAGE sql STABLE AS $$
  SELECT CASE WHEN c.character_id IS NULL THEN NULL ELSE jsonb_build_object(
    'primaries', COALESCE((SELECT jsonb_agg(p ORDER BY p_ord) FROM (
       SELECT p_ord, jsonb_strip_nulls(jsonb_build_object('profession', jsonb_build_object('name', max(profession)),
         'tiers', COALESCE(jsonb_agg(jsonb_strip_nulls(jsonb_build_object('tier', jsonb_build_object('name', tier),
           'skill_points', skill, 'max_skill_points', max_skill,
           'known_recipes', (SELECT COALESCE(jsonb_agg('{}'::jsonb), '[]'::jsonb) FROM generate_series(1, recipes))))
           ORDER BY t_ord) FILTER (WHERE t_ord > 0), '[]'::jsonb))) p
       FROM marketlens_import.character_armory_profession_tiers
       WHERE source_game = sg AND region = rg AND character_id = cid AND kind = 'primary' GROUP BY p_ord) x), '[]'::jsonb),
    'secondaries', COALESCE((SELECT jsonb_agg(p ORDER BY p_ord) FROM (
       SELECT p_ord, jsonb_strip_nulls(jsonb_build_object('profession', jsonb_build_object('name', max(profession)),
         'tiers', COALESCE(jsonb_agg(jsonb_strip_nulls(jsonb_build_object('tier', jsonb_build_object('name', tier),
           'skill_points', skill, 'max_skill_points', max_skill,
           'known_recipes', (SELECT COALESCE(jsonb_agg('{}'::jsonb), '[]'::jsonb) FROM generate_series(1, recipes))))
           ORDER BY t_ord) FILTER (WHERE t_ord > 0), '[]'::jsonb))) p
       FROM marketlens_import.character_armory_profession_tiers
       WHERE source_game = sg AND region = rg AND character_id = cid AND kind = 'secondary' GROUP BY p_ord) x), '[]'::jsonb)) END
  FROM (SELECT sg) x LEFT JOIN marketlens_import.character_armory_profession_chars c
    ON c.source_game = sg AND c.region = rg AND c.character_id = cid
$$;

CREATE OR REPLACE FUNCTION marketlens_import.armory_typed_profile_json(sg text, rg text, cid bigint, pr jsonb) RETURNS jsonb
LANGUAGE sql STABLE AS $$
  SELECT COALESCE(pr, '{}'::jsonb) || COALESCE((SELECT jsonb_build_object('active_title', jsonb_build_object('display_string', t.title))
    FROM marketlens_import.character_armory_titles t
    WHERE t.source_game = sg AND t.region = rg AND t.character_id = cid AND t.title IS NOT NULL
      AND NOT (COALESCE(pr, '{}'::jsonb) ? 'active_title')), '{}'::jsonb)
$$;

CREATE OR REPLACE FUNCTION marketlens_import.character_armory_typed_trg() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
  PERFORM marketlens_import.armory_fill_equipment(NEW.source_game, NEW.region, NEW.character_id, NEW.snapshot_at, NEW.equipment_json);
  PERFORM marketlens_import.armory_fill_professions(NEW.source_game, NEW.region, NEW.character_id, NEW.snapshot_at, NEW.professions_json);
  PERFORM marketlens_import.armory_fill_title(NEW.source_game, NEW.region, NEW.character_id, NEW.snapshot_at, NEW.profile_json);
  IF (SELECT drop_raw FROM marketlens_import.armory_typed_config) THEN
    NEW.equipment_json := NULL;
    NEW.professions_json := NULL;
    NEW.appearance_json := NULL;
    NEW.profile_json := jsonb_strip_nulls(jsonb_build_object('last_login_timestamp', NEW.profile_json -> 'last_login_timestamp'));
  END IF;
  RETURN NEW;
END $$;


DROP TRIGGER IF EXISTS character_armory_equipped ON marketlens_import.character_armory_snapshots;
DROP TRIGGER IF EXISTS character_armory_professions ON marketlens_import.character_armory_snapshots;
DROP TRIGGER IF EXISTS character_armory_typed ON marketlens_import.character_armory_snapshots;
CREATE TRIGGER character_armory_typed BEFORE INSERT OR UPDATE ON marketlens_import.character_armory_snapshots
  FOR EACH ROW EXECUTE FUNCTION marketlens_import.character_armory_typed_trg();

-- Write-time definitions from tools/forever-armory-typed-pg.sql; historical backfill omitted.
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


DROP TRIGGER IF EXISTS forever_armory_equipped ON marketlens_import.forever_armory_snapshots;
DROP TRIGGER IF EXISTS forever_armory_typed ON marketlens_import.forever_armory_snapshots;
CREATE TRIGGER forever_armory_typed BEFORE INSERT OR UPDATE ON marketlens_import.forever_armory_snapshots
  FOR EACH ROW EXECUTE FUNCTION marketlens_import.forever_armory_typed_trg();

-- Write-time definitions from tools/armory-builds-pg.sql; historical backfill omitted.
-- Armory talent builds in typed tables instead of character_armory_slim.specializations JSON.
--
-- character_armory_slim.specializations (tools/armory-slim-pg.sql) held the shown loadout as JSON:
-- ~3.4 KB per character, mostly talent and spell names repeated on every row. Now:
--   armory_talent_refs          one row per distinct (talent id, talent name, spell id, spell name)
--   character_armory_builds     one row per slim snapshot: the active spec, the loadout's tree names and
--                               parallel arrays with one element per talent, in the response's order.
--                               descriptions holds a talent's own tooltip text only for the ~15% of uses
--                               whose numbers Blizzard computes from the character's stats (the rest use
--                               the shared armory_talent_text); it stays on the row, where lz4 compresses
--                               it, because ~2/3 of those texts are unique to one character.
--
-- Worn gear: character_armory_slim.equipment duplicated character_armory_gear + armory_item_variants
-- (tools/armory-typed-pg.sql), which the snapshot trigger fills for every snapshot that carries equipment.
-- The trigger below drops the slim gear copy of any character that has typed gear; pages read the typed rows.
--
-- A BEFORE trigger on character_armory_slim stores every incoming specializations copy here and sets the
-- column to NULL, but only after armory_build_json() rebuilds exactly the same JSON from the typed rows; a
-- copy that does not rebuild exactly keeps its JSON. Readers use
-- COALESCE(slim.specializations, armory_build_json(...)), so every writer (the snapshot trigger,
-- tools/push-armory-pg.py) is unchanged.
--
-- Idempotent; run with psql -f (autocommit): the backfill commits per batch.



CREATE TABLE IF NOT EXISTS marketlens_import.armory_talent_refs (
  ref_id serial PRIMARY KEY,
  ref_key text NOT NULL UNIQUE,
  talent_id integer, talent_name text, spell_id integer, spell_name text);


-- trees: 0 class, 1 spec, 2 hero. NULL array elements are keys the response did not carry.
CREATE TABLE IF NOT EXISTS marketlens_import.character_armory_builds (
  source_game text NOT NULL, region text NOT NULL, character_id bigint NOT NULL, snapshot_at timestamptz NOT NULL,
  active_spec_id integer, active_spec_name text,
  has_spec boolean NOT NULL, spec_id integer,
  has_loadout boolean NOT NULL, loadout_active boolean, class_tree text, hero_tree text,
  trees smallint[] NOT NULL, entries integer[] NOT NULL, refs integer[] NOT NULL,
  ranks smallint[] NOT NULL, default_points smallint[] NOT NULL, descriptions text[] NOT NULL,
  PRIMARY KEY (source_game, region, character_id, snapshot_at));



ALTER TABLE marketlens_import.character_armory_builds ALTER COLUMN descriptions SET COMPRESSION lz4;

-- One talent's identity: ids and names, NULLs kept distinct from empty strings.
CREATE OR REPLACE FUNCTION marketlens_import.armory_talent_ref_key(x jsonb) RETURNS text
LANGUAGE sql IMMUTABLE AS $$
  SELECT md5(concat_ws(E'', coalesce('i' || (x#>>'{tooltip,talent,id}'), '-'), coalesce('n' || (x#>>'{tooltip,talent,name}'), '-'),
    coalesce('s' || (x#>>'{tooltip,spell_tooltip,spell,id}'), '-'), coalesce('m' || (x#>>'{tooltip,spell_tooltip,spell,name}'), '-')))
$$;

-- The talents of one slim specializations copy, one row each, in the order the JSON lists them.
CREATE OR REPLACE FUNCTION marketlens_import.armory_build_talents(s jsonb)
RETURNS TABLE (tree smallint, o bigint, x jsonb) LANGUAGE sql IMMUTABLE AS $$
  SELECT v.tree::smallint, e.o, e.x
  FROM (VALUES (0, 'selected_class_talents'), (1, 'selected_spec_talents'), (2, 'selected_hero_talents')) v(tree, k),
       LATERAL jsonb_array_elements(CASE WHEN jsonb_typeof(s#>ARRAY['specializations', '0', 'loadouts', '0', v.k]) = 'array'
                                         THEN s#>ARRAY['specializations', '0', 'loadouts', '0', v.k] ELSE '[]'::jsonb END)
         WITH ORDINALITY e(x, o)
$$;

-- Store one slim specializations copy as typed rows (replacing what that snapshot had).
CREATE OR REPLACE FUNCTION marketlens_import.armory_build_store(p_sg text, p_rg text, p_id bigint, p_at timestamptz, s jsonb)
RETURNS void LANGUAGE plpgsql AS $$
DECLARE sp jsonb := s#>'{specializations,0}'; l jsonb := s#>'{specializations,0,loadouts,0}';
BEGIN
  INSERT INTO marketlens_import.armory_talent_refs (ref_key, talent_id, talent_name, spell_id, spell_name)
  SELECT DISTINCT ON (k) k, (t.x#>>'{tooltip,talent,id}')::integer, t.x#>>'{tooltip,talent,name}',
         (t.x#>>'{tooltip,spell_tooltip,spell,id}')::integer, t.x#>>'{tooltip,spell_tooltip,spell,name}'
  FROM marketlens_import.armory_build_talents(s) t, LATERAL (SELECT marketlens_import.armory_talent_ref_key(t.x) k) kk
  WHERE NOT EXISTS (SELECT 1 FROM marketlens_import.armory_talent_refs r WHERE r.ref_key = kk.k)
  ON CONFLICT DO NOTHING;

  INSERT INTO marketlens_import.character_armory_builds AS b
  SELECT p_sg, p_rg, p_id, p_at,
         (s#>>'{active_specialization,id}')::integer, s#>>'{active_specialization,name}',
         sp IS NOT NULL, (sp#>>'{specialization,id}')::integer,
         l IS NOT NULL, (l->>'is_active')::boolean,
         l#>>'{selected_class_talent_tree,name}', l#>>'{selected_hero_talent_tree,name}',
         COALESCE(array_agg(t.tree ORDER BY t.tree, t.o), '{}'),
         COALESCE(array_agg((t.x->>'id')::integer ORDER BY t.tree, t.o), '{}'),
         COALESCE(array_agg((SELECT r.ref_id FROM marketlens_import.armory_talent_refs r
                             WHERE r.ref_key = marketlens_import.armory_talent_ref_key(t.x)) ORDER BY t.tree, t.o), '{}'),
         COALESCE(array_agg((t.x->>'rank')::smallint ORDER BY t.tree, t.o), '{}'),
         COALESCE(array_agg((t.x->>'default_points')::smallint ORDER BY t.tree, t.o), '{}'),
         COALESCE(array_agg(t.x#>>'{tooltip,spell_tooltip,description}' ORDER BY t.tree, t.o), '{}')
  FROM marketlens_import.armory_build_talents(s) t
  ON CONFLICT (source_game, region, character_id, snapshot_at) DO UPDATE SET
    active_spec_id = EXCLUDED.active_spec_id, active_spec_name = EXCLUDED.active_spec_name,
    has_spec = EXCLUDED.has_spec, spec_id = EXCLUDED.spec_id, has_loadout = EXCLUDED.has_loadout,
    loadout_active = EXCLUDED.loadout_active, class_tree = EXCLUDED.class_tree, hero_tree = EXCLUDED.hero_tree,
    trees = EXCLUDED.trees, entries = EXCLUDED.entries, refs = EXCLUDED.refs, ranks = EXCLUDED.ranks,
    default_points = EXCLUDED.default_points, descriptions = EXCLUDED.descriptions;
END $$;

-- The slim specializations JSON of one stored build, exactly as tools/armory-slim-pg.sql shaped it.
CREATE OR REPLACE FUNCTION marketlens_import.armory_build_tree_json(b marketlens_import.character_armory_builds, p_tree smallint)
RETURNS jsonb LANGUAGE sql STABLE AS $$
  SELECT COALESCE(jsonb_agg(jsonb_build_object(
      'id', b.entries[i], 'rank', b.ranks[i], 'default_points', b.default_points[i],
      'tooltip', jsonb_build_object(
        'talent', jsonb_build_object('id', r.talent_id, 'name', r.talent_name),
        'spell_tooltip', jsonb_build_object(
          'spell', jsonb_build_object('id', r.spell_id, 'name', r.spell_name),
          'description', b.descriptions[i]))) ORDER BY i), '[]'::jsonb)
  FROM generate_subscripts(b.trees, 1) i
  LEFT JOIN marketlens_import.armory_talent_refs r ON r.ref_id = b.refs[i]
  WHERE b.trees[i] = p_tree
$$;

CREATE OR REPLACE FUNCTION marketlens_import.armory_build_json(b marketlens_import.character_armory_builds)
RETURNS jsonb LANGUAGE sql STABLE AS $$
  SELECT CASE WHEN b.source_game IS NULL THEN NULL ELSE jsonb_strip_nulls(jsonb_build_object(
    'active_specialization', jsonb_build_object('id', b.active_spec_id, 'name', b.active_spec_name),
    'specializations', CASE WHEN NOT b.has_spec THEN '[]'::jsonb ELSE jsonb_build_array(jsonb_build_object(
      'specialization', jsonb_build_object('id', b.spec_id),
      'loadouts', CASE WHEN NOT b.has_loadout THEN '[]'::jsonb ELSE jsonb_build_array(jsonb_build_object(
        'is_active', b.loadout_active,
        'selected_class_talent_tree', jsonb_build_object('name', b.class_tree),
        'selected_hero_talent_tree', jsonb_build_object('name', b.hero_tree),
        'selected_class_talents', marketlens_import.armory_build_tree_json(b, 0::smallint),
        'selected_spec_talents', marketlens_import.armory_build_tree_json(b, 1::smallint),
        'selected_hero_talents', marketlens_import.armory_build_tree_json(b, 2::smallint))) END)) END)) END
$$;

CREATE OR REPLACE FUNCTION marketlens_import.armory_build_json(p_sg text, p_rg text, p_id bigint, p_at timestamptz)
RETURNS jsonb LANGUAGE sql STABLE AS $$
  SELECT marketlens_import.armory_build_json(b) FROM marketlens_import.character_armory_builds b
  WHERE (b.source_game, b.region, b.character_id, b.snapshot_at) = (p_sg, p_rg, p_id, p_at)
$$;

CREATE OR REPLACE FUNCTION marketlens_import.character_armory_slim_builds_trg() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
  IF TG_OP = 'DELETE' THEN
    DELETE FROM marketlens_import.character_armory_builds
    WHERE (source_game, region, character_id, snapshot_at) = (OLD.source_game, OLD.region, OLD.character_id, OLD.snapshot_at);
    RETURN OLD;
  END IF;
  IF NEW.specializations IS NOT NULL AND jsonb_typeof(NEW.specializations) = 'object' THEN
    PERFORM marketlens_import.armory_build_store(NEW.source_game, NEW.region, NEW.character_id, NEW.snapshot_at, NEW.specializations);
    IF marketlens_import.armory_build_json(NEW.source_game, NEW.region, NEW.character_id, NEW.snapshot_at) = NEW.specializations THEN
      NEW.specializations := NULL;
    ELSE
      RAISE NOTICE 'armory build % % % % does not rebuild exactly; keeping its JSON',
        NEW.source_game, NEW.region, NEW.character_id, NEW.snapshot_at;
    END IF;
  END IF;
  IF NEW.equipment IS NOT NULL AND EXISTS (SELECT 1 FROM marketlens_import.character_armory_gear g
      WHERE (g.source_game, g.region, g.character_id) = (NEW.source_game, NEW.region, NEW.character_id)) THEN
    NEW.equipment := NULL;
  END IF;
  RETURN NEW;
END $$;


DROP TRIGGER IF EXISTS character_armory_slim_builds ON marketlens_import.character_armory_slim;
CREATE TRIGGER character_armory_slim_builds
  BEFORE INSERT OR UPDATE ON marketlens_import.character_armory_slim
  FOR EACH ROW EXECUTE FUNCTION marketlens_import.character_armory_slim_builds_trg();
DROP TRIGGER IF EXISTS character_armory_slim_builds_delete ON marketlens_import.character_armory_slim;
CREATE TRIGGER character_armory_slim_builds_delete
  AFTER DELETE ON marketlens_import.character_armory_slim
  FOR EACH ROW EXECUTE FUNCTION marketlens_import.character_armory_slim_builds_trg();

-- Write-time definitions from tools/armory-json-slim-pg.sql; historical backfill omitted.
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


DROP TRIGGER IF EXISTS character_armory_profile_slim ON marketlens_import.character_armory_profiles;
CREATE TRIGGER character_armory_profile_slim BEFORE INSERT OR UPDATE OF profile_json ON marketlens_import.character_armory_profiles
  FOR EACH ROW EXECUTE FUNCTION marketlens_import.character_armory_profile_slim_trg();

-- ---------------------------------------------------------------- forever_armory_profiles

CREATE OR REPLACE FUNCTION marketlens_import.forever_armory_profile_slim_trg() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
  NEW.profile_json := marketlens_import.forever_armory_slim_profile(NEW.profile_json);
  RETURN NEW;
END $$;


DROP TRIGGER IF EXISTS forever_armory_profile_slim ON marketlens_import.forever_armory_profiles;
CREATE TRIGGER forever_armory_profile_slim BEFORE INSERT OR UPDATE OF profile_json ON marketlens_import.forever_armory_profiles
  FOR EACH ROW EXECUTE FUNCTION marketlens_import.forever_armory_profile_slim_trg();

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


DROP TRIGGER IF EXISTS forever_armory_talent_slim ON marketlens_import.forever_armory_talents;
CREATE TRIGGER forever_armory_talent_slim BEFORE INSERT OR UPDATE OF talent_json ON marketlens_import.forever_armory_talents
  FOR EACH ROW EXECUTE FUNCTION marketlens_import.forever_armory_talent_slim_trg();

-- Write-time definitions from tools/armory-profile-typed-pg.sql; historical backfill omitted.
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


-- Replaces the trimming triggers of tools/armory-json-slim-pg.sql.
DROP TRIGGER IF EXISTS character_armory_profile_slim ON marketlens_import.character_armory_profiles;
DROP TRIGGER IF EXISTS character_armory_profile_typed ON marketlens_import.character_armory_profiles;
CREATE TRIGGER character_armory_profile_typed BEFORE INSERT OR UPDATE ON marketlens_import.character_armory_profiles
  FOR EACH ROW EXECUTE FUNCTION marketlens_import.armory_profile_typed_trg('drop');
DROP TRIGGER IF EXISTS forever_armory_profile_slim ON marketlens_import.forever_armory_profiles;
DROP TRIGGER IF EXISTS forever_armory_profile_typed ON marketlens_import.forever_armory_profiles;
CREATE TRIGGER forever_armory_profile_typed BEFORE INSERT OR UPDATE ON marketlens_import.forever_armory_profiles
  FOR EACH ROW EXECUTE FUNCTION marketlens_import.forever_armory_profile_typed_trg('drop');

UPDATE marketlens_import.armory_typed_config SET drop_raw=true WHERE NOT drop_raw;
UPDATE marketlens_import.forever_armory_typed_config SET drop_raw=true WHERE NOT drop_raw;
GRANT SELECT,INSERT,UPDATE,DELETE ON marketlens_import.armory_factions TO wc_ingest,wc_maint;
GRANT SELECT ON marketlens_import.armory_factions TO wc_worker,wc_web;
GRANT SELECT,INSERT,UPDATE,DELETE ON marketlens_import.armory_item_variants TO wc_ingest,wc_maint;
GRANT SELECT ON marketlens_import.armory_item_variants TO wc_worker,wc_web;
GRANT SELECT,INSERT,UPDATE,DELETE ON marketlens_import.armory_standings TO wc_ingest,wc_maint;
GRANT SELECT ON marketlens_import.armory_standings TO wc_worker,wc_web;
GRANT SELECT,INSERT,UPDATE,DELETE ON marketlens_import.armory_talent_refs TO wc_ingest,wc_maint;
GRANT SELECT ON marketlens_import.armory_talent_refs TO wc_worker,wc_web;
GRANT SELECT,INSERT,UPDATE,DELETE ON marketlens_import.armory_talent_text TO wc_ingest,wc_maint;
GRANT SELECT ON marketlens_import.armory_talent_text TO wc_worker,wc_web;
GRANT SELECT,INSERT,UPDATE,DELETE ON marketlens_import.armory_typed_config TO wc_ingest,wc_maint;
GRANT SELECT ON marketlens_import.armory_typed_config TO wc_worker,wc_web;
GRANT SELECT,INSERT,UPDATE,DELETE ON marketlens_import.character_armory_builds TO wc_ingest,wc_maint;
GRANT SELECT ON marketlens_import.character_armory_builds TO wc_worker,wc_web;
GRANT SELECT,INSERT,UPDATE,DELETE ON marketlens_import.character_armory_details TO wc_ingest,wc_maint;
GRANT SELECT ON marketlens_import.character_armory_details TO wc_worker,wc_web;
GRANT SELECT,INSERT,UPDATE,DELETE ON marketlens_import.character_armory_equipment_chars TO wc_ingest,wc_maint;
GRANT SELECT ON marketlens_import.character_armory_equipment_chars TO wc_worker,wc_web;
GRANT SELECT,INSERT,UPDATE,DELETE ON marketlens_import.character_armory_equipped TO wc_ingest,wc_maint;
GRANT SELECT ON marketlens_import.character_armory_equipped TO wc_worker,wc_web;
GRANT SELECT,INSERT,UPDATE,DELETE ON marketlens_import.character_armory_gear TO wc_ingest,wc_maint;
GRANT SELECT ON marketlens_import.character_armory_gear TO wc_worker,wc_web;
GRANT SELECT,INSERT,UPDATE,DELETE ON marketlens_import.character_armory_profession_chars TO wc_ingest,wc_maint;
GRANT SELECT ON marketlens_import.character_armory_profession_chars TO wc_worker,wc_web;
GRANT SELECT,INSERT,UPDATE,DELETE ON marketlens_import.character_armory_profession_tiers TO wc_ingest,wc_maint;
GRANT SELECT ON marketlens_import.character_armory_profession_tiers TO wc_worker,wc_web;
GRANT SELECT,INSERT,UPDATE,DELETE ON marketlens_import.character_armory_professions TO wc_ingest,wc_maint;
GRANT SELECT ON marketlens_import.character_armory_professions TO wc_worker,wc_web;
GRANT SELECT,INSERT,UPDATE,DELETE ON marketlens_import.character_armory_slim TO wc_ingest,wc_maint;
GRANT SELECT ON marketlens_import.character_armory_slim TO wc_worker,wc_web;
GRANT SELECT,INSERT,UPDATE,DELETE ON marketlens_import.character_armory_titles TO wc_ingest,wc_maint;
GRANT SELECT ON marketlens_import.character_armory_titles TO wc_worker,wc_web;
GRANT SELECT,INSERT,UPDATE,DELETE ON marketlens_import.forever_armory_equipment_chars TO wc_ingest,wc_maint;
GRANT SELECT ON marketlens_import.forever_armory_equipment_chars TO wc_worker,wc_web;
GRANT SELECT,INSERT,UPDATE,DELETE ON marketlens_import.forever_armory_equipped TO wc_ingest,wc_maint;
GRANT SELECT ON marketlens_import.forever_armory_equipped TO wc_worker,wc_web;
GRANT SELECT,INSERT,UPDATE,DELETE ON marketlens_import.forever_armory_gear TO wc_ingest,wc_maint;
GRANT SELECT ON marketlens_import.forever_armory_gear TO wc_worker,wc_web;
GRANT SELECT,INSERT,UPDATE,DELETE ON marketlens_import.forever_armory_item_variants TO wc_ingest,wc_maint;
GRANT SELECT ON marketlens_import.forever_armory_item_variants TO wc_worker,wc_web;
GRANT SELECT,INSERT,UPDATE,DELETE ON marketlens_import.forever_armory_typed_config TO wc_ingest,wc_maint;
GRANT SELECT ON marketlens_import.forever_armory_typed_config TO wc_worker,wc_web;
GRANT SELECT,INSERT,UPDATE,DELETE ON marketlens_import.forever_talent_tooltips TO wc_ingest,wc_maint;
GRANT SELECT ON marketlens_import.forever_talent_tooltips TO wc_worker,wc_web;
GRANT USAGE,SELECT ON ALL SEQUENCES IN SCHEMA marketlens_import TO wc_ingest,wc_maint;
