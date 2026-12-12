-- 3012: serve_page_fresh becomes change-driven.
--
-- Before: every 5 minutes it re-aggregated character_armory_profiles,
-- character_inspects, pop_samples and items, and deleted and reinserted
-- wc.serve_pop_game, wc.serve_item_game, wc.serve_realm_game and wc.serve_zone
-- (46k rows) from the census counters.
--
-- After: statement triggers append what changed to wc.serve_fresh_change. The
-- job folds that log: item counts by exact deltas, and zone, realm-game,
-- pop-game and recent-inspect rows recomputed only for the collections,
-- games and editions that changed, by index. Serving rows are written only
-- where they differ. The change log is append-only, so writers never wait on
-- a shared row, and the job deletes only the rows it read.

CREATE TABLE wc.serve_fresh_change (
    id      bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    kind    text   NOT NULL CHECK (kind IN ('zone', 'realm', 'pop', 'items', 'inspects')),
    edition text   NOT NULL DEFAULT '',
    game    text   NOT NULL DEFAULT '',
    dn      bigint NOT NULL DEFAULT 0
);
GRANT SELECT, DELETE ON wc.serve_fresh_change TO wc_worker, wc_maint;

-- One-time bootstraps that have finished.
CREATE TABLE wc.serve_fresh_state (
    name text PRIMARY KEY,
    done_at timestamptz NOT NULL DEFAULT now()
);
GRANT SELECT, INSERT, DELETE ON wc.serve_fresh_state TO wc_worker, wc_maint;

-- Collections whose census counters changed. TG_ARGV: kinds for inserted or
-- deleted rows, then kinds for updated rows ('-' = none). Counter rows that
-- reach or leave zero change a collection's presence, so for updates the
-- 'realm' kind is limited to rows where n is 0 on either side.
CREATE FUNCTION wc.serve_fresh_cgame() RETURNS trigger
LANGUAGE plpgsql SECURITY DEFINER SET search_path = pg_catalog, wc AS $$
DECLARE k text;
BEGIN
    IF TG_OP = 'INSERT' THEN
        FOREACH k IN ARRAY string_to_array(TG_ARGV[0], ',') LOOP
            INSERT INTO wc.serve_fresh_change (kind, edition, game)
            SELECT DISTINCT k, edition, cgame FROM new_rows WHERE cgame IS NOT NULL;
        END LOOP;
    ELSIF TG_OP = 'DELETE' THEN
        FOREACH k IN ARRAY string_to_array(TG_ARGV[0], ',') LOOP
            INSERT INTO wc.serve_fresh_change (kind, edition, game)
            SELECT DISTINCT k, edition, cgame FROM old_rows WHERE cgame IS NOT NULL;
        END LOOP;
    ELSE
        FOREACH k IN ARRAY string_to_array(TG_ARGV[1], ',') LOOP
            CONTINUE WHEN k = '-';
            IF k = 'realm' AND TG_ARGV[2] = 'flip' THEN
                INSERT INTO wc.serve_fresh_change (kind, edition, game)
                SELECT k, f.edition, f.cgame FROM (
                    SELECT edition, cgame FROM new_rows WHERE n = 0
                    UNION SELECT edition, cgame FROM old_rows WHERE n = 0
                ) f WHERE f.cgame IS NOT NULL;
            ELSE
                INSERT INTO wc.serve_fresh_change (kind, edition, game)
                SELECT k, f.edition, f.cgame FROM (
                    SELECT edition, cgame FROM new_rows
                    UNION SELECT edition, cgame FROM old_rows
                ) f WHERE f.cgame IS NOT NULL;
            END IF;
        END LOOP;
    END IF;
    RETURN NULL;
END $$;
REVOKE ALL ON FUNCTION wc.serve_fresh_cgame() FROM PUBLIC;

-- serve_pop_game rows are collections for the realm list too.
CREATE FUNCTION wc.serve_fresh_popgame() RETURNS trigger
LANGUAGE plpgsql SECURITY DEFINER SET search_path = pg_catalog, wc AS $$
BEGIN
    IF TG_OP = 'INSERT' THEN
        INSERT INTO wc.serve_fresh_change (kind, edition, game) SELECT DISTINCT 'realm', edition, game FROM new_rows;
    ELSE
        INSERT INTO wc.serve_fresh_change (kind, edition, game) SELECT DISTINCT 'realm', edition, game FROM old_rows;
    END IF;
    RETURN NULL;
