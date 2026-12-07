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

SET search_path = marketlens_import, public;
SET lock_timeout = '30s';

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

BEGIN;
DROP TRIGGER IF EXISTS character_armory_equipped ON marketlens_import.character_armory_snapshots;
DROP TRIGGER IF EXISTS character_armory_professions ON marketlens_import.character_armory_snapshots;
DROP TRIGGER IF EXISTS character_armory_typed ON marketlens_import.character_armory_snapshots;
CREATE TRIGGER character_armory_typed BEFORE INSERT OR UPDATE ON marketlens_import.character_armory_snapshots
  FOR EACH ROW EXECUTE FUNCTION marketlens_import.character_armory_typed_trg();
COMMIT;

-- Backfill from the raw responses still stored: each character's newest snapshot that has the data.
-- Commits per batch of characters; safe to stop and re-run (rows already filled are skipped).
DO $$
DECLARE r record; n integer := 0;
BEGIN
  FOR r IN
    SELECT DISTINCT ON (s.source_game, s.region, s.character_id)
           s.source_game, s.region, s.character_id, s.snapshot_at
    FROM marketlens_import.character_armory_snapshots s
    WHERE s.equipment_json IS NOT NULL
      AND NOT EXISTS (SELECT 1 FROM marketlens_import.character_armory_gear g
                      WHERE (g.source_game, g.region, g.character_id) = (s.source_game, s.region, s.character_id))
    ORDER BY s.source_game, s.region, s.character_id, s.snapshot_at DESC
  LOOP
    PERFORM marketlens_import.armory_fill_equipment(r.source_game, r.region, r.character_id, r.snapshot_at,
      (SELECT equipment_json FROM marketlens_import.character_armory_snapshots x
        WHERE (x.source_game, x.region, x.character_id, x.snapshot_at) = (r.source_game, r.region, r.character_id, r.snapshot_at)));
    n := n + 1;
    IF n % 5000 = 0 THEN COMMIT; RAISE NOTICE 'equipment %', n; END IF;
  END LOOP;
  COMMIT; RAISE NOTICE 'equipment done %', n;
END $$;

DO $$
DECLARE r record; n integer := 0;
BEGIN
  FOR r IN
    SELECT DISTINCT ON (s.source_game, s.region, s.character_id)
           s.source_game, s.region, s.character_id, s.snapshot_at
    FROM marketlens_import.character_armory_snapshots s
    WHERE s.professions_json IS NOT NULL
      AND NOT EXISTS (SELECT 1 FROM marketlens_import.character_armory_profession_tiers t
                      WHERE (t.source_game, t.region, t.character_id) = (s.source_game, s.region, s.character_id))
    ORDER BY s.source_game, s.region, s.character_id, s.snapshot_at DESC
  LOOP
    PERFORM marketlens_import.armory_fill_professions(r.source_game, r.region, r.character_id, r.snapshot_at,
      (SELECT professions_json FROM marketlens_import.character_armory_snapshots x
        WHERE (x.source_game, x.region, x.character_id, x.snapshot_at) = (r.source_game, r.region, r.character_id, r.snapshot_at)));
    n := n + 1;
    IF n % 5000 = 0 THEN COMMIT; RAISE NOTICE 'professions %', n; END IF;
  END LOOP;
  COMMIT; RAISE NOTICE 'professions done %', n;
END $$;

INSERT INTO marketlens_import.character_armory_titles (source_game, region, character_id, snapshot_at, title)
SELECT DISTINCT ON (source_game, region, character_id) source_game, region, character_id, snapshot_at,
       profile_json #>> '{active_title,display_string}'
FROM marketlens_import.character_armory_snapshots
WHERE profile_json ? 'name' OR profile_json ? 'active_title'
ORDER BY source_game, region, character_id, snapshot_at DESC
ON CONFLICT (source_game, region, character_id) DO NOTHING;

ANALYZE marketlens_import.armory_item_variants;
ANALYZE marketlens_import.character_armory_gear;
ANALYZE marketlens_import.character_armory_profession_tiers;
ANALYZE marketlens_import.character_armory_titles;
