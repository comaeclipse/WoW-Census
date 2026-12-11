-- 1014_compact_members: census state in less space (owner: Claude).
--
-- Staging measured the applied state at ~2.4 KB per character (17 GB at 6.9M
-- characters), mostly repeated text (collection names, race, class, guild,
-- zone, realm) in tables and in their indexes. This migration:
--   * adds wc.word, a dictionary of those strings;
--   * stores census members and realm winners with word ids
--     (wc.census_member_s, wc.census_realm_member_s). Views named like the old
--     tables, with the same columns in the same order, decode them, so readers
--     are unchanged (LEFT JOINs on the unique word id, so a reader pays only for
--     the columns it uses);
--   * drops wc.census_guild_active_member and wc.census_guild_scope_member:
--     their old state is exactly the old member rows census_apply already holds
--     in the same transaction (cm_old), so the deltas come from cm_old/cm_new;
--   * keys wc.census_seen by (identity, cid, day), which serves the per-identity
--     reads without a separate index;
--   * drops census_member_game_seen (no reader since 1010) and keeps a small
--     (edition, game, identity) index for collection reconciles.
-- Existing rows are converted in place.

CREATE TABLE wc.word (
    id integer GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    w  text NOT NULL UNIQUE
);

-- Adds missing words only (no sequence values spent on words that exist).
CREATE OR REPLACE FUNCTION wc.words(p text[]) RETURNS void
LANGUAGE sql SECURITY DEFINER SET search_path = pg_catalog, wc AS $$
    INSERT INTO wc.word (w)
    SELECT x FROM (SELECT DISTINCT x FROM unnest(p) x WHERE x IS NOT NULL) d
     WHERE NOT EXISTS (SELECT 1 FROM wc.word o WHERE o.w = d.x)
     ORDER BY x
    ON CONFLICT (w) DO NOTHING
$$;

-- Members -----------------------------------------------------------------

SELECT wc.words(ARRAY(SELECT DISTINCT x FROM wc.census_member m,
    LATERAL unnest(ARRAY[m.pg, m.game, m.cgame, m.race, m.class_file, m.guild, m.zone]) x));

CREATE TABLE wc.census_member_s (
    identity      bigint NOT NULL,
    last_seen     bigint NOT NULL,
    pg            integer NOT NULL,
    game          integer NOT NULL,
    cgame         integer NOT NULL,
    race          integer,
    class_file    integer,
    guild         integer,
    zone          integer,
    level         integer,
    counted       boolean NOT NULL,
    edition       text NOT NULL,
    character_key text NOT NULL,
    PRIMARY KEY (edition, pg, identity)
) WITH (fillfactor = 90);

INSERT INTO wc.census_member_s (identity, last_seen, pg, game, cgame, race, class_file, guild, zone, level, counted, edition, character_key)
SELECT m.identity, m.last_seen, wp.id, wg.id, wc_.id, wr.id, wk.id, wu.id, wz.id, m.level::integer, m.counted, m.edition, m.character_key
  FROM wc.census_member m
  JOIN wc.word wp ON wp.w = m.pg
  JOIN wc.word wg ON wg.w = m.game
  JOIN wc.word wc_ ON wc_.w = m.cgame
  LEFT JOIN wc.word wr ON wr.w = m.race
  LEFT JOIN wc.word wk ON wk.w = m.class_file
  LEFT JOIN wc.word wu ON wu.w = m.guild
  LEFT JOIN wc.word wz ON wz.w = m.zone
 ORDER BY m.edition, wp.id, m.identity;

DO $$ BEGIN
    IF (SELECT count(*) FROM wc.census_member) <> (SELECT count(*) FROM wc.census_member_s) THEN
        RAISE EXCEPTION 'census_member conversion lost rows';
    END IF;
END $$;
DROP TABLE wc.census_member;

CREATE INDEX census_member_s_seen ON wc.census_member_s (edition, cgame, last_seen);
CREATE INDEX census_member_s_guild ON wc.census_member_s (edition, cgame, guild) WHERE counted AND guild IS NOT NULL;
CREATE INDEX census_member_s_identity ON wc.census_member_s (identity);
CREATE INDEX census_member_s_game ON wc.census_member_s (edition, game, identity);

