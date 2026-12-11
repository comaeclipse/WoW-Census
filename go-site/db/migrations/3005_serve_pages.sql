-- 3005: serving copies of the tables PHP timers used to fill (owner: grok).
--
-- Item wearers are counters. serve_item_applied is the last equipped set applied
-- for an identity; the wear and split rows are aggregates of it. The armory
-- sample consumer updates one identity when its armory_profile emit is claimed,
-- and serve_item_wear_backfill walks profiles the feed has not applied yet.
--
-- Talent and gear pages read wc.serve_*_page_*. serve_pack_pages rebuilds one
-- edition from wc_serve.profile_seen and serve_item_applied.
--
-- Guild directory active-member counts read wc.serve_guild_roster_*. The hourly
-- job recomputes them from the stored rosters and Armory profiles (ingest
-- sources). Homepage observation numbers already come from wc.home_activity_stats.

-- Item wearers ---------------------------------------------------------------

CREATE TABLE wc.serve_item_applied (
    edition    text NOT NULL,
    identity   text NOT NULL,
    item_id    integer NOT NULL,
    slot       text NOT NULL,
    name       text NOT NULL,
    quality    smallint NOT NULL,
    class_file text NOT NULL,
    race       text NOT NULL,
    faction    text NOT NULL,
    level      integer NOT NULL,
    enchanted  boolean NOT NULL,
    PRIMARY KEY (edition, identity, item_id)
);

CREATE TABLE wc.serve_item_wear (
    edition    text NOT NULL,
    item_id    integer NOT NULL,
    name       text NOT NULL,
    quality    smallint NOT NULL,
    icon       text,
    players    integer NOT NULL,
    inspected  integer NOT NULL,
    enchanted  integer NOT NULL,
    slot       text NOT NULL,
    level_min  integer,
    level_max  integer,
    level_sum  bigint NOT NULL,
    PRIMARY KEY (edition, item_id)
);

CREATE TABLE wc.serve_item_split (
    edition text NOT NULL,
    item_id integer NOT NULL,
    kind    text NOT NULL,
    label   text NOT NULL,
    color   text,
    n       integer NOT NULL,
    PRIMARY KEY (edition, item_id, kind, label)
);

-- Characters who have anything in the slot. Slot share is players / this n.
CREATE TABLE wc.serve_item_slot_n (
    edition text NOT NULL,
    slot    text NOT NULL,
    n       integer NOT NULL,
    PRIMARY KEY (edition, slot)
);

CREATE TABLE wc.serve_item_backfill (
    edition text PRIMARY KEY,
    last_id bigint NOT NULL,
    done    boolean NOT NULL
);

-- Talent and gear pages ------------------------------------------------------

CREATE TABLE wc.serve_talent_gear_meta (
    source_game text NOT NULL,
    page        text NOT NULL,
    last_t      bigint NOT NULL,
    PRIMARY KEY (source_game, page)
);
CREATE TABLE wc.serve_talent_gear_coverage (
    source_game text NOT NULL,
    page        text NOT NULL,
    pos         integer NOT NULL,
    key         text NOT NULL,
    n           bigint NOT NULL,
    PRIMARY KEY (source_game, page, pos)
);
CREATE TABLE wc.serve_talent_gear_sources (
    source_game text NOT NULL,
    page        text NOT NULL,
    pos         integer NOT NULL,
    key         text NOT NULL,
    n           bigint NOT NULL,
    PRIMARY KEY (source_game, page, pos)
);
CREATE TABLE wc.serve_talent_page_values (
    source_game text NOT NULL,
    field       text NOT NULL,
    idx         integer NOT NULL,
    val         text NOT NULL,
    num         boolean NOT NULL DEFAULT false,
    PRIMARY KEY (source_game, field, idx)
);
CREATE TABLE wc.serve_talent_page_names (
    source_game text NOT NULL,
    idx         integer NOT NULL,
    name        text,
    PRIMARY KEY (source_game, idx)
);
CREATE TABLE wc.serve_talent_page_rows (
    source_game text NOT NULL,
    idx         integer NOT NULL,
    refs        integer[] NOT NULL,
    level       integer NOT NULL DEFAULT 0,
    hybrid      boolean NOT NULL,
    talents     integer[] NOT NULL,
    PRIMARY KEY (source_game, idx)
);
CREATE TABLE wc.serve_gear_page_values (
    source_game text NOT NULL,
    field       text NOT NULL,
    idx         integer NOT NULL,
    val         text NOT NULL,
    num         boolean NOT NULL DEFAULT false,
    PRIMARY KEY (source_game, field, idx)
);
CREATE TABLE wc.serve_gear_page_items (
    source_game text NOT NULL,
    idx         integer NOT NULL,
    item_id     bigint,
    name        text,
    quality     integer NOT NULL,
    icon        text NOT NULL DEFAULT '',
    PRIMARY KEY (source_game, idx)
);
CREATE TABLE wc.serve_gear_page_runes (
    source_game text NOT NULL,
    idx         integer NOT NULL,
    name        text NOT NULL,
    PRIMARY KEY (source_game, idx)
);
CREATE TABLE wc.serve_gear_page_rows (
    source_game text NOT NULL,
    idx         integer NOT NULL,
    refs        integer[] NOT NULL,
    level       integer NOT NULL DEFAULT 0,
    slots       integer[] NOT NULL,
    items       integer[] NOT NULL,
    enchants    integer[] NOT NULL,
    runes       integer[] NOT NULL DEFAULT '{}',
    PRIMARY KEY (source_game, idx)
);

