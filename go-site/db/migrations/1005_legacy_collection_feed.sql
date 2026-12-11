-- 1005_legacy_collection_feed: collection-level legacy changes (owner: Claude).
-- A collection joining, leaving or moving between editions (datasets) changes
-- which of its characters the census counts: emit kind 'collection'
-- (edition = source_game, key = game) for the old and the new edition.
-- Native ingest emits 'collection' itself (COORDINATION.md); like 1003 this is
-- installed only where the legacy tables already exist (the staging copy).

CREATE OR REPLACE FUNCTION wc.legacy_feed_datasets() RETURNS trigger
LANGUAGE plpgsql SECURITY DEFINER SET search_path = pg_catalog, marketlens_import, wc AS $$
DECLARE r record; src text;
BEGIN
    src := CASE TG_OP
        WHEN 'INSERT' THEN 'SELECT game, source_game FROM new_rows'
        WHEN 'DELETE' THEN 'SELECT game, source_game FROM old_rows'
        ELSE 'SELECT n.game, n.source_game FROM new_rows n JOIN old_rows o USING (game)
               WHERE n.source_game IS DISTINCT FROM o.source_game
              UNION SELECT o.game, o.source_game FROM new_rows n JOIN old_rows o USING (game)
               WHERE n.source_game IS DISTINCT FROM o.source_game' END;
    FOR r IN EXECUTE format('SELECT source_game, array_agg(DISTINCT game ORDER BY game) games FROM (%s) x
                              WHERE game IS NOT NULL AND source_game IS NOT NULL GROUP BY 1 ORDER BY 1', src)
    LOOP
        PERFORM wc.feed_emit('collection', r.source_game, r.games);
    END LOOP;
    RETURN NULL;
END $$;

CREATE OR REPLACE FUNCTION wc.install_legacy_collection_feed() RETURNS int
LANGUAGE plpgsql AS $$
BEGIN
    IF to_regclass('marketlens_import.datasets') IS NULL OR to_regclass('marketlens_import.characters') IS NULL THEN
        RETURN 0;
    END IF;
    -- Only on databases where the legacy character triggers are installed.
    IF NOT EXISTS (SELECT 1 FROM pg_trigger WHERE tgname = 'wc_feed_ins'
                    AND tgrelid = 'marketlens_import.characters'::regclass) THEN
        RETURN 0;
    END IF;
    DROP TRIGGER IF EXISTS wc_feed_ins ON marketlens_import.datasets;
    DROP TRIGGER IF EXISTS wc_feed_upd ON marketlens_import.datasets;
    DROP TRIGGER IF EXISTS wc_feed_del ON marketlens_import.datasets;
    CREATE TRIGGER wc_feed_ins AFTER INSERT ON marketlens_import.datasets
        REFERENCING NEW TABLE AS new_rows FOR EACH STATEMENT EXECUTE FUNCTION wc.legacy_feed_datasets();
    CREATE TRIGGER wc_feed_upd AFTER UPDATE ON marketlens_import.datasets
        REFERENCING OLD TABLE AS old_rows NEW TABLE AS new_rows FOR EACH STATEMENT EXECUTE FUNCTION wc.legacy_feed_datasets();
    CREATE TRIGGER wc_feed_del AFTER DELETE ON marketlens_import.datasets
        REFERENCING OLD TABLE AS old_rows FOR EACH STATEMENT EXECUTE FUNCTION wc.legacy_feed_datasets();
    ALTER TABLE marketlens_import.datasets ENABLE ALWAYS TRIGGER wc_feed_ins, ENABLE ALWAYS TRIGGER wc_feed_upd,
        ENABLE ALWAYS TRIGGER wc_feed_del;
    RETURN 1;
END $$;

REVOKE ALL ON FUNCTION wc.install_legacy_collection_feed() FROM PUBLIC;
GRANT EXECUTE ON FUNCTION wc.install_legacy_collection_feed() TO wc_maint;

SELECT wc.install_legacy_collection_feed();