END $$;
REVOKE ALL ON FUNCTION wc.serve_fresh_popgame() FROM PUBLIC;

-- Source tables: one log row per changed game (pop_samples, datasets), per
-- edition (character_inspects), or per game with the exact row-count delta
-- (items). Updates log a zero delta, which re-probes the newest updated_at.
CREATE FUNCTION wc.serve_fresh_source_ins() RETURNS trigger
LANGUAGE plpgsql SECURITY DEFINER SET search_path = pg_catalog, wc AS $$
BEGIN
    IF TG_ARGV[0] = 'pop' THEN
        INSERT INTO wc.serve_fresh_change (kind, game) SELECT DISTINCT 'pop', game FROM new_rows WHERE game IS NOT NULL;
    ELSIF TG_ARGV[0] = 'inspects' THEN
        INSERT INTO wc.serve_fresh_change (kind, edition) SELECT DISTINCT 'inspects', source_game FROM new_rows WHERE source_game IS NOT NULL;
    ELSIF TG_ARGV[0] = 'items' THEN
        INSERT INTO wc.serve_fresh_change (kind, game, dn) SELECT 'items', game, count(*) FROM new_rows WHERE game IS NOT NULL GROUP BY game;
    END IF;
    RETURN NULL;
END $$;
CREATE FUNCTION wc.serve_fresh_source_del() RETURNS trigger
LANGUAGE plpgsql SECURITY DEFINER SET search_path = pg_catalog, wc AS $$
BEGIN
    IF TG_ARGV[0] = 'pop' THEN
        INSERT INTO wc.serve_fresh_change (kind, game) SELECT DISTINCT 'pop', game FROM old_rows WHERE game IS NOT NULL;
    ELSIF TG_ARGV[0] = 'inspects' THEN
        INSERT INTO wc.serve_fresh_change (kind, edition) SELECT DISTINCT 'inspects', source_game FROM old_rows WHERE source_game IS NOT NULL;
    ELSIF TG_ARGV[0] = 'items' THEN
        INSERT INTO wc.serve_fresh_change (kind, game, dn) SELECT 'items', game, -count(*) FROM old_rows WHERE game IS NOT NULL GROUP BY game;
    END IF;
    RETURN NULL;
END $$;
CREATE FUNCTION wc.serve_fresh_source_upd() RETURNS trigger
LANGUAGE plpgsql SECURITY DEFINER SET search_path = pg_catalog, wc AS $$
BEGIN
    IF TG_ARGV[0] = 'pop' THEN
        INSERT INTO wc.serve_fresh_change (kind, game)
        SELECT 'pop', game FROM (SELECT game FROM new_rows UNION SELECT game FROM old_rows) g WHERE game IS NOT NULL;
    ELSIF TG_ARGV[0] = 'inspects' THEN
        INSERT INTO wc.serve_fresh_change (kind, edition)
        SELECT 'inspects', source_game FROM (SELECT source_game FROM new_rows UNION SELECT source_game FROM old_rows) g
         WHERE source_game IS NOT NULL;
    ELSIF TG_ARGV[0] = 'items' THEN
        INSERT INTO wc.serve_fresh_change (kind, game, dn)
        SELECT 'items', game, sum(d)::bigint FROM (
            SELECT game, 1 AS d FROM new_rows UNION ALL SELECT game, -1 FROM old_rows
        ) g WHERE game IS NOT NULL GROUP BY game;
    END IF;
    RETURN NULL;
END $$;
REVOKE ALL ON FUNCTION wc.serve_fresh_source_ins(), wc.serve_fresh_source_del(), wc.serve_fresh_source_upd() FROM PUBLIC;