-- Guild roster active counts -------------------------------------------------

CREATE TABLE wc.serve_guild_roster_active (
    edition    text NOT NULL,
    region     text NOT NULL,
    realm_key  text NOT NULL,
    name_key   text NOT NULL,
    faction    text NOT NULL,
    fetched_at timestamptz,
    members    integer NOT NULL,
    PRIMARY KEY (edition, region, realm_key, name_key, faction)
);
CREATE TABLE wc.serve_guild_profile_active (
    edition   text NOT NULL,
    region    text NOT NULL,
    realm_key text NOT NULL,
    name_key  text NOT NULL,
    faction   text NOT NULL,
    members   integer NOT NULL,
    PRIMARY KEY (edition, region, realm_key, name_key, faction)
);
CREATE TABLE wc.serve_guild_roster_meta (
    edition        text PRIMARY KEY,
    cutoff         timestamptz NOT NULL,
    calculated_at  timestamptz NOT NULL
);

-- Hourly recount. Reads ingest sources (rosters, profiles, characters) and
-- writes only the serving tables above. A missing optional table is skipped.
CREATE OR REPLACE FUNCTION wc.serve_refresh_guild_roster(p_cutoff timestamptz)
RETURNS bigint
LANGUAGE plpgsql SECURITY DEFINER SET search_path = pg_catalog, wc, marketlens_import AS $$
DECLARE
    cutoff_epoch bigint := extract(epoch FROM p_cutoff)::bigint;
    n bigint := 0;
BEGIN
    DROP TABLE IF EXISTS gra_members;
    DROP TABLE IF EXISTS gra_people;
    CREATE TEMP TABLE gra_members ON COMMIT DROP AS
    SELECT r.source_game, r.region, r.realm_key, r.name_key, r.faction, r.fetched_at,
           (m->'character'->>'id')::bigint AS character_id,
           lower(CASE WHEN r.source_game = 'forever'
             THEN btrim(coalesce(m->'character'->>'name_search',
                  coalesce(m->'character'->>'name', '') || ' ' || coalesce(m->'character'->>'surname', '')))
             ELSE coalesce(m->'character'->>'name', '') END) AS member_name,
           CASE WHEN r.source_game = 'forever' THEN ''
             ELSE regexp_replace(lower(coalesce(m->'character'->'realm'->>'slug', m->'character'->'realm'->>'name', '')),
                  '[^[:alnum:]]', '', 'g') END AS member_realm
      FROM blizzard_guild_rosters r
      CROSS JOIN LATERAL jsonb_array_elements(
            CASE WHEN jsonb_typeof(r.members) = 'array' THEN r.members ELSE '[]'::jsonb END) m
     WHERE m->'character'->>'id' ~ '^[0-9]{1,18}$';
    DELETE FROM gra_members WHERE character_id = 0 OR member_name = '';

    CREATE TEMP TABLE gra_people ON COMMIT DROP AS
    SELECT DISTINCT ON (g.source_game, g.region, g.character_id)
           g.source_game, g.region, g.character_id,
           (coalesce(p.last_login_at, fp.last_login_at) >= p_cutoff) AS active
      FROM gra_members g
      LEFT JOIN character_armory_profiles p
        ON g.source_game <> 'forever' AND p.source_game = g.source_game
       AND p.region = g.region AND p.character_id = g.character_id
      LEFT JOIN forever_armory_profiles fp
        ON g.source_game = 'forever' AND fp.region = g.region AND fp.character_id = g.character_id
     ORDER BY g.source_game, g.region, g.character_id;

    IF to_regclass('marketlens_import.guild_roster_activity') IS NOT NULL THEN
        BEGIN
            EXECUTE $q$
                UPDATE gra_people g SET active = true
                  FROM marketlens_import.guild_roster_activity v
                 WHERE g.active IS NOT TRUE
                   AND v.source_game = g.source_game AND v.region = g.region
                   AND v.character_id = g.character_id AND v.last_login_at >= $1
            $q$ USING p_cutoff;
        EXCEPTION WHEN undefined_column OR undefined_table THEN
            NULL;
        END;
    END IF;

    IF to_regproc('marketlens_import.collection_region_at') IS NOT NULL THEN
        BEGIN
            EXECUTE $q$
                UPDATE gra_people g SET active = true
                  FROM gra_members m
                  JOIN marketlens_import.characters c
                    ON c.source_game = m.source_game AND lower(c.name) = m.member_name
                   AND c.last_seen >= $1
                   AND (m.source_game = 'forever' OR regexp_replace(lower(c.realm), '[^[:alnum:]]', '', 'g') = m.member_realm)
                   AND marketlens_import.collection_region_at(c.game, c.last_seen) = m.region
                 WHERE g.active IS NOT TRUE
                   AND m.source_game = g.source_game AND m.region = g.region
                   AND m.character_id = g.character_id
            $q$ USING cutoff_epoch;
        EXCEPTION WHEN undefined_column OR undefined_table OR undefined_function THEN
            NULL;
        END;
    END IF;

    DELETE FROM wc.serve_guild_roster_active;
    INSERT INTO wc.serve_guild_roster_active (edition, region, realm_key, name_key, faction, fetched_at, members)
    SELECT r.source_game, r.region, r.realm_key, r.name_key, r.faction, r.fetched_at, coalesce(n.members, 0)
      FROM blizzard_guild_rosters r
      LEFT JOIN (
            SELECT g.source_game, g.region, g.realm_key, g.name_key, g.faction,
                   count(DISTINCT g.character_id)::int AS members
              FROM gra_members g
              JOIN gra_people a
                ON a.source_game = g.source_game AND a.region = g.region
               AND a.character_id = g.character_id AND a.active
             GROUP BY 1, 2, 3, 4, 5
      ) n USING (source_game, region, realm_key, name_key, faction);
    GET DIAGNOSTICS n = ROW_COUNT;

    DELETE FROM wc.serve_guild_profile_active;
    INSERT INTO wc.serve_guild_profile_active (edition, region, realm_key, name_key, faction, members)
    SELECT source_game, coalesce(region, ''),
           regexp_replace(lower(coalesce(realm_slug, '')), '[^[:alnum:]]', '', 'g'),
           lower(guild_name), coalesce(faction, ''), count(*)::int
      FROM character_armory_profiles
     WHERE last_login_at >= p_cutoff AND coalesce(guild_name, '') <> ''
     GROUP BY 1, 2, 3, 4, 5;

    DELETE FROM wc.serve_guild_roster_meta;
    INSERT INTO wc.serve_guild_roster_meta (edition, cutoff, calculated_at)
    SELECT edition, p_cutoff, now() FROM (
        SELECT edition FROM wc.serve_guild_roster_active
        UNION SELECT edition FROM wc.serve_guild_profile_active
    ) s;

    PERFORM wc.invalidate('guild', ARRAY(
        SELECT DISTINCT 'skin:guildsindex:' || edition FROM wc.serve_guild_roster_meta
    ));
    RETURN n;
