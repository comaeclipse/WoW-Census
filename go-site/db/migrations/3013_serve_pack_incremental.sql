-- 3013: talent and gear pages become change-driven (checklist 2.2).
--
-- Before: serve_pack_pages deleted and reinserted every edition's packed page
-- rows (~280k) whenever any input changed, up to every 15 minutes.
--
-- After: statement triggers append changed source keys to
-- wc.serve_pack_change. serve_pack_fold recomputes only those keys, with the
-- same readers as the full build, and writes a row only where it differs.
-- Each row carries its source key and an order (part, ord) that reproduces the
-- full build's row order; dictionaries are content-keyed, and the page reader
-- numbers them by first use, so pages render as the full build did.
--
-- Windows: the full build used the newest 20,000 Armory profiles by
-- last_login_at and the newest 10,000 inspected guids. wc.serve_pack_member
-- holds each window; the fold keeps it the exact top N by (rank DESC, key),
-- the key being the deterministic tie-break.

-- Order-preserving bigint for a timestamp (microseconds). NULL sorts above
-- everything when nulls_high (DESC NULLS FIRST), below otherwise.
CREATE FUNCTION wc.serve_pack_rank(t timestamptz, nulls_high boolean) RETURNS bigint
LANGUAGE sql IMMUTABLE PARALLEL SAFE AS $$
    SELECT CASE
        WHEN t IS NULL THEN CASE WHEN nulls_high THEN 9223372036854775807 ELSE -9223372036854775807 END
        WHEN t = 'infinity' THEN 9223372036854775806
        WHEN t = '-infinity' THEN -9223372036854775806
        ELSE (extract(epoch FROM t) * 1000000)::bigint
    END
$$;

CREATE TABLE wc.serve_pack_change (
    id      bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    src     text NOT NULL CHECK (src IN ('seen', 'applied', 'inspect', 'armory', 'backfill')),
    edition text NOT NULL,
    key     text NOT NULL
);

-- One-time bootstrap completion markers.
CREATE TABLE wc.serve_pack_bootstrap (
    name    text PRIMARY KEY,
    done_at timestamptz NOT NULL DEFAULT now()
);

-- Editions whose Armory windows are read; other editions log no Armory changes.
CREATE TABLE wc.serve_pack_watch (
    edition text PRIMARY KEY
);

-- talents mode: 'seen' (profile_seen) or 'raw' (Armory window, then inspects).
-- gear mode: 'applied' (serve_item_applied) or 'armory' (Armory window);
-- inspect gear is always part 1.
CREATE TABLE wc.serve_pack_state (
    source_game text NOT NULL,
    page        text NOT NULL CHECK (page IN ('talents', 'gear')),
    mode        text NOT NULL,
    last_t      bigint NOT NULL,
    PRIMARY KEY (source_game, page)
);

CREATE TABLE wc.serve_pack_row (
    source_game text NOT NULL,
    page        text NOT NULL,
    part        smallint NOT NULL,
    src_key     text COLLATE "C" NOT NULL,
    ord         text COLLATE "C" NOT NULL,
    armory      boolean NOT NULL,
    refs        integer[] NOT NULL,
    hybrid      boolean NOT NULL DEFAULT false,
    talents     integer[] NOT NULL DEFAULT '{}',
    slots       integer[] NOT NULL DEFAULT '{}',
    items       integer[] NOT NULL DEFAULT '{}',
    enchants    integer[] NOT NULL DEFAULT '{}',
    PRIMARY KEY (source_game, page, part, src_key)
);
CREATE INDEX serve_pack_row_order ON wc.serve_pack_row (source_game, page, part, ord);

-- kind: a value field (classFile, race, faction, classification, provenance),
-- 'name' (talent names) or 'item' (k = item_id TAB quality TAB name).
CREATE TABLE wc.serve_pack_dict (
    source_game text NOT NULL,
    page        text NOT NULL,
    kind        text NOT NULL,
    idx         integer NOT NULL,
    k           text NOT NULL,
    PRIMARY KEY (source_game, page, kind, idx),
    UNIQUE (source_game, page, kind, k)
);

-- Window members. seg: 'armory' (profiles, 20,000), 'inspect_all' and
-- 'inspect_gear' (guids, 10,000).
CREATE TABLE wc.serve_pack_member (
    edition text NOT NULL,
    seg     text NOT NULL,
    key     text COLLATE "C" NOT NULL,
    rank    bigint NOT NULL,
    PRIMARY KEY (edition, seg, key)
);
CREATE INDEX serve_pack_member_rank ON wc.serve_pack_member (edition, seg, rank, key DESC);