-- Installs the source-table triggers on whichever of these tables exist and
-- lack them. Called here, and again by anything that creates one later.
CREATE FUNCTION wc.serve_fresh_source_triggers() RETURNS void
LANGUAGE plpgsql SET search_path = pg_catalog, wc AS $$
DECLARE r record;
BEGIN
    FOR r IN SELECT * FROM (VALUES
        ('marketlens_import.pop_samples',        'pop'),
        ('marketlens_import.datasets',           'pop'),
        ('marketlens_import.character_inspects', 'inspects'),
        ('marketlens_import.items',              'items')
    ) x(tbl, what) LOOP
        IF to_regclass(r.tbl) IS NULL
           OR EXISTS (SELECT 1 FROM pg_trigger WHERE tgrelid = to_regclass(r.tbl) AND tgname = 'serve_fresh_ins') THEN
            CONTINUE;
        END IF;
        EXECUTE format('CREATE TRIGGER serve_fresh_ins AFTER INSERT ON %s REFERENCING NEW TABLE AS new_rows FOR EACH STATEMENT EXECUTE FUNCTION wc.serve_fresh_source_ins(%L)', r.tbl, r.what);
        EXECUTE format('CREATE TRIGGER serve_fresh_del AFTER DELETE ON %s REFERENCING OLD TABLE AS old_rows FOR EACH STATEMENT EXECUTE FUNCTION wc.serve_fresh_source_del(%L)', r.tbl, r.what);
        EXECUTE format('CREATE TRIGGER serve_fresh_upd AFTER UPDATE ON %s REFERENCING OLD TABLE AS old_rows NEW TABLE AS new_rows FOR EACH STATEMENT EXECUTE FUNCTION wc.serve_fresh_source_upd(%L)', r.tbl, r.what);
    END LOOP;

END $$;
REVOKE ALL ON FUNCTION wc.serve_fresh_source_triggers() FROM PUBLIC;

DO $$
DECLARE r record;
BEGIN
    -- Census counters: (table, kinds on insert/delete, kinds on update, update mode).
    FOR r IN SELECT * FROM (VALUES
        ('wc.census_cnt_zone_day', 'zone,realm', 'zone', 'all'),
        ('wc.census_latest',       'zone,realm', 'zone', 'all'),
        ('wc.census_cnt_race_day', 'realm',      '-',    'all'),
        ('wc.census_cnt_combo',    'realm',      'realm', 'flip'),
        ('wc.census_cnt_guild',    'realm',      'realm', 'flip')
    ) x(tbl, insdel, upd, mode) LOOP
        IF to_regclass(r.tbl) IS NULL THEN CONTINUE; END IF;
        EXECUTE format('CREATE TRIGGER serve_fresh_ins AFTER INSERT ON %s REFERENCING NEW TABLE AS new_rows FOR EACH STATEMENT EXECUTE FUNCTION wc.serve_fresh_cgame(%L, %L, %L)', r.tbl, r.insdel, r.upd, r.mode);
        EXECUTE format('CREATE TRIGGER serve_fresh_del AFTER DELETE ON %s REFERENCING OLD TABLE AS old_rows FOR EACH STATEMENT EXECUTE FUNCTION wc.serve_fresh_cgame(%L, %L, %L)', r.tbl, r.insdel, r.upd, r.mode);
        IF r.upd <> '-' THEN
            EXECUTE format('CREATE TRIGGER serve_fresh_upd AFTER UPDATE ON %s REFERENCING OLD TABLE AS old_rows NEW TABLE AS new_rows FOR EACH STATEMENT EXECUTE FUNCTION wc.serve_fresh_cgame(%L, %L, %L)', r.tbl, r.insdel, r.upd, r.mode);
        END IF;
    END LOOP;

    CREATE TRIGGER serve_fresh_ins AFTER INSERT ON wc.serve_pop_game REFERENCING NEW TABLE AS new_rows
        FOR EACH STATEMENT EXECUTE FUNCTION wc.serve_fresh_popgame();
    CREATE TRIGGER serve_fresh_del AFTER DELETE ON wc.serve_pop_game REFERENCING OLD TABLE AS old_rows
        FOR EACH STATEMENT EXECUTE FUNCTION wc.serve_fresh_popgame();

    PERFORM wc.serve_fresh_source_triggers();

    -- The interim input-event guard (3011) for serve_page_fresh is replaced.
    -- character_inspects keeps its serve_pack_pages events.
    FOR r IN SELECT * FROM (VALUES
        ('marketlens_import.character_armory_profiles', ''),
        ('marketlens_import.forever_armory_profiles', ''),
        ('marketlens_import.guild_roster_snapshots', ''),
        ('marketlens_import.character_inspects', 'serve_pack_pages'),
        ('marketlens_import.pop_samples', ''),
        ('marketlens_import.datasets', ''),
        ('marketlens_import.items', ''),
        ('wc.census_member_s', ''),
        ('wc.census_latest', '')
    ) x(tbl, keep) LOOP
        IF to_regclass(r.tbl) IS NULL THEN CONTINUE; END IF;
        EXECUTE format('DROP TRIGGER IF EXISTS job_input_ins ON %s', r.tbl);
        EXECUTE format('DROP TRIGGER IF EXISTS job_input_del ON %s', r.tbl);
        EXECUTE format('DROP TRIGGER IF EXISTS job_input_upd ON %s', r.tbl);
        EXECUTE format('DROP TRIGGER IF EXISTS job_input_trunc ON %s', r.tbl);
        IF r.keep <> '' THEN
            EXECUTE format('CREATE TRIGGER job_input_ins AFTER INSERT ON %s REFERENCING NEW TABLE AS new_rows FOR EACH STATEMENT EXECUTE FUNCTION wc.job_input_changed(%L)', r.tbl, r.keep);
            EXECUTE format('CREATE TRIGGER job_input_del AFTER DELETE ON %s REFERENCING OLD TABLE AS old_rows FOR EACH STATEMENT EXECUTE FUNCTION wc.job_input_changed(%L)', r.tbl, r.keep);
            EXECUTE format('CREATE TRIGGER job_input_upd AFTER UPDATE ON %s REFERENCING OLD TABLE AS old_rows NEW TABLE AS new_rows FOR EACH STATEMENT EXECUTE FUNCTION wc.job_input_changed(%L)', r.tbl, r.keep);
            EXECUTE format('CREATE TRIGGER job_input_trunc AFTER TRUNCATE ON %s FOR EACH STATEMENT EXECUTE FUNCTION wc.job_input_changed(%L)', r.tbl, r.keep);
        END IF;
    END LOOP;
    IF to_regclass('wc.job_input_event') IS NOT NULL THEN
        DELETE FROM wc.job_input_event WHERE job = 'serve_page_fresh';
    END IF;
