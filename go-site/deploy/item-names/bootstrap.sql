-- Enable the item-name bootstrap. This does not publish the dictionary.
-- The serving worker must already register serve_item_names. An older worker
-- ignores the row. Run this only when the shared bootstrap lock is free.
DO $$
BEGIN
    IF NOT EXISTS (SELECT 1 FROM wc.job WHERE name = 'serve_item_names') THEN
        RAISE EXCEPTION 'serve_item_names is not installed';
    END IF;
    IF EXISTS (SELECT 1 FROM wc.item_name_bootstrap WHERE id = 1 AND done_at IS NOT NULL) THEN
        RAISE EXCEPTION 'item name bootstrap is already finished';
    END IF;
    IF EXISTS (
        SELECT 1 FROM pg_locks
         WHERE locktype = 'advisory' AND classid = 30563 AND objid = 1000 AND granted
    ) THEN
        RAISE EXCEPTION 'shared bootstrap slot is held';
    END IF;
    UPDATE wc.job SET enabled = true WHERE name = 'serve_item_names';
END $$;
