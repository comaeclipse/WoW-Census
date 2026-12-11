-- 1011_guild_scope: WoW: Forever guilds merged across collector realms (owner: Claude).
--
-- Forever has no player-facing realms: Blizzard keys a guild by region and
-- name, and one guild is seen on several collector realms. guild_scope() in
-- laragon-php/src/GuildRosters.php merges a guild's collector realms into its
-- region, realm type and faction ("forever:us:PvE:Horde"); Oceanic collector
-- realms keep their own scope. guild_member_counts() then counts each name once
-- per (scope, guild), in total and since GUILD_ACTIVITY_START.
--
-- wc.guild_scope() is that rule. The census consumer keeps, per identity, the
-- (scope, guild) pairs its counted members belong to, and the counters
-- wc.census_cnt_guild_scope (n, n_active) from them. Only editions where a
-- scope differs from the collection are kept (WoW: Forever); other editions'
-- guild counts are wc.census_cnt_guild / wc.census_cnt_guild_active.
-- The scope string is the one PHP hashes into guild ids (guild_hash_id).

-- The faction is what follows the collection's last '-' (split_realm()).
CREATE OR REPLACE FUNCTION wc.guild_scope(p_edition text, p_cgame text) RETURNS text
LANGUAGE sql IMMUTABLE PARALLEL SAFE AS $$
    SELECT CASE WHEN p_edition = 'forever' AND m IS NOT NULL AND lower(m[1]) <> 'au'
        THEN 'forever:' || lower(m[1]) || ':'
             || CASE lower(m[2]) WHEN 'rp pvp' THEN 'RP-PvP' WHEN 'pvp' THEN 'PvP' WHEN 'pve' THEN 'PvE' ELSE 'RP' END
             || ':' || coalesce(m[3], '')
        ELSE p_cgame END
      FROM regexp_match(p_cgame, 'CAMWOW\s+(US|EU|KR|TW|AU)\d*\s+(?:Realm|서버)\s+\d+\s+(RP PvP|PvP|PvE|RP)(?:-([^-]*))?$', 'i') AS m
$$;

CREATE TABLE wc.census_guild_scope_member (
    edition  text NOT NULL,
    identity bigint NOT NULL,
    scope    text NOT NULL,
    guild    text NOT NULL,
    active   boolean NOT NULL,   -- a member row seen since 2026-09-23 05:00 UTC
    PRIMARY KEY (edition, identity, scope, guild)
) WITH (fillfactor = 80);

CREATE TABLE wc.census_cnt_guild_scope (
    edition  text NOT NULL,
    scope    text NOT NULL,
    guild    text NOT NULL,
    n        bigint NOT NULL,
    n_active bigint NOT NULL,
    PRIMARY KEY (edition, scope, guild)
);
CREATE INDEX census_cnt_guild_scope_members ON wc.census_cnt_guild_scope (edition, n DESC, scope, guild);

CREATE OR REPLACE FUNCTION wc.census_apply_guild_scope(p_edition text, p_ids bigint[])
RETURNS void
LANGUAGE plpgsql SECURITY DEFINER SET search_path = pg_catalog, wc AS $$
BEGIN
    IF p_edition <> 'forever' THEN
        RETURN;
    END IF;
    IF to_regclass('pg_temp.gs_new') IS NULL THEN
        CREATE TEMP TABLE gs_new (LIKE wc.census_guild_scope_member) ON COMMIT DELETE ROWS;
        CREATE TEMP TABLE gs_old (LIKE wc.census_guild_scope_member) ON COMMIT DELETE ROWS;
        CREATE TEMP TABLE gs_delta (scope text, guild text, n bigint, n_active bigint) ON COMMIT DELETE ROWS;
    END IF;
    DELETE FROM gs_new; DELETE FROM gs_old; DELETE FROM gs_delta;

    INSERT INTO gs_new
    SELECT p_edition, m.identity, wc.guild_scope(p_edition, m.cgame), m.guild, bool_or(m.last_seen >= 1790139600)
      FROM wc.census_member m
     WHERE m.edition = p_edition AND m.identity = ANY (p_ids) AND m.counted AND btrim(coalesce(m.guild, '')) <> ''
     GROUP BY 2, 3, 4;
    -- census_apply took the per-identity advisory locks in this transaction.
    INSERT INTO gs_old SELECT * FROM wc.census_guild_scope_member
     WHERE edition = p_edition AND identity = ANY (p_ids);

    INSERT INTO gs_delta
    SELECT scope, guild, sum(s), sum(s * a) FROM (
        SELECT scope, guild, -1 s, active::int a FROM gs_old
        UNION ALL SELECT scope, guild, 1, active::int FROM gs_new) d
    GROUP BY 1, 2 HAVING sum(s) <> 0 OR sum(s * a) <> 0;

    INSERT INTO wc.census_cnt_guild_scope AS t (edition, scope, guild, n, n_active)
    SELECT p_edition, scope, guild, n, n_active FROM gs_delta ORDER BY scope, guild
    ON CONFLICT (edition, scope, guild) DO UPDATE SET n = t.n + excluded.n, n_active = t.n_active + excluded.n_active;
    DELETE FROM wc.census_cnt_guild_scope t USING gs_delta k
     WHERE t.edition = p_edition AND t.scope = k.scope AND t.guild = k.guild AND t.n = 0;

    DELETE FROM wc.census_guild_scope_member m USING (SELECT * FROM gs_old EXCEPT SELECT * FROM gs_new) o
     WHERE (m.edition, m.identity, m.scope, m.guild) = (o.edition, o.identity, o.scope, o.guild);
    INSERT INTO wc.census_guild_scope_member
    SELECT * FROM (SELECT * FROM gs_new EXCEPT SELECT * FROM gs_old) n ORDER BY identity, scope, guild
    ON CONFLICT (edition, identity, scope, guild) DO UPDATE SET active = excluded.active;
END $$;

REVOKE ALL ON FUNCTION wc.census_apply_guild_scope(text, bigint[]) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION wc.census_apply_guild_scope(text, bigint[]) TO wc_worker, wc_maint;
GRANT EXECUTE ON FUNCTION wc.guild_scope(text, text) TO PUBLIC;
GRANT SELECT ON wc.census_cnt_guild_scope TO wc_web;
