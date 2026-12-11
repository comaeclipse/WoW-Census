-- 1007_census_derived: realm rows, guild activity and sighting days (owner: Claude).
--
-- wc.census_apply_derived(edition, ids) runs right after wc.census_apply in
-- the same transaction (internal/worker/census.Apply). For each changed
-- identity it recomputes three small applied states from its census members
-- and source rows, diffs them with what is stored, and moves only the
-- differences into running counts:
--
--   realm winner    realm_explorer_rows(): the identity's newest counted row
--                   with a realm across the edition's collections
--                   -> wc.census_cnt_realm
--   guild activity  guild_member_counts(since GUILD_ACTIVITY_START): members
--                   in a guild seen since 2026-09-23 05:00 UTC
--                   -> wc.census_cnt_guild_active
--   sighting days   seen_sightings_live_sql(): every day a character was seen
--                   in a collection (sweep sightings, first and last seen)
--                   -> wc.census_seen_daily, wc.census_seen_first
--
-- Time windows (last 7/30/60 days, last week/day of a collection) are
-- computed by the jobs census_seen_windows and census_realm_windows from the
-- rows inside the window only.

-- Collections as small ids (the sighting table is the census's largest).
CREATE TABLE wc.collection (
    id      integer GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    edition text NOT NULL,
    cgame   text NOT NULL,
    UNIQUE (edition, cgame)
);

CREATE TABLE wc.census_realm_member (
    edition   text NOT NULL,
    identity  bigint NOT NULL,
    game      text NOT NULL,
    realm     text NOT NULL,
    region    text,
    race      text,
    cf        text,
    last_seen bigint NOT NULL,
    PRIMARY KEY (edition, identity)
) WITH (fillfactor = 80);
-- Week/day windows per raw collection.
CREATE INDEX census_realm_member_seen ON wc.census_realm_member (edition, game, last_seen) INCLUDE (realm, region, race, cf);

CREATE TABLE wc.census_cnt_realm (
    edition text NOT NULL, game text NOT NULL, realm text NOT NULL, region text, race text, cf text, n bigint NOT NULL,
    CONSTRAINT census_cnt_realm_k UNIQUE NULLS NOT DISTINCT (edition, game, realm, region, race, cf)
) WITH (fillfactor = 70);

-- Week and day counts of the realm rows, relative to each raw collection's
-- newest sighting. Rewritten per edition by census_realm_windows (changed rows only).
CREATE TABLE wc.census_realm_recent (
    edition text NOT NULL, game text NOT NULL, realm text NOT NULL, region text, race text, cf text,
    week_count bigint NOT NULL, day_count bigint NOT NULL,
    CONSTRAINT census_realm_recent_k UNIQUE NULLS NOT DISTINCT (edition, game, realm, region, race, cf)
);

CREATE TABLE wc.census_guild_active_member (
    edition  text NOT NULL,
    pg       text NOT NULL,
    identity bigint NOT NULL,
    cgame    text NOT NULL,
    guild    text NOT NULL,
    PRIMARY KEY (edition, pg, identity)
);
CREATE TABLE wc.census_cnt_guild_active (
    edition text NOT NULL, cgame text NOT NULL, guild text NOT NULL, n bigint NOT NULL,
    PRIMARY KEY (edition, cgame, guild)
) WITH (fillfactor = 70);

-- One row per (collection, identity, day) seen.
CREATE TABLE wc.census_seen (
    cid      integer NOT NULL,
    identity bigint NOT NULL,
    day      integer NOT NULL,
    PRIMARY KEY (cid, identity, day)
);
CREATE INDEX census_seen_identity ON wc.census_seen (identity);
CREATE INDEX census_seen_day ON wc.census_seen (day, cid, identity);

-- Distinct (collection, character) pairs seen per day, and pairs by first day.
CREATE TABLE wc.census_seen_daily (
    edition text NOT NULL, day integer NOT NULL, n bigint NOT NULL, PRIMARY KEY (edition, day)
);
CREATE TABLE wc.census_seen_first (
    edition text NOT NULL, day integer NOT NULL, n bigint NOT NULL, PRIMARY KEY (edition, day)
);

-- seen_activity()'s results, written by census_seen_windows.
CREATE TABLE wc.census_seen_spans (
    edition  text PRIMARY KEY,
    last_day integer NOT NULL,
    n7 bigint NOT NULL, p7 bigint NOT NULL, n30 bigint NOT NULL, p30 bigint NOT NULL,
    nall bigint NOT NULL, pall bigint NOT NULL,
    updated_at timestamptz NOT NULL DEFAULT now()
);
-- New characters per day per span ('all', '30', '7') and distinct characters per day ('day').
CREATE TABLE wc.census_seen_window (
    edition text NOT NULL, span text NOT NULL, day integer NOT NULL, n bigint NOT NULL,
    PRIMARY KEY (edition, span, day)
);

CREATE INDEX IF NOT EXISTS census_member_game_seen ON wc.census_member (edition, game, last_seen);
DROP INDEX IF EXISTS wc.census_member_game;

CREATE OR REPLACE FUNCTION wc.census_derived_scratch() RETURNS void
LANGUAGE plpgsql AS $$
BEGIN
    IF to_regclass('pg_temp.cd_realm') IS NULL THEN
        CREATE TEMP TABLE cd_realm (LIKE wc.census_realm_member) ON COMMIT DELETE ROWS;
        CREATE TEMP TABLE cd_realm_old (LIKE wc.census_realm_member) ON COMMIT DELETE ROWS;
        CREATE TEMP TABLE cd_active (LIKE wc.census_guild_active_member) ON COMMIT DELETE ROWS;
        CREATE TEMP TABLE cd_active_old (LIKE wc.census_guild_active_member) ON COMMIT DELETE ROWS;
        CREATE TEMP TABLE cd_seen (LIKE wc.census_seen) ON COMMIT DELETE ROWS;
        CREATE TEMP TABLE cd_seen_old (LIKE wc.census_seen) ON COMMIT DELETE ROWS;
        CREATE TEMP TABLE cd_src (game text, source_game text, character_key text, id bigint) ON COMMIT DELETE ROWS;
        CREATE TEMP TABLE cd_agg_realm (edition text, game text, realm text, region text, race text, cf text, s bigint) ON COMMIT DELETE ROWS;
        CREATE TEMP TABLE cd_agg_active (edition text, cgame text, guild text, s bigint) ON COMMIT DELETE ROWS;
        CREATE TEMP TABLE cd_agg_day (day integer, s bigint) ON COMMIT DELETE ROWS;
    END IF;
END $$;

CREATE OR REPLACE FUNCTION wc.census_apply_derived(p_edition text, p_ids bigint[])
RETURNS void
LANGUAGE plpgsql SECURITY DEFINER SET search_path = pg_catalog, wc AS $$
DECLARE
    src text;
BEGIN
    PERFORM wc.census_derived_scratch();
    DELETE FROM cd_realm; DELETE FROM cd_realm_old; DELETE FROM cd_active; DELETE FROM cd_active_old;
    DELETE FROM cd_seen; DELETE FROM cd_seen_old; DELETE FROM cd_src;
    DELETE FROM cd_agg_realm; DELETE FROM cd_agg_active;
    -- census_apply took the per-identity advisory locks in this transaction.

    -- Source rows of these identities (legacy and native).
    src := 'SELECT game, source_game, character_key, id FROM wc.legacy_identity WHERE source_game = $1 AND id = ANY ($2)';
    IF to_regclass('marketlens_import.ingest_character_identity') IS NOT NULL THEN
        src := src || ' UNION SELECT game, source_game, character_key, identity_id FROM marketlens_import.ingest_character_identity
                         WHERE source_game = $1 AND identity_id = ANY ($2)';
    END IF;
    EXECUTE 'INSERT INTO cd_src ' || src USING p_edition, p_ids;

    -- Realm winner: the identity's newest row with a realm in a collection of
    -- this edition (ties: game "C"), as realm_explorer_rows() ranks them; it can
    -- differ from the census member, whose newest row may have no realm.
    INSERT INTO cd_realm
    SELECT DISTINCT ON (s.id) p_edition, s.id, c.game, c.realm,
           coalesce(marketlens_import.collection_region_at(c.game, c.last_seen), nullif(i.region, '')),
           c.race, c.class_file, c.last_seen
      FROM cd_src s
      JOIN marketlens_import.characters c
        ON c.game = s.game AND c.source_game = s.source_game AND c.character_key = s.character_key
      JOIN marketlens_import.datasets d ON d.game = c.game AND d.source_game = c.source_game
      JOIN wc.character_identity i ON i.id = s.id
     WHERE coalesce(c.realm, '') <> ''
     ORDER BY s.id, c.last_seen DESC, c.game COLLATE "C";
    INSERT INTO cd_realm_old SELECT * FROM wc.census_realm_member
     WHERE edition = p_edition AND identity = ANY (p_ids) ORDER BY identity FOR UPDATE;

    -- Counter deltas (a statement cannot see rows its own CTE updated, so the
    -- zero-row cleanup is a second statement).
    INSERT INTO cd_agg_realm
    SELECT edition, game, realm, region, race, cf, sum(s) FROM (
        SELECT edition, game, realm, region, race, cf, -1 s FROM (SELECT * FROM cd_realm_old EXCEPT ALL SELECT * FROM cd_realm) o
        UNION ALL
        SELECT edition, game, realm, region, race, cf, 1 FROM (SELECT * FROM cd_realm EXCEPT ALL SELECT * FROM cd_realm_old) n) d
    GROUP BY 1, 2, 3, 4, 5, 6 HAVING sum(s) <> 0;
    INSERT INTO wc.census_cnt_realm AS t (edition, game, realm, region, race, cf, n)
    SELECT * FROM cd_agg_realm ORDER BY 1, 2, 3, 4, 5, 6
    ON CONFLICT ON CONSTRAINT census_cnt_realm_k DO UPDATE SET n = t.n + excluded.n;
    DELETE FROM wc.census_cnt_realm t USING cd_agg_realm k
     WHERE t.n = 0 AND (t.edition, t.game, t.realm) = (k.edition, k.game, k.realm)
       AND t.region IS NOT DISTINCT FROM k.region AND t.race IS NOT DISTINCT FROM k.race AND t.cf IS NOT DISTINCT FROM k.cf;

    DELETE FROM wc.census_realm_member r USING (SELECT * FROM cd_realm_old EXCEPT ALL SELECT * FROM cd_realm) o
     WHERE r.edition = o.edition AND r.identity = o.identity;
    INSERT INTO wc.census_realm_member
    SELECT * FROM (SELECT * FROM cd_realm EXCEPT ALL SELECT * FROM cd_realm_old) n ORDER BY identity;

    -- Guild activity since GUILD_ACTIVITY_START (2026-09-23T05:00:00Z).
    INSERT INTO cd_active
    SELECT m.edition, m.pg, m.identity, m.cgame, m.guild FROM wc.census_member m
     WHERE m.edition = p_edition AND m.identity = ANY (p_ids) AND m.counted
       AND btrim(coalesce(m.guild, '')) <> '' AND m.last_seen >= 1790139600;
    INSERT INTO cd_active_old SELECT * FROM wc.census_guild_active_member
     WHERE edition = p_edition AND identity = ANY (p_ids) ORDER BY pg, identity FOR UPDATE;
    INSERT INTO cd_agg_active
    SELECT edition, cgame, guild, sum(s) FROM (
        SELECT edition, cgame, guild, -1 s FROM (SELECT * FROM cd_active_old EXCEPT ALL SELECT * FROM cd_active) o
        UNION ALL
        SELECT edition, cgame, guild, 1 FROM (SELECT * FROM cd_active EXCEPT ALL SELECT * FROM cd_active_old) n) d
    GROUP BY 1, 2, 3 HAVING sum(s) <> 0;
    INSERT INTO wc.census_cnt_guild_active AS t (edition, cgame, guild, n)
    SELECT * FROM cd_agg_active ORDER BY 1, 2, 3
    ON CONFLICT (edition, cgame, guild) DO UPDATE SET n = t.n + excluded.n;
    DELETE FROM wc.census_cnt_guild_active t USING cd_agg_active k
     WHERE t.n = 0 AND (t.edition, t.cgame, t.guild) = (k.edition, k.cgame, k.guild);
    DELETE FROM wc.census_guild_active_member a USING (SELECT * FROM cd_active_old EXCEPT ALL SELECT * FROM cd_active) o
     WHERE (a.edition, a.pg, a.identity) = (o.edition, o.pg, o.identity);
    INSERT INTO wc.census_guild_active_member
    SELECT * FROM (SELECT * FROM cd_active EXCEPT ALL SELECT * FROM cd_active_old) n ORDER BY pg, identity;

    -- Sighting days: sweep sightings, first and last seen, in collections of this edition.

    INSERT INTO wc.collection (edition, cgame)
    SELECT DISTINCT p_edition, coalesce(a.alias, s.game) FROM cd_src s
      JOIN marketlens_import.datasets d ON d.game = s.game AND d.source_game = p_edition
      LEFT JOIN wc.collection_alias a ON a.old_game = s.game
     ORDER BY 2
    ON CONFLICT (edition, cgame) DO NOTHING;

    INSERT INTO cd_seen
    SELECT DISTINCT k.id, x.identity, x.day FROM (
        SELECT s.game, s.id AS identity, (o.observed_at / 86400)::int AS day
          FROM cd_src s JOIN marketlens_import.character_location_observations o
            ON o.character_key = s.character_key AND o.game = s.game AND o.source_game = s.source_game
        UNION ALL
        SELECT s.game, s.id, (c.first_seen / 86400)::int FROM cd_src s JOIN marketlens_import.characters c
            ON c.game = s.game AND c.source_game = s.source_game AND c.character_key = s.character_key
         WHERE c.first_seen IS NOT NULL
        UNION ALL
        SELECT s.game, s.id, (c.last_seen / 86400)::int FROM cd_src s JOIN marketlens_import.characters c
            ON c.game = s.game AND c.source_game = s.source_game AND c.character_key = s.character_key
         WHERE c.last_seen IS NOT NULL) x
      JOIN marketlens_import.datasets d ON d.game = x.game AND d.source_game = p_edition
      LEFT JOIN wc.collection_alias a ON a.old_game = x.game
      JOIN wc.collection k ON k.edition = p_edition AND k.cgame = coalesce(a.alias, x.game);

    INSERT INTO cd_seen_old SELECT s.* FROM wc.census_seen s
     WHERE s.identity = ANY (p_ids) AND s.cid IN (SELECT id FROM wc.collection WHERE edition = p_edition)
     ORDER BY s.cid, s.identity, s.day FOR UPDATE;

    -- Distinct pairs per day: one per (pair, day) row added or removed.
    DELETE FROM cd_agg_day;
    INSERT INTO cd_agg_day
    SELECT day, sum(s) FROM (
        SELECT day, -1 s FROM (SELECT * FROM cd_seen_old EXCEPT SELECT * FROM cd_seen) o
        UNION ALL SELECT day, 1 FROM (SELECT * FROM cd_seen EXCEPT SELECT * FROM cd_seen_old) n) d
    GROUP BY 1 HAVING sum(s) <> 0;
    INSERT INTO wc.census_seen_daily AS t (edition, day, n) SELECT p_edition, day, s FROM cd_agg_day ORDER BY day
    ON CONFLICT (edition, day) DO UPDATE SET n = t.n + excluded.n;
    DELETE FROM wc.census_seen_daily t USING cd_agg_day k WHERE t.n = 0 AND t.edition = p_edition AND t.day = k.day;

    -- Pairs by first day.
    DELETE FROM cd_agg_day;
    INSERT INTO cd_agg_day
    SELECT day, sum(s) FROM (
        SELECT min(day) AS day, -1 s FROM cd_seen_old GROUP BY cid, identity
        UNION ALL SELECT min(day), 1 FROM cd_seen GROUP BY cid, identity) f
    GROUP BY 1 HAVING sum(s) <> 0;
    INSERT INTO wc.census_seen_first AS t (edition, day, n) SELECT p_edition, day, s FROM cd_agg_day ORDER BY day
    ON CONFLICT (edition, day) DO UPDATE SET n = t.n + excluded.n;
    DELETE FROM wc.census_seen_first t USING cd_agg_day k WHERE t.n = 0 AND t.edition = p_edition AND t.day = k.day;

    DELETE FROM wc.census_seen s USING (SELECT * FROM cd_seen_old EXCEPT SELECT * FROM cd_seen) o
     WHERE (s.cid, s.identity, s.day) = (o.cid, o.identity, o.day);
    INSERT INTO wc.census_seen
    SELECT * FROM (SELECT * FROM cd_seen EXCEPT SELECT * FROM cd_seen_old) n ORDER BY 1, 2, 3;
END $$;

-- seen_activity_rows() for one edition, from the sighting days inside the
-- 60-day window plus the first-day and daily counts. Writes changed rows only.
CREATE OR REPLACE FUNCTION wc.census_seen_windows(p_edition text) RETURNS bigint
LANGUAGE plpgsql SECURITY DEFINER SET search_path = pg_catalog, wc AS $$
DECLARE
    l int;
    changed bigint := 0;
    k bigint;
BEGIN
    SELECT max(day) INTO l FROM wc.census_seen_daily WHERE edition = p_edition;
    IF l IS NULL THEN
        DELETE FROM wc.census_seen_spans WHERE edition = p_edition;
        DELETE FROM wc.census_seen_window WHERE edition = p_edition;
        RETURN 0;
    END IF;

    CREATE TEMP TABLE IF NOT EXISTS sw_win (span text, day integer, n bigint) ON COMMIT DROP;
    DELETE FROM sw_win;
    WITH s AS (
        SELECT sn.cid, sn.identity, sn.day FROM wc.census_seen sn
         WHERE sn.day > l - 60 AND sn.cid IN (SELECT id FROM wc.collection WHERE edition = p_edition)
    ), f AS (
        SELECT min(day) FILTER (WHERE day > l - 30) m30, min(day) FILTER (WHERE day > l - 7) m7 FROM s GROUP BY cid, identity
    )
    INSERT INTO sw_win
    SELECT '30', m30, count(*) FROM f WHERE m30 IS NOT NULL GROUP BY m30
    UNION ALL SELECT '7', m7, count(*) FROM f WHERE m7 IS NOT NULL GROUP BY m7
    UNION ALL SELECT 'all', day, n FROM wc.census_seen_first WHERE edition = p_edition
    UNION ALL SELECT 'day', day, n FROM wc.census_seen_daily WHERE edition = p_edition AND day > l - 30;

    DELETE FROM wc.census_seen_window w
     WHERE w.edition = p_edition AND NOT EXISTS (SELECT 1 FROM sw_win x WHERE (x.span, x.day, x.n) = (w.span, w.day, w.n));
    GET DIAGNOSTICS k = ROW_COUNT; changed := changed + k;
    INSERT INTO wc.census_seen_window (edition, span, day, n)
    SELECT p_edition, span, day, n FROM sw_win x
     WHERE NOT EXISTS (SELECT 1 FROM wc.census_seen_window w WHERE w.edition = p_edition AND (w.span, w.day, w.n) = (x.span, x.day, x.n))
     ORDER BY span, day;
    GET DIAGNOSTICS k = ROW_COUNT; changed := changed + k;

    INSERT INTO wc.census_seen_spans AS t (edition, last_day, n7, p7, n30, p30, nall, pall)
    SELECT p_edition, l,
           count(DISTINCT (cid, identity)) FILTER (WHERE day > l - 7),
           count(DISTINCT (cid, identity)) FILTER (WHERE day > l - 14 AND day <= l - 7),
           count(DISTINCT (cid, identity)) FILTER (WHERE day > l - 30),
           count(DISTINCT (cid, identity)) FILTER (WHERE day > l - 60 AND day <= l - 30),
           (SELECT coalesce(sum(n), 0) FROM wc.census_seen_first WHERE edition = p_edition),
           (SELECT coalesce(sum(n), 0) FROM wc.census_seen_first WHERE edition = p_edition AND day <= l - 30)
      FROM wc.census_seen WHERE day > l - 60 AND cid IN (SELECT id FROM wc.collection WHERE edition = p_edition)
    ON CONFLICT (edition) DO UPDATE SET last_day = excluded.last_day, n7 = excluded.n7, p7 = excluded.p7, n30 = excluded.n30,
        p30 = excluded.p30, nall = excluded.nall, pall = excluded.pall, updated_at = now()
     WHERE (t.last_day, t.n7, t.p7, t.n30, t.p30, t.nall, t.pall)
           IS DISTINCT FROM (excluded.last_day, excluded.n7, excluded.p7, excluded.n30, excluded.p30, excluded.nall, excluded.pall);
    GET DIAGNOSTICS k = ROW_COUNT;
    RETURN changed + k;
END $$;

-- Week/day counts of the realm rows: winners seen within a week (a day) of
-- their raw collection's newest census member. Changed rows only.
CREATE OR REPLACE FUNCTION wc.census_realm_windows(p_edition text) RETURNS bigint
LANGUAGE plpgsql SECURITY DEFINER SET search_path = pg_catalog, wc AS $$
DECLARE changed bigint := 0; k bigint;
BEGIN
    CREATE TEMP TABLE IF NOT EXISTS rw_new (game text, realm text, region text, race text, cf text, week_count bigint, day_count bigint) ON COMMIT DROP;
    DELETE FROM rw_new;
    WITH games AS (
        SELECT g.game, (SELECT max(m.last_seen) FROM wc.census_member m WHERE m.edition = p_edition AND m.game = g.game) latest
          FROM (SELECT DISTINCT game FROM wc.census_cnt_realm WHERE edition = p_edition) g
    )
    INSERT INTO rw_new
    SELECT r.game, r.realm, r.region, r.race, r.cf, count(*), count(*) FILTER (WHERE r.last_seen >= g.latest - 86400)
      FROM games g JOIN wc.census_realm_member r
        ON r.edition = p_edition AND r.game = g.game AND r.last_seen >= g.latest - 604800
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

-- The realm list as realm_explorer_rows() returns it.
CREATE VIEW wc.census_realm_rows AS
SELECT c.edition, c.game, c.realm, c.region AS collection_region, c.race, c.cf, c.n,
       coalesce(r.week_count, 0) AS week_count, coalesce(r.day_count, 0) AS day_count
  FROM wc.census_cnt_realm c
  LEFT JOIN wc.census_realm_recent r
    ON (r.edition, r.game, r.realm) = (c.edition, c.game, c.realm)
   AND r.region IS NOT DISTINCT FROM c.region AND r.race IS NOT DISTINCT FROM c.race AND r.cf IS NOT DISTINCT FROM c.cf;

REVOKE ALL ON FUNCTION wc.census_apply_derived(text, bigint[]), wc.census_seen_windows(text), wc.census_realm_windows(text) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION wc.census_apply_derived(text, bigint[]), wc.census_seen_windows(text), wc.census_realm_windows(text)
    TO wc_worker, wc_maint;
GRANT SELECT ON wc.collection, wc.census_cnt_realm, wc.census_realm_recent, wc.census_realm_rows, wc.census_cnt_guild_active,
                wc.census_seen_daily, wc.census_seen_first, wc.census_seen_spans, wc.census_seen_window TO wc_web, wc_ingest;

INSERT INTO wc.job (name, area, owner, every) VALUES
    ('census_seen_windows', 'census', 'claude', '15 minutes'),
    ('census_realm_windows', 'census', 'claude', '15 minutes')
ON CONFLICT (name) DO NOTHING;