CREATE VIEW wc.census_member AS
SELECT m.edition, wp.w AS pg, m.identity, wg.w AS game, m.character_key, wc_.w AS cgame,
       wr.w AS race, wk.w AS class_file, m.level::bigint AS level, wu.w AS guild, wz.w AS zone,
       m.last_seen, m.counted
  FROM wc.census_member_s m
  LEFT JOIN wc.word wp ON wp.id = m.pg
  LEFT JOIN wc.word wg ON wg.id = m.game
  LEFT JOIN wc.word wc_ ON wc_.id = m.cgame
  LEFT JOIN wc.word wr ON wr.id = m.race
  LEFT JOIN wc.word wk ON wk.id = m.class_file
  LEFT JOIN wc.word wu ON wu.id = m.guild
  LEFT JOIN wc.word wz ON wz.id = m.zone;

-- Realm winners -------------------------------------------------------------

SELECT wc.words(ARRAY(SELECT DISTINCT x FROM wc.census_realm_member r,
    LATERAL unnest(ARRAY[r.game, r.realm, r.region, r.race, r.cf]) x));

CREATE TABLE wc.census_realm_member_s (
    identity  bigint NOT NULL,
    last_seen bigint NOT NULL,
    game      integer NOT NULL,
    realm     integer NOT NULL,
    region    integer,
    race      integer,
    cf        integer,
    edition   text NOT NULL,
    PRIMARY KEY (edition, identity)
) WITH (fillfactor = 90);

INSERT INTO wc.census_realm_member_s (identity, last_seen, game, realm, region, race, cf, edition)
SELECT r.identity, r.last_seen, wg.id, wl.id, wn.id, wr.id, wk.id, r.edition
  FROM wc.census_realm_member r
  JOIN wc.word wg ON wg.w = r.game
  JOIN wc.word wl ON wl.w = r.realm
  LEFT JOIN wc.word wn ON wn.w = r.region
  LEFT JOIN wc.word wr ON wr.w = r.race
  LEFT JOIN wc.word wk ON wk.w = r.cf
 ORDER BY r.edition, r.identity;

DO $$ BEGIN
    IF (SELECT count(*) FROM wc.census_realm_member) <> (SELECT count(*) FROM wc.census_realm_member_s) THEN
        RAISE EXCEPTION 'census_realm_member conversion lost rows';
    END IF;
END $$;
DROP TABLE wc.census_realm_member;
CREATE INDEX census_realm_member_s_seen ON wc.census_realm_member_s (edition, game, last_seen);

CREATE VIEW wc.census_realm_member AS
SELECT r.edition, r.identity, wg.w AS game, wl.w AS realm, wn.w AS region, wr.w AS race, wk.w AS cf, r.last_seen
  FROM wc.census_realm_member_s r
  LEFT JOIN wc.word wg ON wg.id = r.game
  LEFT JOIN wc.word wl ON wl.id = r.realm
  LEFT JOIN wc.word wn ON wn.id = r.region
  LEFT JOIN wc.word wr ON wr.id = r.race
  LEFT JOIN wc.word wk ON wk.id = r.cf;

-- Guild activity and scopes now come from cm_old / cm_new.
DROP TABLE wc.census_guild_active_member;
DROP TABLE wc.census_guild_scope_member;

-- Sighting days: identity-first key.
ALTER TABLE wc.census_seen DROP CONSTRAINT census_seen_pkey;
DROP INDEX wc.census_seen_identity;
ALTER TABLE wc.census_seen ADD PRIMARY KEY (identity, cid, day);

-- Functions -----------------------------------------------------------------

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

CREATE OR REPLACE FUNCTION wc.census_apply(p_edition text, p_ids bigint[])
RETURNS int
LANGUAGE plpgsql SECURITY DEFINER SET search_path = pg_catalog, wc AS $$
DECLARE
    src text;
    changed int;