END $$;

-- Bootstrap: every known collection, game and edition is recomputed once by
-- the folding job, in bounded batches. Changes between the last full refresh
-- and these triggers are covered by this. Item counts are bootstrapped by the
-- job in one snapshot (wc.serve_fresh_state 'items').
INSERT INTO wc.serve_fresh_change (kind, edition, game)
SELECT k, edition, cgame FROM wc.census_latest, unnest(ARRAY['zone', 'realm']) k
UNION SELECT 'realm', edition, game FROM wc.serve_realm_game
UNION SELECT 'zone', edition, cgame FROM wc.serve_zone;
DO $$ BEGIN
    IF to_regclass('marketlens_import.datasets') IS NOT NULL THEN
        INSERT INTO wc.serve_fresh_change (kind, game)
        SELECT 'pop', game FROM marketlens_import.datasets
        UNION SELECT 'pop', game FROM wc.serve_pop_game;
    END IF;
END $$;
INSERT INTO wc.serve_fresh_change (kind, edition) SELECT 'inspects', edition FROM wc.serve_source_fresh;

-- The fold is cheap when nothing changed, so it runs every minute.
UPDATE wc.job SET every = '1 minute' WHERE name = 'serve_page_fresh';

-- Zone rows of the given collections, the same numbers as 3008's
-- serve_refresh_zones, written only where they differ.
CREATE FUNCTION wc.serve_zone_apply(p_edition text, p_cgames text[], p_window bigint)
RETURNS bigint
LANGUAGE plpgsql SECURITY DEFINER SET search_path = pg_catalog, wc AS $$
DECLARE changed bigint := 0; c bigint;
BEGIN
    CREATE TEMP TABLE IF NOT EXISTS serve_zone_new (
        cgame text, zone text, characters bigint, avg_level float8, max_level float8
    ) ON COMMIT DELETE ROWS;
    TRUNCATE serve_zone_new;
    INSERT INTO serve_zone_new
    WITH m AS (
        SELECT cgame, latest FROM wc.census_latest WHERE edition = p_edition AND cgame = ANY (p_cgames)
    ),
    parts AS (
        SELECT z.cgame, z.zone, z.level, z.n
          FROM wc.census_cnt_zone_day z
          JOIN m ON m.cgame = z.cgame
         WHERE z.edition = p_edition AND z.day > (m.latest - p_window) / 86400
        UNION ALL
        SELECT w.w, x.zone, x.level, x.n FROM (
            SELECT m.cgame, m.latest - p_window AS cut FROM m
             WHERE EXISTS (SELECT 1 FROM wc.census_cnt_zone_day z WHERE z.edition = p_edition AND z.cgame = m.cgame)
        ) p
        JOIN wc.word w ON w.w = p.cgame
        CROSS JOIN LATERAL (
            SELECT coalesce(nullif(btrim(wz.w), ''), 'Unknown') AS zone,
                   mem.level::bigint AS level, count(*)::bigint AS n
              FROM wc.census_member_s mem
              LEFT JOIN wc.word wz ON wz.id = mem.zone
             WHERE mem.edition = p_edition AND mem.cgame = w.id AND mem.counted
               AND mem.last_seen >= p.cut AND mem.last_seen < (p.cut / 86400 + 1) * 86400
             GROUP BY 1, 2
        ) x
    )
    SELECT cgame, zone, sum(n)::bigint,
           coalesce(round(sum(level * n)::numeric / nullif(sum(n) FILTER (WHERE level IS NOT NULL), 0)), 0)::float8,
           coalesce(max(level), 0)::float8
      FROM parts
     WHERE cgame IS NOT NULL AND zone IS NOT NULL
     GROUP BY cgame, zone;

    DELETE FROM wc.serve_zone z
     WHERE z.edition = p_edition AND z.cgame = ANY (p_cgames)
       AND NOT EXISTS (SELECT 1 FROM serve_zone_new n WHERE n.cgame = z.cgame AND n.zone = z.zone);
    GET DIAGNOSTICS c = ROW_COUNT;
    changed := changed + c;
    INSERT INTO wc.serve_zone AS t (edition, cgame, zone, characters, avg_level, max_level)
    SELECT p_edition, cgame, zone, characters, avg_level, max_level FROM serve_zone_new
    ON CONFLICT (edition, cgame, zone) DO UPDATE
       SET characters = excluded.characters, avg_level = excluded.avg_level, max_level = excluded.max_level
     WHERE (t.characters, t.avg_level, t.max_level)
           IS DISTINCT FROM (excluded.characters, excluded.avg_level, excluded.max_level);
    GET DIAGNOSTICS c = ROW_COUNT;
    RETURN changed + c;
