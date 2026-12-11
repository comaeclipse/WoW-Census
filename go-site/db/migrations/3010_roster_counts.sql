-- 3010_roster_counts: guild active-member counts straight from the roster
-- chunk (owner: Claude, serving range). wc.serve_roster_member stored every
-- member of every roster (19M rows, about 3.4 GB on the Go server) only to count
-- them in the same step; nothing else read it. Same counts, no stored members.
CREATE OR REPLACE FUNCTION wc.serve_roster_step(p_cutoff timestamptz, p_limit int)
RETURNS bigint
LANGUAGE plpgsql SECURITY DEFINER SET search_path = pg_catalog, wc, marketlens_import AS $$
DECLARE
    n bigint := 0;
    got int := 0;
    c wc.serve_roster_cursor%ROWTYPE;
BEGIN
    INSERT INTO wc.serve_roster_cursor (id) VALUES (true) ON CONFLICT DO NOTHING;
    SELECT * INTO c FROM wc.serve_roster_cursor WHERE id;

    IF c.walking THEN
        CREATE TEMP TABLE roster_chunk ON COMMIT DROP AS
        SELECT source_game, region, realm_key, name_key, faction, members, fetched_at
          FROM blizzard_guild_rosters
         WHERE (source_game, region, realm_key, name_key, faction)
               > (c.source_game, c.region, c.realm_key, c.name_key, c.faction)
         ORDER BY 1, 2, 3, 4, 5
         LIMIT p_limit;
    ELSE
        CREATE TEMP TABLE roster_chunk ON COMMIT DROP AS
        SELECT source_game, region, realm_key, name_key, faction, members, fetched_at
          FROM blizzard_guild_rosters
         WHERE fetched_at > c.watermark
         ORDER BY fetched_at, source_game, region, realm_key, name_key, faction
         LIMIT p_limit;
    END IF;
    SELECT count(*) INTO got FROM roster_chunk;

    IF got = 0 THEN
        IF c.walking THEN
            PERFORM wc.serve_roster_profiles(p_cutoff);
            UPDATE wc.serve_roster_cursor
               SET walking = false, watermark = now(),
                   source_game = '', region = '', realm_key = '', name_key = '', faction = '';
        END IF;
        RETURN 0;
    END IF;

    DELETE FROM wc.serve_guild_roster_active a
     USING roster_chunk r
     WHERE a.edition = r.source_game AND a.region = r.region
       AND a.realm_key = r.realm_key AND a.name_key = r.name_key AND a.faction = r.faction;

    INSERT INTO wc.serve_guild_roster_active (edition, region, realm_key, name_key, faction, fetched_at, members)
    SELECT r.source_game, r.region, r.realm_key, r.name_key, r.faction, r.fetched_at,
           (SELECT count(DISTINCT (m->'character'->>'id')::bigint)::int
              FROM jsonb_array_elements(
                     CASE WHEN jsonb_typeof(r.members) = 'array' THEN r.members ELSE '[]'::jsonb END) m
              LEFT JOIN character_armory_profiles p
                ON r.source_game <> 'forever' AND p.source_game = r.source_game AND p.region = r.region
               AND p.character_id = (m->'character'->>'id')::bigint
              LEFT JOIN forever_armory_profiles fp
                ON r.source_game = 'forever' AND fp.region = r.region
               AND fp.character_id = (m->'character'->>'id')::bigint
             WHERE (m->'character'->>'id') ~ '^[0-9]{1,18}$'
               AND (m->'character'->>'id')::bigint <> 0
               AND coalesce(p.last_login_at, fp.last_login_at) >= p_cutoff)
      FROM roster_chunk r;
    GET DIAGNOSTICS n = ROW_COUNT;

    IF c.walking THEN
        UPDATE wc.serve_roster_cursor cur
           SET source_game = r.source_game, region = r.region, realm_key = r.realm_key,
               name_key = r.name_key, faction = r.faction
          FROM (
              SELECT source_game, region, realm_key, name_key, faction FROM roster_chunk
               ORDER BY 1 DESC, 2 DESC, 3 DESC, 4 DESC, 5 DESC LIMIT 1
          ) r
         WHERE cur.id;
        IF got < p_limit THEN
            PERFORM wc.serve_roster_profiles(p_cutoff);
            UPDATE wc.serve_roster_cursor
               SET walking = false, watermark = now(),
                   source_game = '', region = '', realm_key = '', name_key = '', faction = '';
        END IF;
    ELSE
        UPDATE wc.serve_roster_cursor cur
           SET watermark = r.fetched_at
          FROM (SELECT max(fetched_at) AS fetched_at FROM roster_chunk) r
         WHERE cur.id AND r.fetched_at IS NOT NULL;
    END IF;

    INSERT INTO wc.serve_guild_roster_meta (edition, cutoff, calculated_at)
    SELECT DISTINCT source_game, p_cutoff, now() FROM roster_chunk
    ON CONFLICT (edition) DO UPDATE SET cutoff = EXCLUDED.cutoff, calculated_at = EXCLUDED.calculated_at;

    PERFORM wc.invalidate('guild', ARRAY(
        SELECT DISTINCT 'skin:guildsindex:' || source_game FROM roster_chunk));
    RETURN n;
END $$;

DROP TABLE IF EXISTS wc.serve_roster_member;