-- Every inspected guid's ranks (~84k rows). rank_all: the newest
-- inspected_at, NULL high; rank_gear: the newest with gear, NULL low; NULL
-- when the guid has no gear.
CREATE TABLE wc.serve_pack_inspect (
    edition   text NOT NULL,
    guid      text COLLATE "C" NOT NULL,
    rank_all  bigint NOT NULL,
    rank_gear bigint,
    PRIMARY KEY (edition, guid)
);
CREATE INDEX serve_pack_inspect_all ON wc.serve_pack_inspect (edition, rank_all DESC, guid);
CREATE INDEX serve_pack_inspect_gear ON wc.serve_pack_inspect (edition, rank_gear DESC, guid)
    WHERE rank_gear IS NOT NULL;

GRANT SELECT ON wc.serve_pack_state, wc.serve_pack_row, wc.serve_pack_dict TO wc_web;
GRANT SELECT, INSERT, UPDATE, DELETE ON wc.serve_pack_state, wc.serve_pack_row, wc.serve_pack_dict,
    wc.serve_pack_member, wc.serve_pack_inspect, wc.serve_pack_watch, wc.serve_pack_bootstrap TO wc_worker, wc_maint;
GRANT SELECT, DELETE ON wc.serve_pack_change TO wc_worker, wc_maint;
GRANT EXECUTE ON FUNCTION wc.serve_pack_rank(timestamptz, boolean) TO wc_web, wc_worker, wc_maint;

-- One body per transition-table shape. TG_ARGV[0] names the source.
CREATE FUNCTION wc.serve_pack_log_ins() RETURNS trigger
LANGUAGE plpgsql SECURITY DEFINER SET search_path = pg_catalog, wc AS $$
BEGIN
    IF TG_ARGV[0] = 'seen' THEN
        INSERT INTO wc.serve_pack_change (src, edition, key) SELECT DISTINCT 'seen', edition, key FROM new_rows;
    ELSIF TG_ARGV[0] = 'applied' THEN
        INSERT INTO wc.serve_pack_change (src, edition, key) SELECT DISTINCT 'applied', edition, identity FROM new_rows;
    ELSIF TG_ARGV[0] = 'inspect' THEN
        INSERT INTO wc.serve_pack_change (src, edition, key)
        SELECT DISTINCT 'inspect', source_game, guid FROM new_rows WHERE guid IS NOT NULL AND source_game IS NOT NULL;
    ELSIF TG_ARGV[0] = 'armory' THEN
        INSERT INTO wc.serve_pack_change (src, edition, key)
        SELECT DISTINCT 'armory', source_game, region || ':' || character_id FROM new_rows
         WHERE source_game IN (SELECT edition FROM wc.serve_pack_watch);
    ELSIF TG_ARGV[0] = 'forever' THEN
        IF EXISTS (SELECT 1 FROM wc.serve_pack_watch WHERE edition = 'forever') THEN
            INSERT INTO wc.serve_pack_change (src, edition, key)
            SELECT DISTINCT 'armory', 'forever', region || ':' || character_id FROM new_rows;
        END IF;
    ELSIF TG_ARGV[0] = 'backfill' THEN
        INSERT INTO wc.serve_pack_change (src, edition, key)
        SELECT DISTINCT 'backfill', edition, edition FROM new_rows;
    END IF;
    RETURN NULL;
END $$;

CREATE FUNCTION wc.serve_pack_log_del() RETURNS trigger
LANGUAGE plpgsql SECURITY DEFINER SET search_path = pg_catalog, wc AS $$
BEGIN
    IF TG_ARGV[0] = 'seen' THEN
        INSERT INTO wc.serve_pack_change (src, edition, key) SELECT DISTINCT 'seen', edition, key FROM old_rows;
    ELSIF TG_ARGV[0] = 'applied' THEN
        INSERT INTO wc.serve_pack_change (src, edition, key) SELECT DISTINCT 'applied', edition, identity FROM old_rows;
    ELSIF TG_ARGV[0] = 'inspect' THEN
        INSERT INTO wc.serve_pack_change (src, edition, key)
        SELECT DISTINCT 'inspect', source_game, guid FROM old_rows WHERE guid IS NOT NULL AND source_game IS NOT NULL;
    ELSIF TG_ARGV[0] = 'armory' THEN
        INSERT INTO wc.serve_pack_change (src, edition, key)
        SELECT DISTINCT 'armory', source_game, region || ':' || character_id FROM old_rows
         WHERE source_game IN (SELECT edition FROM wc.serve_pack_watch);
    ELSIF TG_ARGV[0] = 'forever' THEN
        IF EXISTS (SELECT 1 FROM wc.serve_pack_watch WHERE edition = 'forever') THEN
            INSERT INTO wc.serve_pack_change (src, edition, key)
            SELECT DISTINCT 'armory', 'forever', region || ':' || character_id FROM old_rows;
        END IF;
    ELSIF TG_ARGV[0] = 'backfill' THEN
        INSERT INTO wc.serve_pack_change (src, edition, key)
        SELECT DISTINCT 'backfill', edition, edition FROM old_rows;
    END IF;
    RETURN NULL;