END $$;

-- Realm-list membership of the given collections: the union in 3008's
-- serve_refresh_realm_games, probed by index per collection.
CREATE FUNCTION wc.serve_realm_apply(p_edition text, p_games text[])
RETURNS bigint
LANGUAGE plpgsql SECURITY DEFINER SET search_path = pg_catalog, wc AS $$
DECLARE changed bigint := 0; c bigint; want text[];
BEGIN
    SELECT coalesce(array_agg(g), '{}') INTO want FROM unnest(p_games) g
     WHERE EXISTS (SELECT 1 FROM wc.census_cnt_combo x WHERE x.edition = p_edition AND x.cgame = g AND x.n <> 0)
        OR EXISTS (SELECT 1 FROM wc.census_cnt_race_day x WHERE x.edition = p_edition AND x.cgame = g)
        OR EXISTS (SELECT 1 FROM wc.census_cnt_zone_day x WHERE x.edition = p_edition AND x.cgame = g)
        OR EXISTS (SELECT 1 FROM wc.census_cnt_guild x WHERE x.edition = p_edition AND x.cgame = g AND x.n <> 0)
        OR EXISTS (SELECT 1 FROM wc.serve_pop_game x WHERE x.edition = p_edition AND x.game = g);
    DELETE FROM wc.serve_realm_game r
     WHERE r.edition = p_edition AND r.game = ANY (p_games) AND NOT (r.game = ANY (want));
    GET DIAGNOSTICS c = ROW_COUNT;
    changed := c;
    INSERT INTO wc.serve_realm_game (edition, game) SELECT p_edition, g FROM unnest(want) g
    ON CONFLICT DO NOTHING;
    GET DIAGNOSTICS c = ROW_COUNT;
    RETURN changed + c;
