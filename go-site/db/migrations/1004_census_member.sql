-- 1004_census_member: census membership and running counts (owner: Claude).
--
-- Replaces census_characters (a full copy of characters plus cgame and rn)
-- and the census pass. One row per (edition, partition, identity): the
-- character's newest characters row in that partition, exactly as
-- census_characters_live_sql() ranks it (rn = 1):
--   partition = the canonical collection (alias or itself); for mop-classic
--               (connected realms) '' so the ranking spans collections;
--   order     = last_seen DESC, game COLLATE "C".
-- counted = the row's collection is in datasets for the edition, as the
-- census rollups require.
--
-- Maintained by the 'census' feed consumer, state-based: for each changed
-- identity the new member rows are computed from the authoritative rows,
-- compared with the stored ones, and only differences are written and
-- applied to the counters. Unchanged characters cost a read and no writes.
--
-- Source rows per identity come from both identity mappings: the transition
-- bridge (wc.legacy_identity) and native ingest
-- (marketlens_import.ingest_character_identity).

-- Canonical collection names (collection_aliases()). Maintained by the census
-- worker; on the staging copy seeded from the published census_aliases.
CREATE TABLE wc.collection_alias (
    old_game text PRIMARY KEY,
    alias    text NOT NULL
);

CREATE TABLE wc.census_member (
    edition       text NOT NULL,
    pg            text NOT NULL,
    identity      bigint NOT NULL,
    game          text NOT NULL,
    character_key text NOT NULL,
    cgame         text NOT NULL,
    race          text,
    class_file    text,
    level         bigint,
    guild         text,
    zone          text,
    last_seen     bigint NOT NULL,
    counted       boolean NOT NULL,
    PRIMARY KEY (edition, pg, identity)
) WITH (fillfactor = 80);
-- Window edges, latest-per-collection and collection listings (index-only).
CREATE INDEX census_member_seen ON wc.census_member (edition, cgame, last_seen) INCLUDE (race, zone, level, counted);
-- Guild member listings.
CREATE INDEX census_member_guild ON wc.census_member (edition, cgame, guild) WHERE counted AND guild <> '';
CREATE INDEX census_member_identity ON wc.census_member (identity);
-- Reconcile one raw collection's members.
CREATE INDEX census_member_game ON wc.census_member (edition, game);

-- Running counts, the same shapes as the interim census_cnt_* tables.
CREATE TABLE wc.census_cnt_combo (
    edition text NOT NULL, cgame text NOT NULL, race text, cf text, n bigint NOT NULL,
    CONSTRAINT census_cnt_combo_k UNIQUE NULLS NOT DISTINCT (edition, cgame, race, cf)
) WITH (fillfactor = 70);
CREATE TABLE wc.census_cnt_race_day (
    edition text NOT NULL, cgame text NOT NULL, race text NOT NULL, day bigint NOT NULL, n bigint NOT NULL,
    CONSTRAINT census_cnt_race_day_k UNIQUE (edition, cgame, race, day)
) WITH (fillfactor = 70);
CREATE TABLE wc.census_cnt_guild (
    edition text NOT NULL, cgame text NOT NULL, guild text NOT NULL, n bigint NOT NULL,
    CONSTRAINT census_cnt_guild_k UNIQUE (edition, cgame, guild)
) WITH (fillfactor = 70);
CREATE TABLE wc.census_cnt_zone_day (
    edition text NOT NULL, cgame text NOT NULL, zone text NOT NULL, level bigint, day bigint NOT NULL, n bigint NOT NULL,
    CONSTRAINT census_cnt_zone_day_k UNIQUE NULLS NOT DISTINCT (edition, cgame, zone, level, day)
) WITH (fillfactor = 70);

-- Newest last_seen per (edition, canonical collection): census_latest.
-- Recomputed for the collections each batch touched, by one backward probe of
-- census_member_seen per collection.
CREATE TABLE wc.census_latest (
    edition text NOT NULL,
    cgame   text NOT NULL,
    latest  bigint NOT NULL,
    PRIMARY KEY (edition, cgame)
);

-- Progress of a bounded collection reconcile.
CREATE TABLE wc.census_collection_cursor (
    edition text NOT NULL,
    game    text NOT NULL,
    after   bigint NOT NULL DEFAULT 0,
    PRIMARY KEY (edition, game)
);

-- Session scratch tables, created once per session (ON COMMIT DELETE ROWS),
-- so batches do not churn the catalog.
CREATE OR REPLACE FUNCTION wc.census_scratch() RETURNS void
LANGUAGE plpgsql AS $$
BEGIN
    IF to_regclass('pg_temp.cm_new') IS NULL THEN
        CREATE TEMP TABLE cm_new (LIKE wc.census_member) ON COMMIT DELETE ROWS;
        CREATE TEMP TABLE cm_old (LIKE wc.census_member) ON COMMIT DELETE ROWS;
        CREATE TEMP TABLE cm_delta (edition text, cgame text, race text, cf text, guild text, zone text,
                                    level bigint, day bigint, s int) ON COMMIT DELETE ROWS;
    END IF;
