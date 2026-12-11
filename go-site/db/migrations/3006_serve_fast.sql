-- 3006: page freshness and an incremental roster recount.
-- Home and the auction list read these instead of scanning armory profiles
-- and items on the request. The roster job walks a few hundred guilds per run.

CREATE TABLE wc.serve_source_fresh (
    edition    text PRIMARY KEY,
    armory_at  bigint,
    roster_at  bigint,
    scan_at    bigint
);

CREATE TABLE wc.serve_item_game (
    game       text PRIMARY KEY,
    updated_at text NOT NULL,
    n          integer NOT NULL
);

CREATE TABLE wc.serve_pop_game (
    edition text NOT NULL,
    game    text NOT NULL,
    last_t  bigint NOT NULL,
    PRIMARY KEY (edition, game)
);

CREATE TABLE wc.serve_roster_cursor (
    id          boolean PRIMARY KEY DEFAULT true CHECK (id),
    source_game text NOT NULL DEFAULT '',
    region      text NOT NULL DEFAULT '',
    realm_key   text NOT NULL DEFAULT '',
    name_key    text NOT NULL DEFAULT '',
    faction     text NOT NULL DEFAULT '',
    walking     boolean NOT NULL DEFAULT true,
    watermark   timestamptz NOT NULL DEFAULT '-infinity'
);
INSERT INTO wc.serve_roster_cursor (id) VALUES (true) ON CONFLICT DO NOTHING;

CREATE TABLE wc.serve_roster_member (
    edition      text NOT NULL,
    region       text NOT NULL,
    character_id bigint NOT NULL,
    realm_key    text NOT NULL,
    name_key     text NOT NULL,
    faction      text NOT NULL,
    active       boolean NOT NULL,
    PRIMARY KEY (edition, region, realm_key, name_key, faction, character_id)
);
CREATE INDEX serve_roster_member_guild
    ON wc.serve_roster_member (edition, region, realm_key, name_key, faction);

CREATE OR REPLACE FUNCTION wc.serve_roster_profiles(p_cutoff timestamptz)
RETURNS void
LANGUAGE plpgsql SECURITY DEFINER SET search_path = pg_catalog, wc, marketlens_import AS $$
BEGIN
    DELETE FROM wc.serve_guild_profile_active;
    INSERT INTO wc.serve_guild_profile_active (edition, region, realm_key, name_key, faction, members)
    SELECT source_game, coalesce(region, ''),
           regexp_replace(lower(coalesce(realm_slug, '')), '[^[:alnum:]]', '', 'g'),
           lower(guild_name), coalesce(faction, ''), count(*)::int
      FROM character_armory_profiles
     WHERE last_login_at >= p_cutoff AND coalesce(guild_name, '') <> ''
     GROUP BY 1, 2, 3, 4, 5;
    INSERT INTO wc.serve_guild_roster_meta (edition, cutoff, calculated_at)
    SELECT DISTINCT edition, p_cutoff, now() FROM wc.serve_guild_profile_active
    ON CONFLICT (edition) DO UPDATE SET cutoff = EXCLUDED.cutoff, calculated_at = EXCLUDED.calculated_at;
END $$;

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

    DELETE FROM wc.serve_roster_member m
     USING roster_chunk r
     WHERE m.edition = r.source_game AND m.region = r.region
       AND m.realm_key = r.realm_key AND m.name_key = r.name_key AND m.faction = r.faction;

    INSERT INTO wc.serve_roster_member (edition, region, character_id, realm_key, name_key, faction, active)
    SELECT r.source_game, r.region, (m->'character'->>'id')::bigint, r.realm_key, r.name_key, r.faction,
           coalesce(coalesce(p.last_login_at, fp.last_login_at) >= p_cutoff, false)
      FROM roster_chunk r
      CROSS JOIN LATERAL jsonb_array_elements(
            CASE WHEN jsonb_typeof(r.members) = 'array' THEN r.members ELSE '[]'::jsonb END) m
      LEFT JOIN character_armory_profiles p
        ON r.source_game <> 'forever' AND p.source_game = r.source_game AND p.region = r.region
       AND p.character_id = (m->'character'->>'id')::bigint
      LEFT JOIN forever_armory_profiles fp
        ON r.source_game = 'forever' AND fp.region = r.region
       AND fp.character_id = (m->'character'->>'id')::bigint
     WHERE (m->'character'->>'id') ~ '^[0-9]{1,18}$'
       AND (m->'character'->>'id')::bigint <> 0
    ON CONFLICT DO NOTHING;

    DELETE FROM wc.serve_guild_roster_active a
     USING roster_chunk r
     WHERE a.edition = r.source_game AND a.region = r.region
       AND a.realm_key = r.realm_key AND a.name_key = r.name_key AND a.faction = r.faction;

    INSERT INTO wc.serve_guild_roster_active (edition, region, realm_key, name_key, faction, fetched_at, members)
    SELECT r.source_game, r.region, r.realm_key, r.name_key, r.faction, r.fetched_at,
           coalesce((SELECT count(*)::int FROM wc.serve_roster_member m
              WHERE m.edition = r.source_game AND m.region = r.region AND m.realm_key = r.realm_key
                AND m.name_key = r.name_key AND m.faction = r.faction AND m.active), 0)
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

REVOKE ALL ON FUNCTION wc.serve_roster_step(timestamptz, int) FROM PUBLIC;
REVOKE ALL ON FUNCTION wc.serve_roster_profiles(timestamptz) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION wc.serve_roster_step(timestamptz, int), wc.serve_roster_profiles(timestamptz) TO wc_worker, wc_maint;

GRANT SELECT ON wc.serve_source_fresh, wc.serve_item_game, wc.serve_pop_game, wc.serve_roster_member TO wc_web, wc_worker, wc_maint;
GRANT INSERT, UPDATE, DELETE ON wc.serve_source_fresh, wc.serve_item_game, wc.serve_pop_game, wc.serve_roster_member, wc.serve_roster_cursor
    TO wc_worker, wc_maint;
GRANT SELECT ON wc.serve_roster_cursor TO wc_worker, wc_maint;

UPDATE wc.job SET every = '1 minute' WHERE name = 'serve_guild_roster_active';

INSERT INTO wc.job (name, area, owner, every, enabled) VALUES
    ('serve_page_fresh', 'serving', 'grok', '5 minutes', true)
ON CONFLICT (name) DO NOTHING;
