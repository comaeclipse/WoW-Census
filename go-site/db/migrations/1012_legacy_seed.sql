-- 1012_legacy_seed: first load of a staging subscriber (owner: Claude).
-- The legacy triggers only see changes made after they are installed, and the
-- bridge's TRUNCATE reconcile only revisits keys it has already applied. A
-- subscriber that starts as a copy of live therefore emits every existing
-- legacy key once, through this bounded walk. wc.legacy_seed_step() walks one
-- batch of one table in primary-key order, emits 'legacy_character' for it and
-- remembers where it stopped; the caller repeats it until it returns 0 and
-- paces itself on the bridge's pending count. A key an earlier table already
-- walked (characters, then character_observations) is not emitted again.

CREATE TABLE IF NOT EXISTS wc.legacy_seed (
    tbl     text PRIMARY KEY,
    pos     text[],
    done    boolean NOT NULL DEFAULT false,
    walked  bigint NOT NULL DEFAULT 0,
    emitted bigint NOT NULL DEFAULT 0
);

CREATE OR REPLACE FUNCTION wc.legacy_seed_step(p_limit int DEFAULT 20000) RETURNS int
LANGUAGE plpgsql SET search_path = pg_catalog, marketlens_import, wc AS $$
DECLARE
    t record; p text[]; n int; e int := 0; r record;
BEGIN
    FOR t IN SELECT * FROM (VALUES (1, 'characters'), (2, 'character_observations'),
                                   (3, 'character_location_observations')) v(o, tbl) ORDER BY o LOOP
        CONTINUE WHEN to_regclass('marketlens_import.' || t.tbl) IS NULL;
        INSERT INTO wc.legacy_seed (tbl) VALUES (t.tbl) ON CONFLICT (tbl) DO NOTHING;
        SELECT s.pos INTO p FROM wc.legacy_seed s WHERE s.tbl = t.tbl AND NOT s.done;
        CONTINUE WHEN NOT FOUND;

        DROP TABLE IF EXISTS ls_batch;
        IF t.tbl = 'characters' THEN
            CREATE TEMP TABLE ls_batch ON COMMIT DROP AS
            SELECT game, source_game, character_key, ARRAY[game, source_game, character_key] AS pk
              FROM marketlens_import.characters
             WHERE p IS NULL OR (game, source_game, character_key) > (p[1], p[2], p[3])
             ORDER BY game, source_game, character_key LIMIT p_limit;
        ELSIF t.tbl = 'character_observations' THEN
            CREATE TEMP TABLE ls_batch ON COMMIT DROP AS
            SELECT DISTINCT game, source_game, character_key, ARRAY[game, source_game, character_key] AS pk
              FROM marketlens_import.character_observations
             WHERE p IS NULL OR (game, source_game, character_key) > (p[1], p[2], p[3])
             ORDER BY game, source_game, character_key LIMIT p_limit;
        ELSE
            CREATE TEMP TABLE ls_batch ON COMMIT DROP AS
            SELECT game, source_game, character_key, ARRAY[game, source_game, sweep_id, character_key] AS pk
              FROM marketlens_import.character_location_observations
             WHERE p IS NULL OR (game, source_game, sweep_id, character_key) > (p[1], p[2], p[3], p[4])
             ORDER BY game, source_game, sweep_id, character_key LIMIT p_limit;
        END IF;

        SELECT count(*) INTO n FROM ls_batch;
        FOR r IN
            SELECT b.source_game AS edition,
                   array_agg(DISTINCT wc.legacy_key(b.game, b.character_key) ORDER BY wc.legacy_key(b.game, b.character_key)) AS keys
              FROM ls_batch b
             WHERE b.game IS NOT NULL AND b.source_game IS NOT NULL AND b.character_key IS NOT NULL
               AND (t.tbl = 'characters' OR NOT EXISTS (
                    SELECT 1 FROM marketlens_import.characters c
                     WHERE c.game = b.game AND c.source_game = b.source_game AND c.character_key = b.character_key))
               AND (t.tbl <> 'character_location_observations' OR NOT EXISTS (
                    SELECT 1 FROM marketlens_import.character_observations o
                     WHERE o.game = b.game AND o.source_game = b.source_game AND o.character_key = b.character_key))
             GROUP BY b.source_game ORDER BY b.source_game
        LOOP
            PERFORM wc.feed_emit('legacy_character', r.edition, r.keys);
            e := e + cardinality(r.keys);
        END LOOP;

        UPDATE wc.legacy_seed s
           SET pos = coalesce((SELECT b.pk FROM ls_batch b ORDER BY b.pk DESC LIMIT 1), s.pos),
               done = n < p_limit, walked = s.walked + n, emitted = s.emitted + e
         WHERE s.tbl = t.tbl;
        DROP TABLE ls_batch;
        RETURN greatest(n, 1);
    END LOOP;
    RETURN 0;
END $$;

REVOKE ALL ON FUNCTION wc.legacy_seed_step(int) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION wc.legacy_seed_step(int) TO wc_maint;
