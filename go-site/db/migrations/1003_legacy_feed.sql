-- 1003_legacy_feed: feed triggers on the legacy authoritative tables (owner: Claude).
--
-- Transition only. While PHP/Python importers still write marketlens_import,
-- these statement triggers put every changed character on the feed in the
-- writer's own transaction, as kind 'legacy_character':
--   edition = source_game, key = game || U+001F || character_key
-- The legacy_bridge consumer (Claude) resolves those keys to identity ids and
-- re-emits kind 'character', so downstream consumers only ever see ids.
--
-- Unlike census_dirty, an UPDATE that changes nothing emits nothing: only rows
-- that differ between the old and new transition tables are emitted.
--
-- Triggers are installed by wc.install_legacy_feed(), called here when the
-- legacy tables exist, and again after the staging subscriber's tables are
-- created. They are ENABLE ALWAYS, so they also fire for changes applied by
-- logical replication. They never go on the live PHP database.

INSERT INTO wc.feed_consumer (name, owner, kinds)
VALUES ('legacy_bridge', 'claude', '{legacy_character,legacy_table}')
ON CONFLICT (name) DO NOTHING;

-- The bridge's applied state: which identity each legacy key resolved to, so a
-- deleted or re-resolved legacy row can emit the identity it used to count as.
CREATE TABLE wc.legacy_identity (
    source_game   text NOT NULL,
    game          text NOT NULL,
    character_key text NOT NULL,
    id            bigint NOT NULL,
    PRIMARY KEY (source_game, game, character_key)
);
CREATE INDEX legacy_identity_id ON wc.legacy_identity (id);

-- Progress of a bounded reconcile after a legacy TRUNCATE.
CREATE TABLE wc.legacy_reconcile (
    tbl   text PRIMARY KEY,
    after text NOT NULL DEFAULT ''
);

CREATE OR REPLACE FUNCTION wc.legacy_key(p_game text, p_character_key text) RETURNS text
LANGUAGE sql IMMUTABLE PARALLEL SAFE AS $$ SELECT p_game || chr(31) || p_character_key $$;

