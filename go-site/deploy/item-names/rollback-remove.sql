-- Remove migration 3020. Refuse while readers are using the dictionary.
-- Checksum is sha256 of go-site/db/migrations/3020_item_names.sql.
DO $$
BEGIN
    IF to_regclass('wc.item_name_bootstrap') IS NOT NULL
       AND EXISTS (SELECT 1 FROM wc.item_name_bootstrap WHERE id = 1 AND published_at IS NOT NULL) THEN
        RAISE EXCEPTION 'unpublish the item-name dictionary before removing it';
    END IF;
    IF NOT EXISTS (
        SELECT 1 FROM wc.schema_migrations
         WHERE version = 3020
           AND checksum = 'e79dc7260362c96eb38680569a4503554f5cd7e9c8024eb49a76cb06bff89316'
    ) THEN
        RAISE EXCEPTION 'migration 3020 checksum does not match this rollback';
    END IF;
END $$;

DROP TRIGGER IF EXISTS item_name_capture ON marketlens_import.local_auction_snapshots;
DROP FUNCTION IF EXISTS wc.item_name_capture();
DROP FUNCTION IF EXISTS wc.item_name_observe(text, bigint, text, bigint, text, text, text, text);
DROP FUNCTION IF EXISTS wc.item_name_merge(text[], bigint[], text[], bigint[], text[], text[], text[], text[]);
DROP FUNCTION IF EXISTS wc.item_name_bootstrap_step(int);
DROP FUNCTION IF EXISTS wc.item_name_mark_ready(int);
DROP FUNCTION IF EXISTS wc.item_name_publish();
DROP FUNCTION IF EXISTS wc.item_name_unpublish();
DROP FUNCTION IF EXISTS wc.item_name_published();
DROP TABLE IF EXISTS wc_serve.item_name;
DROP TABLE IF EXISTS wc.item_name_bootstrap;
DELETE FROM wc.job WHERE name = 'serve_item_names';
DELETE FROM wc.schema_migrations
 WHERE version = 3020
   AND checksum = 'e79dc7260362c96eb38680569a4503554f5cd7e9c8024eb49a76cb06bff89316';
