-- 3014: incremental guild roster and profile activity counts (checklist 2.3, 2.6).
--
-- Before: serve_guild_roster_active walked blizzard_guild_rosters in 400-roster
-- chunks every minute, unconditionally deleting and reinserting every row
-- (never deleting removed rosters), and serve_roster_profiles deleted and
-- rebuilt all 254k rows of wc.serve_guild_profile_active via a full GROUP BY
-- over character_armory_profiles.
--
-- After: statement triggers append affected guild keys to wc.serve_roster_change
-- and affected profile keys to wc.serve_roster_profile_change. serve_roster_fold
-- maintains wc.serve_guild_profile_active by exact per-character deltas via
-- wc.serve_roster_profile_applied, recomputes only affected rosters in
-- wc.serve_guild_roster_active with IS DISTINCT FROM guards and exact deletions,
-- and invalidates guild pages only when counts actually change.
--
-- Legacy serve_guild_roster_active stays enabled until bootstrap finishes and
-- parity is verified; retire-serve-roster.sql disables it afterward.

CREATE TABLE wc.serve_roster_change (
    id        bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    edition   text NOT NULL,
    region    text NOT NULL,
    realm_key text NOT NULL,
    name_key  text NOT NULL,
    faction   text NOT NULL
);

CREATE TABLE wc.serve_roster_profile_change (
    id           bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    edition      text NOT NULL,
    region       text NOT NULL,
    character_id bigint NOT NULL
);

CREATE TABLE wc.serve_roster_profile_applied (
    edition      text NOT NULL,
    region       text NOT NULL,
    character_id bigint NOT NULL,
    realm_key    text NOT NULL,
    name_key     text NOT NULL,
    faction      text NOT NULL,
    PRIMARY KEY (edition, region, character_id)
);