BEGIN
    PERFORM wc.census_scratch();
    DELETE FROM cm_new; DELETE FROM cm_old; DELETE FROM cm_delta;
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

    -- Old rows: lock the stored rows, read them decoded.
    PERFORM 1 FROM wc.census_member_s s
      WHERE s.edition = p_edition AND s.identity = ANY (p_ids) ORDER BY s.pg, s.identity FOR UPDATE;
    INSERT INTO cm_old
    SELECT m.* FROM wc.census_member m WHERE m.edition = p_edition AND m.identity = ANY (p_ids);

    INSERT INTO cm_delta (edition, cgame, race, cf, guild, zone, level, day, s)
    SELECT edition, cgame, race, class_file, guild, coalesce(nullif(btrim(zone), ''), 'Unknown'), level, last_seen / 86400, -1
      FROM (SELECT * FROM cm_old EXCEPT ALL SELECT * FROM cm_new) g WHERE counted
    UNION ALL
    SELECT edition, cgame, race, class_file, guild, coalesce(nullif(btrim(zone), ''), 'Unknown'), level, last_seen / 86400, 1
      FROM (SELECT * FROM cm_new EXCEPT ALL SELECT * FROM cm_old) a WHERE counted;

    DELETE FROM wc.census_member_s m
     USING (SELECT * FROM cm_old EXCEPT ALL SELECT * FROM cm_new) g, wc.word wp
     WHERE wp.w = g.pg AND m.edition = g.edition AND m.pg = wp.id AND m.identity = g.identity;

    PERFORM wc.words(ARRAY(SELECT DISTINCT x FROM cm_new n,
        LATERAL unnest(ARRAY[n.pg, n.game, n.cgame, n.race, n.class_file, n.guild, n.zone]) x));
    INSERT INTO wc.census_member_s (identity, last_seen, pg, game, cgame, race, class_file, guild, zone, level, counted, edition, character_key)
    SELECT a.identity, a.last_seen, wp.id, wg.id, wc_.id, wr.id, wk.id, wu.id, wz.id, a.level::integer, a.counted, a.edition, a.character_key
      FROM (SELECT * FROM cm_new EXCEPT ALL SELECT * FROM cm_old) a
      JOIN wc.word wp ON wp.w = a.pg
      JOIN wc.word wg ON wg.w = a.game
      JOIN wc.word wc_ ON wc_.w = a.cgame
      LEFT JOIN wc.word wr ON wr.w = a.race
      LEFT JOIN wc.word wk ON wk.w = a.class_file
      LEFT JOIN wc.word wu ON wu.w = a.guild
      LEFT JOIN wc.word wz ON wz.w = a.zone
     ORDER BY wp.id, a.identity;
    GET DIAGNOSTICS changed = ROW_COUNT;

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
               (SELECT max(m.last_seen) FROM wc.census_member_s m JOIN wc.word w ON w.id = m.cgame
                 WHERE m.edition = t.edition AND w.w = t.cgame) AS latest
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