END $$;

-- Recompute the members of p_ids in p_edition; apply differences to the
-- members and counters. Returns the number of member rows that changed.
CREATE OR REPLACE FUNCTION wc.census_apply(p_edition text, p_ids bigint[])
RETURNS int
LANGUAGE plpgsql SECURITY DEFINER SET search_path = pg_catalog, wc AS $$
DECLARE
    src text;
    changed int;
BEGIN
    PERFORM wc.census_scratch();
    -- Several calls can share one transaction (a character batch and a
    -- collection reconcile): start from empty scratch tables each time.
    DELETE FROM cm_new; DELETE FROM cm_old; DELETE FROM cm_delta;
    -- Serialize workers per identity (member rows may not exist yet).
    PERFORM pg_advisory_xact_lock(h) FROM (
        SELECT DISTINCT hashtextextended('wccensus:' || p_edition || ':' || id, 0) h FROM unnest(p_ids) id) s ORDER BY h;

    src := 'SELECT game, source_game, character_key, id FROM wc.legacy_identity WHERE source_game = $1 AND id = ANY ($2)';
    IF to_regclass('marketlens_import.ingest_character_identity') IS NOT NULL THEN
        src := src || ' UNION SELECT game, source_game, character_key, identity_id FROM marketlens_import.ingest_character_identity
                         WHERE source_game = $1 AND identity_id = ANY ($2)';
    END IF;

    EXECUTE format($q$
        INSERT INTO cm_new
        SELECT DISTINCT ON (y.pg, m.id)
               $1, y.pg, m.id, c.game, c.character_key, x.cg, c.race, c.class_file, c.level, c.guild, c.zone, c.last_seen,
               d.game IS NOT NULL
          FROM (%s) m(game, source_game, character_key, id)
          JOIN marketlens_import.characters c
            ON c.game = m.game AND c.source_game = m.source_game AND c.character_key = m.character_key
          LEFT JOIN wc.collection_alias a ON a.old_game = c.game
          CROSS JOIN LATERAL (SELECT coalesce(a.alias, c.game) AS cg) x
          CROSS JOIN LATERAL (SELECT CASE WHEN $1 = 'mop-classic' THEN '' ELSE x.cg END AS pg) y
          LEFT JOIN marketlens_import.datasets d ON d.game = c.game AND d.source_game = c.source_game
         ORDER BY y.pg, m.id, c.last_seen DESC, c.game COLLATE "C"$q$, src)
    USING p_edition, p_ids;

    INSERT INTO cm_old
    SELECT m.* FROM wc.census_member m
     WHERE m.edition = p_edition AND m.identity = ANY (p_ids)
     ORDER BY m.pg, m.identity
       FOR UPDATE;

    -- Rows that differ, signed: -1 old, +1 new. Unchanged rows drop out.
    INSERT INTO cm_delta (edition, cgame, race, cf, guild, zone, level, day, s)
    SELECT edition, cgame, race, class_file, guild, coalesce(nullif(btrim(zone), ''), 'Unknown'), level, last_seen / 86400, -1
      FROM (SELECT * FROM cm_old EXCEPT ALL SELECT * FROM cm_new) g WHERE counted
    UNION ALL
    SELECT edition, cgame, race, class_file, guild, coalesce(nullif(btrim(zone), ''), 'Unknown'), level, last_seen / 86400, 1
      FROM (SELECT * FROM cm_new EXCEPT ALL SELECT * FROM cm_old) a WHERE counted;

    DELETE FROM wc.census_member m
     USING (SELECT * FROM cm_old EXCEPT ALL SELECT * FROM cm_new) g
     WHERE m.edition = g.edition AND m.pg = g.pg AND m.identity = g.identity;
    INSERT INTO wc.census_member
    SELECT * FROM (SELECT * FROM cm_new EXCEPT ALL SELECT * FROM cm_old) a ORDER BY pg, identity;
    GET DIAGNOSTICS changed = ROW_COUNT;

    -- Counters, in key order; then drop rows that reached zero.
    INSERT INTO wc.census_cnt_combo AS t (edition, cgame, race, cf, n)
    SELECT edition, cgame, race, cf, sum(s) FROM cm_delta GROUP BY 1, 2, 3, 4 HAVING sum(s) <> 0 ORDER BY 1, 2, 3, 4
    ON CONFLICT ON CONSTRAINT census_cnt_combo_k DO UPDATE SET n = t.n + excluded.n;
    INSERT INTO wc.census_cnt_race_day AS t (edition, cgame, race, day, n)
    SELECT edition, cgame, race, day, sum(s) FROM cm_delta WHERE race IS NOT NULL GROUP BY 1, 2, 3, 4 HAVING sum(s) <> 0 ORDER BY 1, 2, 3, 4
    ON CONFLICT ON CONSTRAINT census_cnt_race_day_k DO UPDATE SET n = t.n + excluded.n;
    INSERT INTO wc.census_cnt_guild AS t (edition, cgame, guild, n)
    SELECT edition, cgame, guild, sum(s) FROM cm_delta WHERE btrim(coalesce(guild, '')) <> '' GROUP BY 1, 2, 3 HAVING sum(s) <> 0 ORDER BY 1, 2, 3
    ON CONFLICT ON CONSTRAINT census_cnt_guild_k DO UPDATE SET n = t.n + excluded.n;
    INSERT INTO wc.census_cnt_zone_day AS t (edition, cgame, zone, level, day, n)
    SELECT edition, cgame, zone, level, day, sum(s) FROM cm_delta GROUP BY 1, 2, 3, 4, 5 HAVING sum(s) <> 0 ORDER BY 1, 2, 3, 4, 5
    ON CONFLICT ON CONSTRAINT census_cnt_zone_day_k DO UPDATE SET n = t.n + excluded.n;

    DELETE FROM wc.census_cnt_combo t USING (SELECT DISTINCT edition, cgame, race, cf FROM cm_delta) k
     WHERE t.n = 0 AND (t.edition, t.cgame) = (k.edition, k.cgame) AND t.race IS NOT DISTINCT FROM k.race AND t.cf IS NOT DISTINCT FROM k.cf;
    DELETE FROM wc.census_cnt_race_day t USING (SELECT DISTINCT edition, cgame, race, day FROM cm_delta) k
     WHERE t.n = 0 AND (t.edition, t.cgame, t.race, t.day) = (k.edition, k.cgame, k.race, k.day);
    DELETE FROM wc.census_cnt_guild t USING (SELECT DISTINCT edition, cgame, guild FROM cm_delta) k
     WHERE t.n = 0 AND (t.edition, t.cgame, t.guild) = (k.edition, k.cgame, k.guild);
    DELETE FROM wc.census_cnt_zone_day t USING (SELECT DISTINCT edition, cgame, zone, level, day FROM cm_delta) k
     WHERE t.n = 0 AND (t.edition, t.cgame, t.zone, t.day) = (k.edition, k.cgame, k.zone, k.day) AND t.level IS NOT DISTINCT FROM k.level;

    -- Newest sighting of each touched collection.
    WITH touched AS (
        SELECT DISTINCT edition, cgame FROM cm_old UNION SELECT DISTINCT edition, cgame FROM cm_new
    ), now_latest AS (
        SELECT t.edition, t.cgame,
               (SELECT max(m.last_seen) FROM wc.census_member m WHERE m.edition = t.edition AND m.cgame = t.cgame) AS latest
          FROM touched t
    ), del AS (
        DELETE FROM wc.census_latest l USING now_latest n
         WHERE l.edition = n.edition AND l.cgame = n.cgame AND n.latest IS NULL
    )
    INSERT INTO wc.census_latest (edition, cgame, latest)
    SELECT edition, cgame, latest FROM now_latest WHERE latest IS NOT NULL ORDER BY 1, 2
    ON CONFLICT (edition, cgame) DO UPDATE SET latest = excluded.latest
     WHERE wc.census_latest.latest IS DISTINCT FROM excluded.latest;

    RETURN changed;
END $$;

INSERT INTO wc.feed_consumer (name, owner, kinds)
VALUES ('census', 'claude', '{character,collection}')
ON CONFLICT (name) DO UPDATE SET kinds = excluded.kinds;

-- Staging: seed the alias table from the published legacy aliases.
DO $$ BEGIN
    IF to_regclass('marketlens_import.census_aliases') IS NOT NULL THEN
        INSERT INTO wc.collection_alias (old_game, alias)
        SELECT DISTINCT ON (old_game) old_game, alias FROM marketlens_import.census_aliases ORDER BY old_game, seq
        ON CONFLICT DO NOTHING;
    END IF;
END $$;

REVOKE ALL ON FUNCTION wc.census_apply(text, bigint[]) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION wc.census_apply(text, bigint[]) TO wc_worker, wc_maint;
GRANT SELECT ON wc.census_member, wc.census_cnt_combo, wc.census_cnt_race_day, wc.census_cnt_guild,
                wc.census_cnt_zone_day, wc.census_latest, wc.collection_alias TO wc_web, wc_ingest;
