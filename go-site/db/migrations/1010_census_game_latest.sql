-- 1010_census_game_latest: realm-list windows from each collection's newest row (owner: Claude).
--
-- realm_explorer_rows() measures "last week" and "last day" back from the
-- newest last_seen of every row in the raw collection. 1007 took it from the
-- census members only, which misses a collection whose newest row belongs to
-- a character counted in another (aliased) collection: on the local snapshot
-- Westfall-Alliance read 45 hours early, and 403 realm-list numbers differed.
--
-- wc.census_game_latest keeps that newest last_seen per (edition, raw game),
-- over the edition's own rows in its datasets collections (correction 2). The
-- census consumer raises it from the rows it reads (census_apply_game_latest,
-- after census_apply_derived, using its cd_src scratch rows). It stores which
-- row is newest; when the batch touches that row and it no longer holds the
-- newest stamp (moved back, deleted, left the edition), that one collection is
-- recounted exactly. Otherwise the value only rises.

CREATE TABLE wc.census_game_latest (
    edition text NOT NULL,
    game    text NOT NULL,
    latest  bigint NOT NULL,
    latest_key text NOT NULL,
    latest_id  bigint,          -- identity of the newest row (the feed emits it when that row changes or goes)
    PRIMARY KEY (edition, game)
);

-- Identity of one source row (legacy or native mapping).
CREATE OR REPLACE FUNCTION wc.census_key_identity(p_edition text, p_game text, p_key text) RETURNS bigint
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = pg_catalog, wc AS $$
DECLARE r bigint;
BEGIN
    SELECT id INTO r FROM wc.legacy_identity WHERE source_game = p_edition AND game = p_game AND character_key = p_key;
    IF r IS NULL AND to_regclass('marketlens_import.ingest_character_identity') IS NOT NULL THEN
        EXECUTE 'SELECT identity_id FROM marketlens_import.ingest_character_identity
                  WHERE source_game = $1 AND game = $2 AND character_key = $3' INTO r USING p_edition, p_game, p_key;
    END IF;
    RETURN r;
END $$;

CREATE OR REPLACE FUNCTION wc.census_apply_game_latest(p_edition text, p_ids bigint[])
RETURNS void
LANGUAGE plpgsql SECURITY DEFINER SET search_path = pg_catalog, wc AS $$
BEGIN
    -- Collections whose stored newest row this batch touched and which lost it:
    -- recount exactly (one collection, rare).
    WITH lost AS (
        SELECT t.game FROM wc.census_game_latest t
         WHERE t.edition = p_edition
           AND (t.latest_id = ANY (p_ids) OR t.latest_id IS NULL
                OR EXISTS (SELECT 1 FROM cd_src s WHERE s.game = t.game AND s.character_key = t.latest_key))
           AND NOT EXISTS (SELECT 1 FROM marketlens_import.characters c
                 JOIN marketlens_import.datasets d ON d.game = c.game AND d.source_game = c.source_game
                WHERE c.game = t.game AND c.source_game = p_edition AND c.character_key = t.latest_key
                  AND c.last_seen = t.latest)
         ORDER BY t.game FOR UPDATE OF t
    ), exact AS (
        SELECT DISTINCT ON (l.game) l.game, c.last_seen, c.character_key
          FROM lost l
          JOIN marketlens_import.characters c ON c.game = l.game AND c.source_game = p_edition
          JOIN marketlens_import.datasets d ON d.game = c.game AND d.source_game = c.source_game
         WHERE c.last_seen IS NOT NULL
         ORDER BY l.game, c.last_seen DESC, c.character_key COLLATE "C"
    ), gone AS (
        DELETE FROM wc.census_game_latest t USING lost l
         WHERE t.edition = p_edition AND t.game = l.game AND NOT EXISTS (SELECT 1 FROM exact e WHERE e.game = l.game)
    )
    UPDATE wc.census_game_latest t SET latest = e.last_seen, latest_key = e.character_key,
           latest_id = wc.census_key_identity(p_edition, e.game, e.character_key)
      FROM exact e WHERE t.edition = p_edition AND t.game = e.game;

    -- Newer rows in this batch raise it.
    INSERT INTO wc.census_game_latest AS t (edition, game, latest, latest_key, latest_id)
    SELECT DISTINCT ON (c.game) p_edition, c.game, c.last_seen, c.character_key, s.id
      FROM cd_src s
      JOIN marketlens_import.characters c
        ON c.game = s.game AND c.source_game = s.source_game AND c.character_key = s.character_key
      JOIN marketlens_import.datasets d ON d.game = c.game AND d.source_game = c.source_game
     WHERE c.last_seen IS NOT NULL
     ORDER BY c.game, c.last_seen DESC, c.character_key COLLATE "C"
    ON CONFLICT (edition, game) DO UPDATE SET latest = excluded.latest, latest_key = excluded.latest_key, latest_id = excluded.latest_id
     WHERE excluded.latest > t.latest;