CREATE OR REPLACE FUNCTION wc.census_derived_scratch() RETURNS void
LANGUAGE plpgsql AS $$
BEGIN
    IF to_regclass('pg_temp.cd_realm') IS NULL THEN
        CREATE TEMP TABLE cd_realm (LIKE wc.census_realm_member) ON COMMIT DELETE ROWS;
        CREATE TEMP TABLE cd_realm_old (LIKE wc.census_realm_member) ON COMMIT DELETE ROWS;
        CREATE TEMP TABLE cd_active (edition text, pg text, identity bigint, cgame text, guild text) ON COMMIT DELETE ROWS;
        CREATE TEMP TABLE cd_active_old (edition text, pg text, identity bigint, cgame text, guild text) ON COMMIT DELETE ROWS;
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
    -- census_apply took the per-identity advisory locks in this transaction and
    -- left the old and new member rows of p_ids in cm_old and cm_new.

    src := 'SELECT game, source_game, character_key, id FROM wc.legacy_identity WHERE source_game = $1 AND id = ANY ($2)';
    IF to_regclass('marketlens_import.ingest_character_identity') IS NOT NULL THEN
        src := src || ' UNION SELECT game, source_game, character_key, identity_id FROM marketlens_import.ingest_character_identity
                         WHERE source_game = $1 AND identity_id = ANY ($2)';
    END IF;
    EXECUTE 'INSERT INTO cd_src ' || src USING p_edition, p_ids;

    -- Realm winner (see 1007).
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
    PERFORM 1 FROM wc.census_realm_member_s r
      WHERE r.edition = p_edition AND r.identity = ANY (p_ids) ORDER BY r.identity FOR UPDATE;
    INSERT INTO cd_realm_old SELECT * FROM wc.census_realm_member
     WHERE edition = p_edition AND identity = ANY (p_ids);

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

    DELETE FROM wc.census_realm_member_s r USING (SELECT * FROM cd_realm_old EXCEPT ALL SELECT * FROM cd_realm) o
     WHERE r.edition = o.edition AND r.identity = o.identity;
    PERFORM wc.words(ARRAY(SELECT DISTINCT x FROM cd_realm n, LATERAL unnest(ARRAY[n.game, n.realm, n.region, n.race, n.cf]) x));
    INSERT INTO wc.census_realm_member_s (identity, last_seen, game, realm, region, race, cf, edition)
    SELECT n.identity, n.last_seen, wg.id, wl.id, wn.id, wr.id, wk.id, n.edition
      FROM (SELECT * FROM cd_realm EXCEPT ALL SELECT * FROM cd_realm_old) n
      JOIN wc.word wg ON wg.w = n.game
      JOIN wc.word wl ON wl.w = n.realm
      LEFT JOIN wc.word wn ON wn.w = n.region
      LEFT JOIN wc.word wr ON wr.w = n.race
      LEFT JOIN wc.word wk ON wk.w = n.cf
     ORDER BY n.identity;

    -- Guild activity since GUILD_ACTIVITY_START (2026-09-23T05:00:00Z), old and
    -- new from the member rows census_apply compared.
    INSERT INTO cd_active
    SELECT m.edition, m.pg, m.identity, m.cgame, m.guild FROM cm_new m
     WHERE m.counted AND btrim(coalesce(m.guild, '')) <> '' AND m.last_seen >= 1790139600;
    INSERT INTO cd_active_old
    SELECT m.edition, m.pg, m.identity, m.cgame, m.guild FROM cm_old m
     WHERE m.counted AND btrim(coalesce(m.guild, '')) <> '' AND m.last_seen >= 1790139600;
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

    -- Sighting days (see 1007).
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
     ORDER BY s.identity, s.cid, s.day FOR UPDATE;

    DELETE FROM cd_agg_day;
    INSERT INTO cd_agg_day
    SELECT day, sum(s) FROM (
        SELECT day, -1 s FROM (SELECT * FROM cd_seen_old EXCEPT SELECT * FROM cd_seen) o
        UNION ALL SELECT day, 1 FROM (SELECT * FROM cd_seen EXCEPT SELECT * FROM cd_seen_old) n) d
    GROUP BY 1 HAVING sum(s) <> 0;
    INSERT INTO wc.census_seen_daily AS t (edition, day, n) SELECT p_edition, day, s FROM cd_agg_day ORDER BY day
    ON CONFLICT (edition, day) DO UPDATE SET n = t.n + excluded.n;
    DELETE FROM wc.census_seen_daily t USING cd_agg_day k WHERE t.n = 0 AND t.edition = p_edition AND t.day = k.day;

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
     WHERE (s.identity, s.cid, s.day) = (o.identity, o.cid, o.day);
    INSERT INTO wc.census_seen
    SELECT * FROM (SELECT * FROM cd_seen EXCEPT SELECT * FROM cd_seen_old) n ORDER BY identity, cid, day;
END $$;

