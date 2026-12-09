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

SET search_path = marketlens_import, public;
SET lock_timeout = '30s';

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

ALTER TABLE marketlens_import.armory_talent_refs OWNER TO wowcensus;
ALTER TABLE marketlens_import.character_armory_builds OWNER TO wowcensus;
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

BEGIN;
DROP TRIGGER IF EXISTS character_armory_slim_builds ON marketlens_import.character_armory_slim;
CREATE TRIGGER character_armory_slim_builds
  BEFORE INSERT OR UPDATE ON marketlens_import.character_armory_slim
  FOR EACH ROW EXECUTE FUNCTION marketlens_import.character_armory_slim_builds_trg();
DROP TRIGGER IF EXISTS character_armory_slim_builds_delete ON marketlens_import.character_armory_slim;
CREATE TRIGGER character_armory_slim_builds_delete
  AFTER DELETE ON marketlens_import.character_armory_slim
  FOR EACH ROW EXECUTE FUNCTION marketlens_import.character_armory_slim_builds_trg();
COMMIT;

-- Backfill: touching each row with JSON runs the trigger, 2,000 rows per commit in primary-key order.
DO $$
DECLARE k_sg text := ''; k_rg text := ''; k_id bigint := -1; k_at timestamptz := '-infinity';
        n_sg text; n_rg text; n_id bigint; n_at timestamptz; n bigint := 0; done bigint;
BEGIN
  LOOP
    n_sg := NULL;
    SELECT source_game, region, character_id, snapshot_at INTO n_sg, n_rg, n_id, n_at
    FROM marketlens_import.character_armory_slim
    WHERE (source_game, region, character_id, snapshot_at) > (k_sg, k_rg, k_id, k_at)
    ORDER BY source_game, region, character_id, snapshot_at OFFSET 20000 LIMIT 1;
    UPDATE marketlens_import.character_armory_slim SET specializations = specializations
    WHERE (specializations IS NOT NULL OR equipment IS NOT NULL)
      AND (source_game, region, character_id, snapshot_at) > (k_sg, k_rg, k_id, k_at)
      AND (n_sg IS NULL OR (source_game, region, character_id, snapshot_at) < (n_sg, n_rg, n_id, n_at));
    GET DIAGNOSTICS done = ROW_COUNT;
    n := n + done;
    COMMIT;
    EXIT WHEN n_sg IS NULL;
    k_sg := n_sg; k_rg := n_rg; k_id := n_id; k_at := n_at - interval '1 microsecond';
    RAISE NOTICE 'builds %', n;
  END LOOP;
  RAISE NOTICE 'builds done %', n;
END $$;

ANALYZE marketlens_import.armory_talent_refs;
ANALYZE marketlens_import.character_armory_builds;
