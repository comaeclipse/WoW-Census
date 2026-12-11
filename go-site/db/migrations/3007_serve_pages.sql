-- 3007: precomputed realm-game lists, zone rows, and finished page models.
-- Requests read these. The serving job fills the lists; the web process
-- stores auction, profession, census and realm models after it builds them.

CREATE TABLE wc.serve_realm_game (
    edition text NOT NULL,
    game    text NOT NULL,
    PRIMARY KEY (edition, game)
);

CREATE TABLE wc.serve_zone (
    edition    text NOT NULL,
    cgame      text NOT NULL,
    zone       text NOT NULL,
    characters bigint NOT NULL,
    avg_level  float8 NOT NULL,
    max_level  float8 NOT NULL,
    PRIMARY KEY (edition, cgame, zone)
);

CREATE TABLE wc.serve_page (
    key      text PRIMARY KEY,
    body     jsonb NOT NULL,
    built_at timestamptz NOT NULL
);

-- Distinct collection games behind a realm count. One scan per job, not per request.
CREATE OR REPLACE FUNCTION wc.serve_refresh_realm_games()
RETURNS bigint
LANGUAGE plpgsql SECURITY DEFINER SET search_path = pg_catalog, wc AS $$
DECLARE n bigint;
BEGIN
    CREATE TEMP TABLE realm_game_new (edition text, game text) ON COMMIT DROP;
    INSERT INTO realm_game_new
    SELECT edition, cgame FROM wc.census_cnt_combo WHERE n <> 0 AND cgame IS NOT NULL
    UNION
    SELECT edition, cgame FROM wc.census_cnt_race_day WHERE cgame IS NOT NULL
    UNION
    SELECT edition, cgame FROM wc.census_cnt_zone_day WHERE cgame IS NOT NULL
    UNION
    SELECT edition, cgame FROM wc.census_cnt_guild WHERE n <> 0 AND cgame IS NOT NULL
    UNION
    SELECT edition, game FROM wc.serve_pop_game WHERE game IS NOT NULL;
    DELETE FROM wc.serve_realm_game;
    INSERT INTO wc.serve_realm_game (edition, game) SELECT edition, game FROM realm_game_new;
    GET DIAGNOSTICS n = ROW_COUNT;
    RETURN n;
END $$;

-- Zone totals for the geography page, including the partial window-edge day.
-- p_window is the same 30-day span CensusZones uses.
CREATE OR REPLACE FUNCTION wc.serve_refresh_zones(p_window bigint)
RETURNS bigint
LANGUAGE plpgsql SECURITY DEFINER SET search_path = pg_catalog, wc AS $$
DECLARE n bigint;
BEGIN
    CREATE TEMP TABLE zone_new (
        edition text, cgame text, zone text, characters bigint, avg_level float8, max_level float8
    ) ON COMMIT DROP;
    INSERT INTO zone_new
    WITH m AS (
        SELECT edition, cgame, latest FROM wc.census_latest
    ),
    parts AS (
        SELECT z.edition, z.cgame, z.zone, z.level, z.n
          FROM wc.census_cnt_zone_day z
          JOIN m ON m.edition = z.edition AND m.cgame = z.cgame
         WHERE z.day > (m.latest - p_window) / 86400
        UNION ALL
        SELECT p.edition, w.w, x.zone, x.level, x.n FROM (
            SELECT DISTINCT z.edition, z.cgame, m.latest - p_window AS cut
              FROM wc.census_cnt_zone_day z
              JOIN m ON m.edition = z.edition AND m.cgame = z.cgame
        ) p
        JOIN wc.word w ON w.w = p.cgame
        CROSS JOIN LATERAL (
            SELECT coalesce(nullif(btrim(wz.w), ''), 'Unknown') AS zone,
                   mem.level::bigint AS level, count(*)::bigint AS n
              FROM wc.census_member_s mem
              LEFT JOIN wc.word wz ON wz.id = mem.zone
             WHERE mem.edition = p.edition AND mem.cgame = w.id AND mem.counted
               AND mem.last_seen >= p.cut AND mem.last_seen < (p.cut / 86400 + 1) * 86400
             GROUP BY 1, 2
        ) x
    )
    SELECT edition, cgame, zone, sum(n)::bigint,
           coalesce(round(sum(level * n)::numeric / nullif(sum(n) FILTER (WHERE level IS NOT NULL), 0)), 0)::float8,
           coalesce(max(level), 0)::float8
      FROM parts
     WHERE edition IS NOT NULL AND cgame IS NOT NULL AND zone IS NOT NULL
     GROUP BY edition, cgame, zone;
    DELETE FROM wc.serve_zone;
    INSERT INTO wc.serve_zone (edition, cgame, zone, characters, avg_level, max_level)
    SELECT edition, cgame, zone, characters, avg_level, max_level FROM zone_new;
    GET DIAGNOSTICS n = ROW_COUNT;
    RETURN n;
END $$;

REVOKE ALL ON FUNCTION wc.serve_refresh_realm_games(), wc.serve_refresh_zones(bigint) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION wc.serve_refresh_realm_games(), wc.serve_refresh_zones(bigint) TO wc_worker, wc_maint;

GRANT SELECT ON wc.serve_realm_game, wc.serve_zone, wc.serve_page TO wc_web, wc_worker, wc_maint;
GRANT INSERT, UPDATE, DELETE ON wc.serve_realm_game, wc.serve_zone TO wc_worker, wc_maint;
-- The web process writes finished page models from its own builders. Requests only read them.
GRANT INSERT, UPDATE, DELETE ON wc.serve_page TO wc_web;