CREATE OR REPLACE FUNCTION wc.census_apply_guild_scope(p_edition text, p_ids bigint[])
RETURNS void
LANGUAGE plpgsql SECURITY DEFINER SET search_path = pg_catalog, wc AS $$
BEGIN
    IF p_edition <> 'forever' THEN
        RETURN;
    END IF;
    IF to_regclass('pg_temp.gs_new2') IS NULL THEN
        CREATE TEMP TABLE gs_new2 (identity bigint, scope text, guild text, active boolean) ON COMMIT DELETE ROWS;
        CREATE TEMP TABLE gs_old2 (identity bigint, scope text, guild text, active boolean) ON COMMIT DELETE ROWS;
        CREATE TEMP TABLE gs_delta2 (scope text, guild text, n bigint, n_active bigint) ON COMMIT DELETE ROWS;
    END IF;
    DELETE FROM gs_new2; DELETE FROM gs_old2; DELETE FROM gs_delta2;

    -- New and old from the member rows census_apply compared (cm_new, cm_old).
    INSERT INTO gs_new2
    SELECT m.identity, wc.guild_scope(p_edition, m.cgame), m.guild, bool_or(m.last_seen >= 1790139600)
      FROM cm_new m WHERE m.counted AND btrim(coalesce(m.guild, '')) <> '' GROUP BY 1, 2, 3;
    INSERT INTO gs_old2
    SELECT m.identity, wc.guild_scope(p_edition, m.cgame), m.guild, bool_or(m.last_seen >= 1790139600)
      FROM cm_old m WHERE m.counted AND btrim(coalesce(m.guild, '')) <> '' GROUP BY 1, 2, 3;

    INSERT INTO gs_delta2
    SELECT scope, guild, sum(s), sum(s * a) FROM (
        SELECT scope, guild, -1 s, active::int a FROM gs_old2
        UNION ALL SELECT scope, guild, 1, active::int FROM gs_new2) d
    GROUP BY 1, 2 HAVING sum(s) <> 0 OR sum(s * a) <> 0;

    INSERT INTO wc.census_cnt_guild_scope AS t (edition, scope, guild, n, n_active)
    SELECT p_edition, scope, guild, n, n_active FROM gs_delta2 ORDER BY scope, guild
    ON CONFLICT (edition, scope, guild) DO UPDATE SET n = t.n + excluded.n, n_active = t.n_active + excluded.n_active;
    DELETE FROM wc.census_cnt_guild_scope t USING gs_delta2 k
     WHERE t.edition = p_edition AND t.scope = k.scope AND t.guild = k.guild AND t.n = 0;
END $$;

-- Realm windows read the compact winners directly.
CREATE OR REPLACE FUNCTION wc.census_realm_windows(p_edition text) RETURNS bigint
LANGUAGE plpgsql SECURITY DEFINER SET search_path = pg_catalog, wc AS $$
DECLARE changed bigint := 0; k bigint;
BEGIN
    CREATE TEMP TABLE IF NOT EXISTS rw_new (game text, realm text, region text, race text, cf text, week_count bigint, day_count bigint) ON COMMIT DROP;
    DELETE FROM rw_new;
    INSERT INTO rw_new
    SELECT g.game, wl.w, wn.w, wr.w, wk.w, count(*), count(*) FILTER (WHERE r.last_seen >= g.latest - 86400)
      FROM wc.census_game_latest g
      JOIN wc.word wg ON wg.w = g.game
      JOIN wc.census_realm_member_s r ON r.edition = p_edition AND r.game = wg.id AND r.last_seen >= g.latest - 604800
      JOIN wc.word wl ON wl.id = r.realm
      LEFT JOIN wc.word wn ON wn.id = r.region
      LEFT JOIN wc.word wr ON wr.id = r.race
      LEFT JOIN wc.word wk ON wk.id = r.cf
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

REVOKE ALL ON FUNCTION wc.words(text[]) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION wc.words(text[]) TO wc_worker, wc_maint;
GRANT SELECT ON wc.word, wc.census_member, wc.census_member_s, wc.census_realm_member, wc.census_realm_member_s TO wc_web, wc_ingest;