END $$;

-- Population-sample freshness of the given raw games.
CREATE FUNCTION wc.serve_pop_apply(p_games text[])
RETURNS bigint
LANGUAGE plpgsql SECURITY DEFINER SET search_path = pg_catalog, wc AS $$
DECLARE changed bigint := 0; c bigint;
BEGIN
    CREATE TEMP TABLE IF NOT EXISTS serve_pop_new (edition text, game text, last_t bigint) ON COMMIT DELETE ROWS;
    TRUNCATE serve_pop_new;
    INSERT INTO serve_pop_new
    SELECT d.source_game, d.game, x.t
      FROM marketlens_import.datasets d
     CROSS JOIN LATERAL (SELECT max(p.t)::bigint AS t FROM marketlens_import.pop_samples p WHERE p.game = d.game) x
     WHERE d.game = ANY (p_games) AND d.source_game IS NOT NULL AND x.t IS NOT NULL;
    DELETE FROM wc.serve_pop_game s
     WHERE s.game = ANY (p_games)
       AND NOT EXISTS (SELECT 1 FROM serve_pop_new n WHERE n.edition = s.edition AND n.game = s.game);
    GET DIAGNOSTICS c = ROW_COUNT;
    changed := c;
    INSERT INTO wc.serve_pop_game AS s (edition, game, last_t)
    SELECT edition, game, last_t FROM serve_pop_new
    ON CONFLICT (edition, game) DO UPDATE SET last_t = excluded.last_t
     WHERE s.last_t IS DISTINCT FROM excluded.last_t;
    GET DIAGNOSTICS c = ROW_COUNT;
    RETURN changed + c;
END $$;

-- Players inspected in the 14 days before the edition's newest inspect
-- (Data.php recent_inspect_count), for the given editions; 0 when none.
CREATE FUNCTION wc.serve_inspects_apply(p_editions text[])
RETURNS bigint
LANGUAGE plpgsql SECURITY DEFINER SET search_path = pg_catalog, wc AS $$
DECLARE c bigint;
BEGIN
    INSERT INTO wc.serve_source_fresh AS t (edition, recent_inspects)
    SELECT e, coalesce((
        SELECT count(DISTINCT i.guid) FROM marketlens_import.character_inspects i
         WHERE i.source_game = e AND i.captured_at >= mx.t - 14 * 86400
    ), 0)
      FROM unnest(p_editions) e
     CROSS JOIN LATERAL (
        SELECT i.captured_at AS t FROM marketlens_import.character_inspects i
         WHERE i.source_game = e ORDER BY i.captured_at DESC LIMIT 1
     ) mx
    ON CONFLICT (edition) DO UPDATE SET recent_inspects = excluded.recent_inspects
     WHERE t.recent_inspects IS DISTINCT FROM excluded.recent_inspects;
    GET DIAGNOSTICS c = ROW_COUNT;
    UPDATE wc.serve_source_fresh t SET recent_inspects = 0
     WHERE t.edition = ANY (p_editions) AND t.recent_inspects IS DISTINCT FROM 0
       AND NOT EXISTS (SELECT 1 FROM marketlens_import.character_inspects i WHERE i.source_game = t.edition);
    RETURN c;
END $$;

REVOKE ALL ON FUNCTION wc.serve_zone_apply(text, text[], bigint), wc.serve_realm_apply(text, text[]),
    wc.serve_pop_apply(text[]), wc.serve_inspects_apply(text[]) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION wc.serve_zone_apply(text, text[], bigint), wc.serve_realm_apply(text, text[]),
    wc.serve_pop_apply(text[]), wc.serve_inspects_apply(text[]) TO wc_worker, wc_maint;