END $$;

CREATE FUNCTION wc.serve_pack_log_upd() RETURNS trigger
LANGUAGE plpgsql SECURITY DEFINER SET search_path = pg_catalog, wc AS $$
BEGIN
    IF TG_ARGV[0] = 'seen' THEN
        INSERT INTO wc.serve_pack_change (src, edition, key)
        SELECT DISTINCT 'seen', edition, key FROM (
            SELECT edition, key FROM new_rows UNION ALL SELECT edition, key FROM old_rows) x;
    ELSIF TG_ARGV[0] = 'applied' THEN
        INSERT INTO wc.serve_pack_change (src, edition, key)
        SELECT DISTINCT 'applied', edition, identity FROM (
            SELECT edition, identity FROM new_rows UNION ALL SELECT edition, identity FROM old_rows) x;
    ELSIF TG_ARGV[0] = 'inspect' THEN
        INSERT INTO wc.serve_pack_change (src, edition, key)
        SELECT DISTINCT 'inspect', source_game, guid FROM (
            SELECT source_game, guid FROM new_rows UNION ALL SELECT source_game, guid FROM old_rows) x
         WHERE guid IS NOT NULL AND source_game IS NOT NULL;
    ELSIF TG_ARGV[0] = 'armory' THEN
        INSERT INTO wc.serve_pack_change (src, edition, key)
        SELECT DISTINCT 'armory', source_game, region || ':' || character_id FROM (
            SELECT source_game, region, character_id FROM new_rows
            UNION ALL SELECT source_game, region, character_id FROM old_rows) x
         WHERE source_game IN (SELECT edition FROM wc.serve_pack_watch);
    ELSIF TG_ARGV[0] = 'forever' THEN
        IF EXISTS (SELECT 1 FROM wc.serve_pack_watch WHERE edition = 'forever') THEN
            INSERT INTO wc.serve_pack_change (src, edition, key)
            SELECT DISTINCT 'armory', 'forever', region || ':' || character_id FROM (
                SELECT region, character_id FROM new_rows
                UNION ALL SELECT region, character_id FROM old_rows) x;
        END IF;
    ELSIF TG_ARGV[0] = 'backfill' THEN
        INSERT INTO wc.serve_pack_change (src, edition, key)
        SELECT DISTINCT 'backfill', n.edition, n.edition
          FROM new_rows n JOIN old_rows o USING (edition)
         WHERE n.done IS DISTINCT FROM o.done;
    END IF;
    RETURN NULL;
END $$;

-- Profile updates are frequent; only the columns pages read count.
CREATE FUNCTION wc.serve_pack_log_profile() RETURNS trigger
LANGUAGE plpgsql SECURITY DEFINER SET search_path = pg_catalog, wc AS $$
BEGIN
    IF TG_ARGV[0] = 'forever' THEN
        IF EXISTS (SELECT 1 FROM wc.serve_pack_watch WHERE edition = 'forever') THEN
            INSERT INTO wc.serve_pack_change (src, edition, key)
            SELECT DISTINCT 'armory', 'forever', n.region || ':' || n.character_id
              FROM new_rows n JOIN old_rows o USING (region, character_id)
             WHERE (n.last_login_at, n.class_id, n.race_name, n.faction, n.level)
                   IS DISTINCT FROM (o.last_login_at, o.class_id, o.race_name, o.faction, o.level);
        END IF;
    ELSE
        INSERT INTO wc.serve_pack_change (src, edition, key)
        SELECT DISTINCT 'armory', n.source_game, n.region || ':' || n.character_id
          FROM new_rows n JOIN old_rows o USING (source_game, region, character_id)
         WHERE n.source_game IN (SELECT edition FROM wc.serve_pack_watch)
           AND (n.last_login_at, n.class_id, n.race_name, n.faction, n.level)
               IS DISTINCT FROM (o.last_login_at, o.class_id, o.race_name, o.faction, o.level);
    END IF;
    RETURN NULL;
END $$;
REVOKE ALL ON FUNCTION wc.serve_pack_log_ins(), wc.serve_pack_log_del(), wc.serve_pack_log_upd(),
    wc.serve_pack_log_profile() FROM PUBLIC;

