-- The joined MAX reads every character in each touched collection. Resolve
-- its unique word first so the existing seen index can stop at the newest row.
-- Preserve NULL for an absent word or deletion of the last member.
DO $$ BEGIN
 IF (SELECT md5(prosrc) FROM pg_proc WHERE oid='wc.census_apply(text,bigint[])'::regprocedure)
 <> 'ca5ec1d2f5a5aafcc1e1d17d0735df35' THEN RAISE EXCEPTION 'review census_apply drift'; END IF;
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
               (SELECT max(m.last_seen) FROM wc.census_member_s m
                 WHERE m.edition = t.edition AND m.cgame = (SELECT id FROM wc.word WHERE w = t.cgame)) AS latest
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