CREATE TABLE wc.serve_roster_bootstrap (
    name    text PRIMARY KEY,
    done_at timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE wc.serve_roster_bootstrap_cursor (
    name       text PRIMARY KEY,
    edition    text NOT NULL DEFAULT '',
    region     text NOT NULL DEFAULT '',
    realm_key  text NOT NULL DEFAULT '',
    name_key   text NOT NULL DEFAULT '',
    faction    text NOT NULL DEFAULT '',
    char_id    bigint NOT NULL DEFAULT 0,
    updated_at timestamptz NOT NULL DEFAULT now()
);

GRANT SELECT, INSERT, UPDATE, DELETE ON wc.serve_roster_profile_applied,
    wc.serve_roster_bootstrap, wc.serve_roster_bootstrap_cursor TO wc_worker, wc_maint;
GRANT SELECT, DELETE ON wc.serve_roster_change, wc.serve_roster_profile_change TO wc_worker, wc_maint;

CREATE FUNCTION wc.serve_roster_log_ins() RETURNS trigger
LANGUAGE plpgsql SECURITY DEFINER SET search_path = pg_catalog, wc AS $$
BEGIN
    IF TG_ARGV[0] = 'roster' THEN
        INSERT INTO wc.serve_roster_change (edition, region, realm_key, name_key, faction)
        SELECT DISTINCT source_game, region, realm_key, name_key, faction FROM new_rows;
    ELSIF TG_ARGV[0] = 'profile' THEN
        INSERT INTO wc.serve_roster_profile_change (edition, region, character_id)
        SELECT DISTINCT source_game, region, character_id FROM new_rows
         WHERE coalesce(guild_name, '') <> '';
        INSERT INTO wc.serve_roster_change (edition, region, realm_key, name_key, faction)
        SELECT DISTINCT source_game, coalesce(region, ''),
               regexp_replace(lower(coalesce(realm_slug, '')), '[^[:alnum:]]', '', 'g'),
               lower(guild_name), coalesce(faction, '')
          FROM new_rows
         WHERE coalesce(guild_name, '') <> '' AND last_login_at IS NOT NULL;
    ELSIF TG_ARGV[0] = 'forever' THEN
        INSERT INTO wc.serve_roster_change (edition, region, realm_key, name_key, faction)
        SELECT DISTINCT 'forever', coalesce(region, ''),
               regexp_replace(lower(coalesce(ruleset_name, '')), '[^[:alnum:]]', '', 'g'),
               lower(guild_name), coalesce(faction, '')
          FROM new_rows
         WHERE coalesce(guild_name, '') <> '' AND last_login_at IS NOT NULL;
    END IF;
    RETURN NULL;
END $$;

CREATE FUNCTION wc.serve_roster_log_del() RETURNS trigger
LANGUAGE plpgsql SECURITY DEFINER SET search_path = pg_catalog, wc AS $$
BEGIN
    IF TG_ARGV[0] = 'roster' THEN
        INSERT INTO wc.serve_roster_change (edition, region, realm_key, name_key, faction)
        SELECT DISTINCT source_game, region, realm_key, name_key, faction FROM old_rows;
    ELSIF TG_ARGV[0] = 'profile' THEN
        INSERT INTO wc.serve_roster_profile_change (edition, region, character_id)
        SELECT DISTINCT source_game, region, character_id FROM old_rows
         WHERE coalesce(guild_name, '') <> '';
        INSERT INTO wc.serve_roster_change (edition, region, realm_key, name_key, faction)
        SELECT DISTINCT source_game, coalesce(region, ''),
               regexp_replace(lower(coalesce(realm_slug, '')), '[^[:alnum:]]', '', 'g'),
               lower(guild_name), coalesce(faction, '')
          FROM old_rows
         WHERE coalesce(guild_name, '') <> '';
    ELSIF TG_ARGV[0] = 'forever' THEN
        INSERT INTO wc.serve_roster_change (edition, region, realm_key, name_key, faction)
        SELECT DISTINCT 'forever', coalesce(region, ''),
               regexp_replace(lower(coalesce(ruleset_name, '')), '[^[:alnum:]]', '', 'g'),
               lower(guild_name), coalesce(faction, '')
          FROM old_rows
         WHERE coalesce(guild_name, '') <> '';
    END IF;
    RETURN NULL;
END $$;

CREATE FUNCTION wc.serve_roster_log_upd() RETURNS trigger
LANGUAGE plpgsql SECURITY DEFINER SET search_path = pg_catalog, wc AS $$
BEGIN
    IF TG_ARGV[0] = 'roster' THEN
        INSERT INTO wc.serve_roster_change (edition, region, realm_key, name_key, faction)
        SELECT DISTINCT source_game, region, realm_key, name_key, faction
          FROM (
              SELECT n.source_game, n.region, n.realm_key, n.name_key, n.faction
                FROM new_rows n JOIN old_rows o
                  USING (source_game, region, realm_key, name_key, faction)
               WHERE (n.members, n.fetched_at) IS DISTINCT FROM (o.members, o.fetched_at)
          ) x;
    ELSIF TG_ARGV[0] = 'profile' THEN
        INSERT INTO wc.serve_roster_profile_change (edition, region, character_id)
        SELECT DISTINCT n.source_game, n.region, n.character_id
          FROM new_rows n JOIN old_rows o USING (source_game, region, character_id)
         WHERE (n.last_login_at, n.guild_name, n.realm_slug, n.faction)
               IS DISTINCT FROM (o.last_login_at, o.guild_name, o.realm_slug, o.faction);
        INSERT INTO wc.serve_roster_change (edition, region, realm_key, name_key, faction)
        SELECT DISTINCT source_game, region, realm_key, name_key, faction FROM (
            SELECT n.source_game, coalesce(n.region, '') AS region,
                   regexp_replace(lower(coalesce(n.realm_slug, '')), '[^[:alnum:]]', '', 'g') AS realm_key,
                   lower(n.guild_name) AS name_key, coalesce(n.faction, '') AS faction
              FROM new_rows n JOIN old_rows o USING (source_game, region, character_id)
             WHERE coalesce(n.guild_name, '') <> ''
               AND (n.last_login_at, n.guild_name, n.realm_slug, n.faction)
                   IS DISTINCT FROM (o.last_login_at, o.guild_name, o.realm_slug, o.faction)
            UNION ALL
            SELECT o.source_game, coalesce(o.region, ''),
                   regexp_replace(lower(coalesce(o.realm_slug, '')), '[^[:alnum:]]', '', 'g'),
                   lower(o.guild_name), coalesce(o.faction, '')
              FROM new_rows n JOIN old_rows o USING (source_game, region, character_id)
             WHERE coalesce(o.guild_name, '') <> ''
               AND (n.last_login_at, n.guild_name, n.realm_slug, n.faction)
                   IS DISTINCT FROM (o.last_login_at, o.guild_name, o.realm_slug, o.faction)
        ) x;
    ELSIF TG_ARGV[0] = 'forever' THEN
        INSERT INTO wc.serve_roster_change (edition, region, realm_key, name_key, faction)
        SELECT DISTINCT 'forever', region, realm_key, name_key, faction FROM (
            SELECT coalesce(n.region, '') AS region,
                   regexp_replace(lower(coalesce(n.ruleset_name, '')), '[^[:alnum:]]', '', 'g') AS realm_key,
                   lower(n.guild_name) AS name_key, coalesce(n.faction, '') AS faction
              FROM new_rows n JOIN old_rows o USING (region, character_id)
             WHERE coalesce(n.guild_name, '') <> ''
               AND (n.last_login_at, n.guild_name, n.ruleset_name, n.faction)
                   IS DISTINCT FROM (o.last_login_at, o.guild_name, o.ruleset_name, o.faction)
            UNION ALL
            SELECT coalesce(o.region, ''),
                   regexp_replace(lower(coalesce(o.ruleset_name, '')), '[^[:alnum:]]', '', 'g'),
                   lower(o.guild_name), coalesce(o.faction, '')
              FROM new_rows n JOIN old_rows o USING (region, character_id)
             WHERE coalesce(o.guild_name, '') <> ''
               AND (n.last_login_at, n.guild_name, n.ruleset_name, n.faction)
                   IS DISTINCT FROM (o.last_login_at, o.guild_name, o.ruleset_name, o.faction)
        ) x;
    END IF;
    RETURN NULL;
END $$;

REVOKE ALL ON FUNCTION wc.serve_roster_log_ins(), wc.serve_roster_log_del(), wc.serve_roster_log_upd() FROM PUBLIC;

DO $$
DECLARE r record;
BEGIN
    FOR r IN SELECT * FROM (VALUES
        ('marketlens_import.blizzard_guild_rosters', 'roster'),
        ('marketlens_import.character_armory_profiles', 'profile'),
        ('marketlens_import.forever_armory_profiles', 'forever')
    ) x(tbl, src) LOOP
        CONTINUE WHEN to_regclass(r.tbl) IS NULL;
        EXECUTE format('CREATE TRIGGER serve_roster_ins AFTER INSERT ON %s REFERENCING NEW TABLE AS new_rows FOR EACH STATEMENT EXECUTE FUNCTION wc.serve_roster_log_ins(%L)', r.tbl, r.src);
        EXECUTE format('CREATE TRIGGER serve_roster_del AFTER DELETE ON %s REFERENCING OLD TABLE AS old_rows FOR EACH STATEMENT EXECUTE FUNCTION wc.serve_roster_log_del(%L)', r.tbl, r.src);
        EXECUTE format('CREATE TRIGGER serve_roster_upd AFTER UPDATE ON %s REFERENCING OLD TABLE AS old_rows NEW TABLE AS new_rows FOR EACH STATEMENT EXECUTE FUNCTION wc.serve_roster_log_upd(%L)', r.tbl, r.src);
    END LOOP;
END $$;

INSERT INTO wc.job (name, area, owner, every, enabled) VALUES
    ('serve_roster_fold', 'serving', 'claude', '1 minute', true)
ON CONFLICT (name) DO UPDATE SET enabled = true, every = '1 minute';
