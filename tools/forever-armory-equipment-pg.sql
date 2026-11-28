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

SET search_path = marketlens_import, public;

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

-- Backfill: each character's newest snapshot with an equipment response, read once by key.
BEGIN;
LOCK TABLE marketlens_import.forever_armory_equipment_chars, marketlens_import.forever_armory_equipped IN EXCLUSIVE MODE;
TRUNCATE marketlens_import.forever_armory_equipment_chars, marketlens_import.forever_armory_equipped;
INSERT INTO marketlens_import.forever_armory_equipment_chars (region, character_id, snapshot_at)
SELECT DISTINCT ON (region, character_id) region, character_id, snapshot_at
FROM marketlens_import.forever_armory_snapshots
WHERE equipment_json IS NOT NULL AND jsonb_typeof(equipment_json) = 'object'
ORDER BY region, character_id, snapshot_at DESC;
INSERT INTO marketlens_import.forever_armory_equipped (region, character_id, slot, item_id, name, quality, enchanted)
SELECT c.region, c.character_id, r.slot, r.item_id, r.name, r.quality, r.enchanted
FROM marketlens_import.forever_armory_equipment_chars c
JOIN marketlens_import.forever_armory_snapshots s
  ON s.region = c.region AND s.character_id = c.character_id AND s.snapshot_at = c.snapshot_at
CROSS JOIN LATERAL marketlens_import.forever_armory_equipped_rows(s.equipment_json) r;
COMMIT;
ANALYZE marketlens_import.forever_armory_equipment_chars;
ANALYZE marketlens_import.forever_armory_equipped;
