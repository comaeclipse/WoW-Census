-- character_armory_items keeps one row per (source_game, item_id): the newest observation.
-- Pages only ever read the newest row per item (name, quality, tooltip JSON); each character's own copy
-- of its items already lives in character_armory_snapshots.equipment_json.
-- Safe to re-run. Run as the table owner (or postgres) in one transaction: psql -1 -f this.sql

CREATE OR REPLACE FUNCTION marketlens_import.character_armory_items_keep_newest() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
  IF EXISTS (SELECT 1 FROM marketlens_import.character_armory_items
             WHERE source_game = NEW.source_game AND item_id = NEW.item_id AND snapshot_at >= NEW.snapshot_at) THEN
    RETURN NULL;
  END IF;
  DELETE FROM marketlens_import.character_armory_items
   WHERE source_game = NEW.source_game AND item_id = NEW.item_id;
  RETURN NEW;
END $$;

-- Existing rows: copy the newest per item out through character_armory_items_lookup (a skip scan over the
-- distinct items, so only the kept rows are read), empty the table, put them back. TRUNCATE hands the
-- space straight back to the OS; a row-by-row DELETE of millions of rows is far slower and needs VACUUM FULL.
CREATE TEMP TABLE armory_items_keep ON COMMIT DROP AS
WITH RECURSIVE items AS (
  (SELECT source_game, item_id FROM marketlens_import.character_armory_items ORDER BY source_game, item_id LIMIT 1)
  UNION ALL
  SELECT n.source_game, n.item_id FROM items i CROSS JOIN LATERAL (
    SELECT source_game, item_id FROM marketlens_import.character_armory_items
     WHERE (source_game, item_id) > (i.source_game, i.item_id)
     ORDER BY source_game, item_id LIMIT 1) n
)
SELECT r.* FROM items i CROSS JOIN LATERAL (
  SELECT * FROM marketlens_import.character_armory_items a
   WHERE a.source_game = i.source_game AND a.item_id = i.item_id
   ORDER BY a.snapshot_at DESC LIMIT 1) r;

LOCK TABLE marketlens_import.character_armory_items IN ACCESS EXCLUSIVE MODE;
DROP TRIGGER IF EXISTS character_armory_items_keep_newest ON marketlens_import.character_armory_items;
TRUNCATE marketlens_import.character_armory_items;
INSERT INTO marketlens_import.character_armory_items SELECT * FROM armory_items_keep;
CREATE TRIGGER character_armory_items_keep_newest BEFORE INSERT ON marketlens_import.character_armory_items
  FOR EACH ROW EXECUTE FUNCTION marketlens_import.character_armory_items_keep_newest();
