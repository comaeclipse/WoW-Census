-- 3004: guild page ids from the census counters (owner: grok).
--
-- A guild page id is guild_hash_id(edition, wc.guild_scope(edition, cgame), guild),
-- the same 12-digit id guild_hash_id() in GuildRosters.php produces. The census
-- consumer already maintains wc.census_cnt_guild. These tables are that counter's
-- serving projection: one id per merged guild, one row per collector realm, and
-- the pre-merge legacy ids old URLs still use.
--
-- census_guilds is not read. On a database that still has it, serve_fill_guild_alias()
-- copies (source_game, id, legacy_id) once. Staging has already dropped the table,
-- so the copy is skipped there; aliases for guilds still in the counters are
-- derived where the per-realm hash differs from the scope hash.

CREATE OR REPLACE FUNCTION wc.guild_hash_id(p_source text, p_scope text, p_guild text)
RETURNS text
LANGUAGE sql IMMUTABLE PARALLEL SAFE AS $$
    SELECT (100000000000 + (
        ('x' || lpad(substr(encode(sha256(convert_to(
            p_source || chr(10) || p_scope || chr(10) || p_guild, 'UTF8')), 'hex'), 1, 13), 16, '0'))::bit(64)::bigint
    ) % 900000000000)::text
$$;

CREATE TABLE wc.serve_guild_id (
    edition text NOT NULL,
    id      text NOT NULL,
    scope   text NOT NULL,
    guild   text NOT NULL,
    PRIMARY KEY (edition, id),
    UNIQUE (edition, scope, guild)
);

-- One row per collector realm that still has members. The id row stays after the
-- last realm is deleted so a dissolved guild's URL still resolves.
CREATE TABLE wc.serve_guild_game (
    edition text NOT NULL,
    id      text NOT NULL,
    cgame   text NOT NULL,
    guild   text NOT NULL,
    PRIMARY KEY (edition, cgame, guild)
);
CREATE INDEX serve_guild_game_id ON wc.serve_guild_game (edition, id);

CREATE TABLE wc.serve_guild_alias (
    edition   text NOT NULL,
    legacy_id text NOT NULL,
    id        text NOT NULL,
    PRIMARY KEY (edition, legacy_id)
);

CREATE OR REPLACE FUNCTION wc.serve_guild_attach(p_edition text, p_cgame text, p_guild text)
RETURNS void
LANGUAGE plpgsql SECURITY DEFINER SET search_path = pg_catalog, wc AS $$
DECLARE
    v_scope text := wc.guild_scope(p_edition, p_cgame);
    v_id text := wc.guild_hash_id(p_edition, v_scope, p_guild);
    v_legacy text := wc.guild_hash_id(p_edition, p_cgame, p_guild);
BEGIN
    INSERT INTO wc.serve_guild_id (edition, id, scope, guild)
    VALUES (p_edition, v_id, v_scope, p_guild)
    ON CONFLICT (edition, id) DO UPDATE SET scope = EXCLUDED.scope, guild = EXCLUDED.guild;
    INSERT INTO wc.serve_guild_game (edition, id, cgame, guild)
    VALUES (p_edition, v_id, p_cgame, p_guild)
    ON CONFLICT (edition, cgame, guild) DO UPDATE SET id = EXCLUDED.id;
    IF v_legacy IS DISTINCT FROM v_id THEN
        INSERT INTO wc.serve_guild_alias (edition, legacy_id, id)
        VALUES (p_edition, v_legacy, v_id)
        ON CONFLICT (edition, legacy_id) DO UPDATE SET id = EXCLUDED.id;
    END IF;
    PERFORM wc.invalidate('guild', ARRAY[
        'skin:guildsindex:' || p_edition,
        'skin:guildroster:' || p_edition || ':' || v_id
    ]);
END $$;

CREATE OR REPLACE FUNCTION wc.serve_guild_detach(p_edition text, p_cgame text, p_guild text)
RETURNS void
LANGUAGE plpgsql SECURITY DEFINER SET search_path = pg_catalog, wc AS $$
DECLARE
    v_id text;
BEGIN
    DELETE FROM wc.serve_guild_game
     WHERE edition = p_edition AND cgame = p_cgame AND guild = p_guild
    RETURNING id INTO v_id;
    IF v_id IS NULL THEN
        RETURN;
    END IF;
    PERFORM wc.invalidate('guild', ARRAY[
        'skin:guildsindex:' || p_edition,
        'skin:guildroster:' || p_edition || ':' || v_id
    ]);