-- The grouping query for (source_game, game, character_key) rows. Transition
-- tables are visible only inside the trigger function itself, so each trigger
-- runs this query and emits; this helper only builds the SQL.
CREATE OR REPLACE FUNCTION wc.legacy_emit_sql(p_rows text) RETURNS text
LANGUAGE sql IMMUTABLE AS $$
    SELECT format(
        'SELECT source_game AS edition, array_agg(DISTINCT wc.legacy_key(game, character_key) ORDER BY wc.legacy_key(game, character_key)) AS keys
           FROM (%s) x WHERE character_key IS NOT NULL AND game IS NOT NULL AND source_game IS NOT NULL
          GROUP BY source_game ORDER BY source_game', p_rows)
$$;

-- Tables keyed by character: characters, character_observations,
-- character_location_observations.
CREATE OR REPLACE FUNCTION wc.legacy_feed_rows() RETURNS trigger
LANGUAGE plpgsql SECURITY DEFINER SET search_path = pg_catalog, marketlens_import, wc AS $$
DECLARE r record;
BEGIN
    IF TG_OP = 'INSERT' THEN
        FOR r IN EXECUTE wc.legacy_emit_sql('SELECT source_game, game, character_key FROM new_rows') LOOP
            PERFORM wc.feed_emit('legacy_character', r.edition, r.keys);
        END LOOP;
    ELSIF TG_OP = 'DELETE' THEN
        FOR r IN EXECUTE wc.legacy_emit_sql('SELECT source_game, game, character_key FROM old_rows') LOOP
            PERFORM wc.feed_emit('legacy_character', r.edition, r.keys);
        END LOOP;
    ELSE
        FOR r IN EXECUTE wc.legacy_emit_sql('SELECT source_game, game, character_key FROM (
              (SELECT * FROM new_rows EXCEPT ALL SELECT * FROM old_rows)
              UNION ALL
              (SELECT * FROM old_rows EXCEPT ALL SELECT * FROM new_rows)) changed') LOOP
            PERFORM wc.feed_emit('legacy_character', r.edition, r.keys);
        END LOOP;
    END IF;
    RETURN NULL;
END $$;

-- population_sweep_queries: a changed query re-counts the characters it saw.
CREATE OR REPLACE FUNCTION wc.legacy_feed_queries() RETURNS trigger
LANGUAGE plpgsql SECURITY DEFINER SET search_path = pg_catalog, marketlens_import, wc AS $$
DECLARE src text; r record;
BEGIN
    src := CASE TG_OP
        WHEN 'INSERT' THEN 'SELECT game, source_game, sweep_id, query_index FROM new_rows'
        WHEN 'DELETE' THEN 'SELECT game, source_game, sweep_id, query_index FROM old_rows'
        ELSE 'SELECT game, source_game, sweep_id, query_index FROM (
              (SELECT * FROM new_rows EXCEPT ALL SELECT * FROM old_rows)
              UNION ALL
              (SELECT * FROM old_rows EXCEPT ALL SELECT * FROM new_rows)) c' END;
    FOR r IN EXECUTE wc.legacy_emit_sql(format(
        'SELECT o.source_game, o.game, o.character_key
           FROM (SELECT DISTINCT * FROM (%s) q0) q
           JOIN marketlens_import.character_location_observations o USING (game, source_game, sweep_id, query_index)', src)) LOOP
            PERFORM wc.feed_emit('legacy_character', r.edition, r.keys);
        END LOOP;
    RETURN NULL;
END $$;

-- population_sweeps: a changed sweep re-counts the characters it saw.
CREATE OR REPLACE FUNCTION wc.legacy_feed_sweeps() RETURNS trigger
LANGUAGE plpgsql SECURITY DEFINER SET search_path = pg_catalog, marketlens_import, wc AS $$
DECLARE src text; r record;
BEGIN
    src := CASE TG_OP
        WHEN 'INSERT' THEN 'SELECT game, source_game, sweep_id FROM new_rows'
        WHEN 'DELETE' THEN 'SELECT game, source_game, sweep_id FROM old_rows'
        ELSE 'SELECT game, source_game, sweep_id FROM (
              (SELECT * FROM new_rows EXCEPT ALL SELECT * FROM old_rows)
              UNION ALL
              (SELECT * FROM old_rows EXCEPT ALL SELECT * FROM new_rows)) c' END;
    FOR r IN EXECUTE wc.legacy_emit_sql(format(
        'SELECT o.source_game, o.game, o.character_key
           FROM (SELECT DISTINCT * FROM (%s) s0) s
           JOIN marketlens_import.character_location_observations o USING (game, source_game, sweep_id)', src)) LOOP
            PERFORM wc.feed_emit('legacy_character', r.edition, r.keys);
        END LOOP;
    RETURN NULL;
END $$;

-- TRUNCATE: the bridge reconciles the whole table in bounded batches.
CREATE OR REPLACE FUNCTION wc.legacy_feed_truncate() RETURNS trigger
LANGUAGE plpgsql SECURITY DEFINER SET search_path = pg_catalog, marketlens_import, wc AS $$
BEGIN
    PERFORM wc.feed_emit('legacy_table', '*', ARRAY[TG_TABLE_NAME::text]);
    RETURN NULL;
END $$;

CREATE OR REPLACE FUNCTION wc.install_legacy_feed() RETURNS int
LANGUAGE plpgsql AS $$
DECLARE t record; n int := 0;
BEGIN
    FOR t IN SELECT * FROM (VALUES
        ('characters', 'legacy_feed_rows'),
        ('character_observations', 'legacy_feed_rows'),
        ('character_location_observations', 'legacy_feed_rows'),
        ('population_sweep_queries', 'legacy_feed_queries'),
        ('population_sweeps', 'legacy_feed_sweeps')
    ) AS v(tbl, fn)
    LOOP
        CONTINUE WHEN to_regclass('marketlens_import.' || t.tbl) IS NULL;
        EXECUTE format('DROP TRIGGER IF EXISTS wc_feed_ins ON marketlens_import.%I', t.tbl);
        EXECUTE format('DROP TRIGGER IF EXISTS wc_feed_upd ON marketlens_import.%I', t.tbl);
        EXECUTE format('DROP TRIGGER IF EXISTS wc_feed_del ON marketlens_import.%I', t.tbl);
        EXECUTE format('DROP TRIGGER IF EXISTS wc_feed_trunc ON marketlens_import.%I', t.tbl);
        EXECUTE format('CREATE TRIGGER wc_feed_ins AFTER INSERT ON marketlens_import.%I REFERENCING NEW TABLE AS new_rows FOR EACH STATEMENT EXECUTE FUNCTION wc.%I()', t.tbl, t.fn);
        EXECUTE format('CREATE TRIGGER wc_feed_upd AFTER UPDATE ON marketlens_import.%I REFERENCING OLD TABLE AS old_rows NEW TABLE AS new_rows FOR EACH STATEMENT EXECUTE FUNCTION wc.%I()', t.tbl, t.fn);
        EXECUTE format('CREATE TRIGGER wc_feed_del AFTER DELETE ON marketlens_import.%I REFERENCING OLD TABLE AS old_rows FOR EACH STATEMENT EXECUTE FUNCTION wc.%I()', t.tbl, t.fn);
        EXECUTE format('CREATE TRIGGER wc_feed_trunc AFTER TRUNCATE ON marketlens_import.%I FOR EACH STATEMENT EXECUTE FUNCTION wc.legacy_feed_truncate()', t.tbl);
        EXECUTE format('ALTER TABLE marketlens_import.%I ENABLE ALWAYS TRIGGER wc_feed_ins, ENABLE ALWAYS TRIGGER wc_feed_upd, ENABLE ALWAYS TRIGGER wc_feed_del, ENABLE ALWAYS TRIGGER wc_feed_trunc', t.tbl);
        n := n + 1;
    END LOOP;
    RETURN n;
END $$;

GRANT SELECT, INSERT, UPDATE, DELETE ON wc.legacy_identity, wc.legacy_reconcile TO wc_worker, wc_maint;
REVOKE ALL ON FUNCTION wc.install_legacy_feed() FROM PUBLIC;
GRANT EXECUTE ON FUNCTION wc.install_legacy_feed() TO wc_maint;

SELECT wc.install_legacy_feed();