DO $$
DECLARE r record;
BEGIN
    FOR r IN SELECT * FROM (VALUES
        ('wc_serve.profile_seen', 'seen', 'serve_pack_log_upd'),
        ('wc.serve_item_applied', 'applied', 'serve_pack_log_upd'),
        ('marketlens_import.character_inspects', 'inspect', 'serve_pack_log_upd'),
        ('marketlens_import.character_armory_builds', 'armory', 'serve_pack_log_upd'),
        ('marketlens_import.character_armory_gear', 'armory', 'serve_pack_log_upd'),
        ('marketlens_import.forever_armory_talents', 'forever', 'serve_pack_log_upd'),
        ('marketlens_import.forever_armory_gear', 'forever', 'serve_pack_log_upd'),
        ('marketlens_import.character_armory_profiles', 'armory', 'serve_pack_log_profile'),
        ('marketlens_import.forever_armory_profiles', 'forever', 'serve_pack_log_profile'),
        ('wc.serve_item_backfill', 'backfill', 'serve_pack_log_upd')
    ) x(tbl, src, upd) LOOP
        CONTINUE WHEN to_regclass(r.tbl) IS NULL;
        EXECUTE format('CREATE TRIGGER serve_pack_ins AFTER INSERT ON %s REFERENCING NEW TABLE AS new_rows FOR EACH STATEMENT EXECUTE FUNCTION wc.serve_pack_log_ins(%L)', r.tbl, r.src);
        EXECUTE format('CREATE TRIGGER serve_pack_del AFTER DELETE ON %s REFERENCING OLD TABLE AS old_rows FOR EACH STATEMENT EXECUTE FUNCTION wc.serve_pack_log_del(%L)', r.tbl, r.src);
        EXECUTE format('CREATE TRIGGER serve_pack_upd AFTER UPDATE ON %s REFERENCING OLD TABLE AS old_rows NEW TABLE AS new_rows FOR EACH STATEMENT EXECUTE FUNCTION wc.%I(%L)', r.tbl, r.upd, r.src);
    END LOOP;

    -- Pre-seed serve_pack_watch for every edition currently present so Armory
    -- writes arriving before initial bootstrap completes are never missed.
    IF to_regclass('wc_serve.profile_seen') IS NOT NULL THEN
        INSERT INTO wc.serve_pack_watch (edition)
        SELECT DISTINCT edition FROM wc_serve.profile_seen ON CONFLICT DO NOTHING;
    END IF;
    IF to_regclass('wc.serve_item_applied') IS NOT NULL THEN
        INSERT INTO wc.serve_pack_watch (edition)
        SELECT DISTINCT edition FROM wc.serve_item_applied ON CONFLICT DO NOTHING;
    END IF;
    IF to_regclass('marketlens_import.character_armory_builds') IS NOT NULL THEN
        INSERT INTO wc.serve_pack_watch (edition)
        SELECT DISTINCT source_game FROM marketlens_import.character_armory_builds ON CONFLICT DO NOTHING;
    END IF;
    IF to_regclass('marketlens_import.character_inspects') IS NOT NULL THEN
        INSERT INTO wc.serve_pack_watch (edition)
        SELECT DISTINCT source_game FROM marketlens_import.character_inspects ON CONFLICT DO NOTHING;
    END IF;
    IF to_regclass('marketlens_import.forever_armory_profiles') IS NOT NULL THEN
        INSERT INTO wc.serve_pack_watch (edition)
        SELECT 'forever' WHERE EXISTS (SELECT 1 FROM marketlens_import.forever_armory_profiles)
        ON CONFLICT DO NOTHING;
    END IF;

    -- Retire the 3011 input-event triggers on pack-only tables (leave
    -- character_inspects.job_input_* intact while 3012 rollback SQL stays active).
    FOR r IN SELECT * FROM (VALUES
        ('wc_serve.profile_seen'),
        ('wc.serve_item_applied'),
        ('marketlens_import.character_armory_builds'),
        ('marketlens_import.forever_armory_talents')
    ) x(tbl) LOOP
        CONTINUE WHEN to_regclass(r.tbl) IS NULL;
        EXECUTE format('DROP TRIGGER IF EXISTS job_input_ins ON %s', r.tbl);
        EXECUTE format('DROP TRIGGER IF EXISTS job_input_del ON %s', r.tbl);
        EXECUTE format('DROP TRIGGER IF EXISTS job_input_upd ON %s', r.tbl);
        EXECUTE format('DROP TRIGGER IF EXISTS job_input_trunc ON %s', r.tbl);
    END LOOP;
END $$;

-- Retire the full-rebuild timer and enable the incremental fold.
UPDATE wc.job SET enabled = false WHERE name = 'serve_pack_pages';
INSERT INTO wc.job (name, area, owner, every, enabled) VALUES
    ('serve_pack_fold', 'serving', 'claude', '1 minute', true)
ON CONFLICT (name) DO UPDATE SET enabled = true, every = '1 minute';