END $$;

CREATE OR REPLACE FUNCTION wc.census_realm_windows(p_edition text) RETURNS bigint
LANGUAGE plpgsql SECURITY DEFINER SET search_path = pg_catalog, wc AS $$
DECLARE changed bigint := 0; k bigint;
BEGIN
    CREATE TEMP TABLE IF NOT EXISTS rw_new (game text, realm text, region text, race text, cf text, week_count bigint, day_count bigint) ON COMMIT DROP;
    DELETE FROM rw_new;
    INSERT INTO rw_new
    SELECT r.game, r.realm, r.region, r.race, r.cf, count(*), count(*) FILTER (WHERE r.last_seen >= g.latest - 86400)
      FROM wc.census_game_latest g JOIN wc.census_realm_member r
        ON r.edition = p_edition AND r.game = g.game AND r.last_seen >= g.latest - 604800
     WHERE g.edition = p_edition
     GROUP BY 1, 2, 3, 4, 5;

    DELETE FROM wc.census_realm_recent t
     WHERE t.edition = p_edition AND NOT EXISTS (SELECT 1 FROM rw_new x
       WHERE (x.game, x.realm, x.week_count, x.day_count) = (t.game, t.realm, t.week_count, t.day_count)
         AND x.region IS NOT DISTINCT FROM t.region AND x.race IS NOT DISTINCT FROM t.race AND x.cf IS NOT DISTINCT FROM t.cf);
    GET DIAGNOSTICS k = ROW_COUNT; changed := changed + k;
    INSERT INTO wc.census_realm_recent (edition, game, realm, region, race, cf, week_count, day_count)
    SELECT p_edition, x.* FROM rw_new x
     WHERE NOT EXISTS (SELECT 1 FROM wc.census_realm_recent t WHERE t.edition = p_edition
       AND (x.game, x.realm, x.week_count, x.day_count) = (t.game, t.realm, t.week_count, t.day_count)
       AND x.region IS NOT DISTINCT FROM t.region AND x.race IS NOT DISTINCT FROM t.race AND x.cf IS NOT DISTINCT FROM t.cf)
     ORDER BY 1, 2, 3;
    GET DIAGNOSTICS k = ROW_COUNT;
    RETURN changed + k;
END $$;

-- One-time seed where census rows already exist (the consumer keeps it after).
DO $$
BEGIN
    IF to_regclass('marketlens_import.characters') IS NOT NULL AND to_regclass('marketlens_import.datasets') IS NOT NULL THEN
        EXECUTE 'INSERT INTO wc.census_game_latest (edition, game, latest, latest_key)
            SELECT DISTINCT ON (c.source_game, c.game) c.source_game, c.game, c.last_seen, c.character_key
              FROM marketlens_import.characters c
              JOIN marketlens_import.datasets d ON d.game = c.game AND d.source_game = c.source_game
             WHERE c.last_seen IS NOT NULL
             ORDER BY c.source_game, c.game, c.last_seen DESC, c.character_key COLLATE "C"';
        UPDATE wc.census_game_latest SET latest_id = wc.census_key_identity(edition, game, latest_key);
    END IF;
END $$;

REVOKE ALL ON FUNCTION wc.census_apply_game_latest(text, bigint[]), wc.census_key_identity(text, text, text) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION wc.census_apply_game_latest(text, bigint[]), wc.census_key_identity(text, text, text) TO wc_worker, wc_maint;
GRANT SELECT ON wc.census_game_latest TO wc_web;