END $$;

CREATE OR REPLACE FUNCTION wc.serve_guild_row()
RETURNS trigger
LANGUAGE plpgsql SECURITY DEFINER SET search_path = pg_catalog, wc AS $$
BEGIN
    IF TG_OP = 'DELETE' THEN
        PERFORM wc.serve_guild_detach(OLD.edition, OLD.cgame, OLD.guild);
        RETURN OLD;
    END IF;
    IF TG_OP = 'UPDATE' AND (OLD.cgame, OLD.guild) IS DISTINCT FROM (NEW.cgame, NEW.guild) THEN
        PERFORM wc.serve_guild_detach(OLD.edition, OLD.cgame, OLD.guild);
    END IF;
    IF NEW.n > 0 THEN
        PERFORM wc.serve_guild_attach(NEW.edition, NEW.cgame, NEW.guild);
    ELSE
        PERFORM wc.serve_guild_detach(NEW.edition, NEW.cgame, NEW.guild);
    END IF;
    RETURN NEW;
END $$;

CREATE TRIGGER serve_guild_row
AFTER INSERT OR UPDATE OR DELETE ON wc.census_cnt_guild
FOR EACH ROW EXECUTE FUNCTION wc.serve_guild_row();

-- Current counters. This does not rewrite wc.census_cnt_guild, so the trigger
-- does not fire; one invalidation per edition is enough for the backfill.
INSERT INTO wc.serve_guild_game (edition, id, cgame, guild)
SELECT edition, wc.guild_hash_id(edition, wc.guild_scope(edition, cgame), guild), cgame, guild
  FROM wc.census_cnt_guild
 WHERE n > 0
ON CONFLICT (edition, cgame, guild) DO UPDATE SET id = EXCLUDED.id;

INSERT INTO wc.serve_guild_id (edition, id, scope, guild)
SELECT DISTINCT g.edition, g.id, wc.guild_scope(g.edition, g.cgame), g.guild
  FROM wc.serve_guild_game g
ON CONFLICT (edition, id) DO NOTHING;

INSERT INTO wc.serve_guild_alias (edition, legacy_id, id)
SELECT edition, wc.guild_hash_id(edition, cgame, guild), id
  FROM wc.serve_guild_game
 WHERE wc.guild_hash_id(edition, cgame, guild) IS DISTINCT FROM id
ON CONFLICT (edition, legacy_id) DO NOTHING;

SELECT wc.invalidate('guild', ARRAY(
    SELECT DISTINCT 'skin:guildsindex:' || edition FROM wc.serve_guild_id
));

-- One-shot copy of live's census_guilds legacy ids. No-op where the table is gone.
CREATE OR REPLACE FUNCTION wc.serve_fill_guild_alias()
RETURNS bigint
LANGUAGE plpgsql SECURITY DEFINER SET search_path = pg_catalog, wc AS $$
DECLARE
    n bigint := 0;
BEGIN
    IF to_regclass('marketlens_import.census_guilds') IS NULL THEN
        RETURN 0;
    END IF;
    INSERT INTO wc.serve_guild_alias (edition, legacy_id, id)
    SELECT source_game, legacy_id, id
      FROM marketlens_import.census_guilds
     WHERE legacy_id IS NOT NULL AND legacy_id <> '' AND legacy_id IS DISTINCT FROM id
    ON CONFLICT (edition, legacy_id) DO NOTHING;
    GET DIAGNOSTICS n = ROW_COUNT;
    RETURN n;
END $$;

SELECT wc.serve_fill_guild_alias();

GRANT SELECT ON wc.serve_guild_id, wc.serve_guild_game, wc.serve_guild_alias TO wc_web, wc_worker, wc_maint;
GRANT INSERT, UPDATE, DELETE ON wc.serve_guild_id, wc.serve_guild_game, wc.serve_guild_alias TO wc_worker, wc_maint;
GRANT EXECUTE ON FUNCTION wc.guild_hash_id(text, text, text) TO PUBLIC;
REVOKE ALL ON FUNCTION wc.serve_guild_attach(text, text, text) FROM PUBLIC;
REVOKE ALL ON FUNCTION wc.serve_guild_detach(text, text, text) FROM PUBLIC;
REVOKE ALL ON FUNCTION wc.serve_guild_row() FROM PUBLIC;
REVOKE ALL ON FUNCTION wc.serve_fill_guild_alias() FROM PUBLIC;
GRANT EXECUTE ON FUNCTION wc.serve_fill_guild_alias() TO wc_worker, wc_maint;