END $$;

REVOKE ALL ON FUNCTION wc.serve_refresh_guild_roster(timestamptz) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION wc.serve_refresh_guild_roster(timestamptz) TO wc_worker, wc_maint;

GRANT SELECT ON
    wc.serve_item_applied, wc.serve_item_wear, wc.serve_item_split, wc.serve_item_slot_n,
    wc.serve_talent_gear_meta, wc.serve_talent_gear_coverage, wc.serve_talent_gear_sources,
    wc.serve_talent_page_values, wc.serve_talent_page_names, wc.serve_talent_page_rows,
    wc.serve_gear_page_values, wc.serve_gear_page_items, wc.serve_gear_page_runes, wc.serve_gear_page_rows,
    wc.serve_guild_roster_active, wc.serve_guild_profile_active, wc.serve_guild_roster_meta
    TO wc_web, wc_worker, wc_maint;
GRANT INSERT, UPDATE, DELETE ON
    wc.serve_item_applied, wc.serve_item_wear, wc.serve_item_split, wc.serve_item_slot_n, wc.serve_item_backfill,
    wc.serve_talent_gear_meta, wc.serve_talent_gear_coverage, wc.serve_talent_gear_sources,
    wc.serve_talent_page_values, wc.serve_talent_page_names, wc.serve_talent_page_rows,
    wc.serve_gear_page_values, wc.serve_gear_page_items, wc.serve_gear_page_runes, wc.serve_gear_page_rows,
    wc.serve_guild_roster_active, wc.serve_guild_profile_active, wc.serve_guild_roster_meta
    TO wc_worker, wc_maint;
GRANT SELECT ON wc.serve_item_backfill TO wc_worker, wc_maint;

-- Enabled so the worker refreshes these after deploy. wcworker registers the
-- Go functions and runs them on the maintenance pool.
INSERT INTO wc.job (name, area, owner, every, enabled) VALUES
    ('serve_pack_pages', 'serving', 'grok', '15 minutes', true),
    ('serve_guild_roster_active', 'serving', 'grok', '1 hour', true),
    ('serve_item_wear_backfill', 'serving', 'grok', '1 minute', true)
ON CONFLICT (name) DO NOTHING;
