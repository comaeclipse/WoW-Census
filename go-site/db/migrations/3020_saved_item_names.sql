-- 3020: saved auction item names become a serving table (checklist 5.1a).
--
-- Before: the professions pages asked for every item's saved name with
-- SELECT DISTINCT ON (item_id) ... FROM local_auction_snapshots ORDER BY
-- item_id, game COLLATE "C", captured_at DESC. For retail that sorted 11M rows,
-- wrote up to 800 MB of temp files and was cancelled at the web role's 10 s
-- statement_timeout on every attempt.
--
-- After: wc_serve.saved_item_name holds that answer, one row per
-- (source_game, item_id), and the web reads it by primary key.
--
-- The winner for a key is the valid-name row first by game (byte order), then
-- newest capture. Inserts can only improve it, so the job merges inserted
-- candidates without reading the source. A delete or update recomputes the
-- key from the source, by index, and only when the removed row could be the
-- winner. Statement triggers append to wc.saved_name_change; writers never
-- wait on a shared row. The job deletes only the log rows it read.
--
-- A bounded bootstrap reads the heap as it stood when the bootstrap began, in
-- TID-range chunks (sequential reads), and merges each chunk's best candidates
-- the same way. Rows written after the triggers exist are logged anyway. It
-- runs under the server-wide bootstrap slot (sched.HoldBootstrap) in the same
-- job as the fold, so the two never overlap.

CREATE TABLE wc_serve.saved_item_name (
    source_game text   NOT NULL,
    item_id     bigint NOT NULL,
    game        text   NOT NULL,
    captured_at bigint NOT NULL,
    name        text   NOT NULL,
    PRIMARY KEY (source_game, item_id)
);
GRANT SELECT ON wc_serve.saved_item_name TO wc_web;
GRANT SELECT, INSERT, UPDATE, DELETE ON wc_serve.saved_item_name TO wc_worker, wc_maint;

-- name NULL: a row that could have been the winner went away.
CREATE TABLE wc.saved_name_change (
    id          bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    source_game text   NOT NULL,
    item_id     bigint NOT NULL,
    game        text   NOT NULL,
    captured_at bigint NOT NULL,
    name        text
);
GRANT SELECT, DELETE ON wc.saved_name_change TO wc_worker, wc_maint;

-- Bootstrap cursor: the next heap page to read, and the page count when the
-- bootstrap began.
CREATE TABLE wc.saved_name_state (
    id        int PRIMARY KEY DEFAULT 1 CHECK (id = 1),
    next_page bigint NOT NULL DEFAULT 0,
    end_page  bigint,
    done_at   timestamptz
);
INSERT INTO wc.saved_name_state DEFAULT VALUES;
GRANT SELECT, UPDATE ON wc.saved_name_state TO wc_worker, wc_maint;

CREATE FUNCTION wc.saved_name_ins() RETURNS trigger
LANGUAGE plpgsql SECURITY DEFINER SET search_path = pg_catalog, wc AS $$
BEGIN
    INSERT INTO wc.saved_name_change (source_game, item_id, game, captured_at, name)
    SELECT DISTINCT ON (source_game, item_id) source_game, item_id, game, captured_at, name
      FROM new_rows
     WHERE name <> '' AND name NOT ILIKE 'item:%'
     ORDER BY source_game, item_id, game COLLATE "C", captured_at DESC;
    RETURN NULL;
END $$;

-- Deleted rows are logged only when no serving row beats them: a row the
-- winner already beats cannot change the answer.
CREATE FUNCTION wc.saved_name_del() RETURNS trigger
LANGUAGE plpgsql SECURITY DEFINER SET search_path = pg_catalog, wc AS $$
BEGIN
    INSERT INTO wc.saved_name_change (source_game, item_id, game, captured_at)
    SELECT DISTINCT o.source_game, o.item_id, o.game, o.captured_at
      FROM old_rows o
     WHERE o.name <> '' AND o.name NOT ILIKE 'item:%'
       AND NOT EXISTS (SELECT 1 FROM wc_serve.saved_item_name s
                        WHERE s.source_game = o.source_game AND s.item_id = o.item_id
                          AND (s.game COLLATE "C" < o.game COLLATE "C"
                               OR (s.game = o.game AND s.captured_at > o.captured_at)));
    RETURN NULL;
END $$;

-- An update is a delete of the old row and an insert of the new one.
CREATE FUNCTION wc.saved_name_upd() RETURNS trigger
LANGUAGE plpgsql SECURITY DEFINER SET search_path = pg_catalog, wc AS $$
BEGIN
    INSERT INTO wc.saved_name_change (source_game, item_id, game, captured_at)
    SELECT DISTINCT o.source_game, o.item_id, o.game, o.captured_at
      FROM old_rows o
     WHERE o.name <> '' AND o.name NOT ILIKE 'item:%';
    INSERT INTO wc.saved_name_change (source_game, item_id, game, captured_at, name)
    SELECT DISTINCT ON (source_game, item_id) source_game, item_id, game, captured_at, name
      FROM new_rows
     WHERE name <> '' AND name NOT ILIKE 'item:%'
     ORDER BY source_game, item_id, game COLLATE "C", captured_at DESC;
    RETURN NULL;
END $$;

-- TRUNCATE empties the serving table and restarts the bootstrap.
CREATE FUNCTION wc.saved_name_truncate() RETURNS trigger
LANGUAGE plpgsql SECURITY DEFINER SET search_path = pg_catalog, wc AS $$
BEGIN
    DELETE FROM wc_serve.saved_item_name;
    DELETE FROM wc.saved_name_change;
    UPDATE wc.saved_name_state SET next_page = 0, end_page = NULL, done_at = NULL;
    RETURN NULL;
END $$;
REVOKE ALL ON FUNCTION wc.saved_name_ins(), wc.saved_name_del(), wc.saved_name_upd(), wc.saved_name_truncate() FROM PUBLIC;

-- The winner for each key in the arrays, recomputed from the source by the
-- (source_game, item_id, captured_at DESC) index. name is NULL when the key
-- has no valid-name row left.
CREATE FUNCTION wc.saved_name_recompute(p_sg text[], p_item bigint[])
RETURNS TABLE (source_game text, item_id bigint, game text, captured_at bigint, name text)
LANGUAGE sql STABLE SET search_path = pg_catalog, wc AS $$
    SELECT k.sg, k.item, b.game, b.captured_at, b.name
      FROM unnest(p_sg, p_item) AS k(sg, item)
      LEFT JOIN LATERAL (
            SELECT a.game, a.captured_at, a.name
              FROM marketlens_import.local_auction_snapshots a
             WHERE a.source_game = k.sg AND a.item_id = k.item
               AND a.name <> '' AND a.name NOT ILIKE 'item:%'
             ORDER BY a.game COLLATE "C", a.captured_at DESC
             LIMIT 1) b ON true
$$;

-- Write exact winners: upsert where they differ, delete keys that have none.
CREATE FUNCTION wc.saved_name_put_exact(p_sg text[], p_item bigint[]) RETURNS int
LANGUAGE plpgsql SET search_path = pg_catalog, wc AS $$
DECLARE n int; d int;
BEGIN
    WITH r AS (SELECT * FROM wc.saved_name_recompute(p_sg, p_item))
    INSERT INTO wc_serve.saved_item_name AS s (source_game, item_id, game, captured_at, name)
    SELECT r.source_game, r.item_id, r.game, r.captured_at, r.name FROM r WHERE r.name IS NOT NULL
     ORDER BY 1, 2
    ON CONFLICT (source_game, item_id) DO UPDATE
       SET game = excluded.game, captured_at = excluded.captured_at, name = excluded.name
     WHERE (s.game, s.captured_at, s.name) IS DISTINCT FROM (excluded.game, excluded.captured_at, excluded.name);
    GET DIAGNOSTICS n = ROW_COUNT;
    DELETE FROM wc_serve.saved_item_name s
     USING unnest(p_sg, p_item) AS k(sg, item)
     WHERE s.source_game = k.sg AND s.item_id = k.item
       AND NOT EXISTS (SELECT 1 FROM marketlens_import.local_auction_snapshots a
                        WHERE a.source_game = k.sg AND a.item_id = k.item
                          AND a.name <> '' AND a.name NOT ILIKE 'item:%');
    GET DIAGNOSTICS d = ROW_COUNT;
    RETURN n + d;
END $$;

-- Merge candidate rows into the serving table: a candidate replaces the
-- serving row only when it wins (game first in byte order, then newest).
CREATE FUNCTION wc.saved_name_merge(p_sg text[], p_item bigint[], p_game text[], p_at bigint[], p_name text[]) RETURNS int
LANGUAGE plpgsql SET search_path = pg_catalog, wc AS $$
DECLARE n int;
BEGIN
    INSERT INTO wc_serve.saved_item_name AS s (source_game, item_id, game, captured_at, name)
    SELECT c.sg, c.item, c.game, c.at, c.name
      FROM (SELECT DISTINCT ON (sg, item) sg, item, game, at, name
              FROM unnest(p_sg, p_item, p_game, p_at, p_name) AS u(sg, item, game, at, name)
             ORDER BY sg, item, game COLLATE "C", at DESC) c
     ORDER BY 1, 2
    ON CONFLICT (source_game, item_id) DO UPDATE
       SET game = excluded.game, captured_at = excluded.captured_at, name = excluded.name
     WHERE excluded.game COLLATE "C" < s.game COLLATE "C"
        OR (excluded.game = s.game AND excluded.captured_at > s.captured_at)
        OR (excluded.game = s.game AND excluded.captured_at = s.captured_at AND excluded.name <> s.name);
    GET DIAGNOSTICS n = ROW_COUNT;
    RETURN n;
END $$;

-- Fold up to p_limit log rows, oldest first. Keys with a removed row are
-- recomputed; the rest merge their inserted candidates. Returns the log rows
-- consumed (0 = the log is empty).
CREATE FUNCTION wc.saved_name_fold(p_limit int) RETURNS int
LANGUAGE plpgsql SET search_path = pg_catalog, wc AS $$
DECLARE
    n int;
    gsg text[]; gitem bigint[];
    csg text[]; citem bigint[]; cgame text[]; cat bigint[]; cname text[];
BEGIN
    WITH b AS (
        DELETE FROM wc.saved_name_change c
         WHERE c.id IN (SELECT id FROM wc.saved_name_change ORDER BY id LIMIT p_limit FOR UPDATE SKIP LOCKED)
        RETURNING c.source_game, c.item_id, c.game, c.captured_at, c.name
    ), gone AS (
        SELECT DISTINCT source_game, item_id FROM b WHERE name IS NULL
    ), cand AS (
        SELECT * FROM b
         WHERE b.name IS NOT NULL
           AND NOT EXISTS (SELECT 1 FROM gone g WHERE (g.source_game, g.item_id) = (b.source_game, b.item_id))
    )
    SELECT (SELECT count(*) FROM b),
           (SELECT array_agg(source_game ORDER BY source_game, item_id) FROM gone),
           (SELECT array_agg(item_id ORDER BY source_game, item_id) FROM gone),
           c.*
      INTO n, gsg, gitem, csg, citem, cgame, cat, cname
      FROM (SELECT array_agg(source_game), array_agg(item_id), array_agg(game), array_agg(captured_at), array_agg(name)
              FROM cand) c;
    IF coalesce(n, 0) = 0 THEN
        RETURN 0;
    END IF;
    IF gsg IS NOT NULL THEN
        PERFORM wc.saved_name_put_exact(gsg, gitem);
    END IF;
    IF csg IS NOT NULL THEN
        PERFORM wc.saved_name_merge(csg, citem, cgame, cat, cname);
    END IF;
    RETURN n;
END $$;

-- One bootstrap step: merge the best candidate per key from the next p_pages
-- heap pages (a TID range scan). Returns the pages read (0 = finished).
CREATE FUNCTION wc.saved_name_bootstrap(p_pages int) RETURNS int
LANGUAGE plpgsql SET search_path = pg_catalog, wc AS $$
DECLARE
    st wc.saved_name_state;
    upto bigint;
    csg text[]; citem bigint[]; cgame text[]; cat bigint[]; cname text[];
BEGIN
    SELECT * INTO st FROM wc.saved_name_state WHERE id = 1 FOR UPDATE;
    IF st.done_at IS NOT NULL THEN
        RETURN 0;
    END IF;
    IF st.end_page IS NULL THEN
        st.end_page := pg_relation_size('marketlens_import.local_auction_snapshots') / current_setting('block_size')::bigint;
        UPDATE wc.saved_name_state SET end_page = st.end_page WHERE id = 1;
    END IF;
    IF st.next_page >= st.end_page THEN
        UPDATE wc.saved_name_state SET done_at = now() WHERE id = 1;
        RETURN 0;
    END IF;
    upto := least(st.next_page + p_pages, st.end_page);
    SELECT array_agg(source_game), array_agg(item_id), array_agg(game), array_agg(captured_at), array_agg(name)
      INTO csg, citem, cgame, cat, cname
      FROM (SELECT DISTINCT ON (source_game, item_id) source_game, item_id, game, captured_at, name
              FROM marketlens_import.local_auction_snapshots
             WHERE ctid >= format('(%s,0)', st.next_page)::tid AND ctid < format('(%s,0)', upto)::tid
               AND name <> '' AND name NOT ILIKE 'item:%'
             ORDER BY source_game, item_id, game COLLATE "C", captured_at DESC) c;
    IF csg IS NOT NULL THEN
        PERFORM wc.saved_name_merge(csg, citem, cgame, cat, cname);
    END IF;
    UPDATE wc.saved_name_state SET next_page = upto WHERE id = 1;
    RETURN upto - st.next_page;
END $$;

REVOKE ALL ON FUNCTION wc.saved_name_recompute(text[], bigint[]), wc.saved_name_put_exact(text[], bigint[]),
    wc.saved_name_merge(text[], bigint[], text[], bigint[], text[]), wc.saved_name_fold(int), wc.saved_name_bootstrap(int) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION wc.saved_name_recompute(text[], bigint[]), wc.saved_name_put_exact(text[], bigint[]),
    wc.saved_name_merge(text[], bigint[], text[], bigint[], text[]), wc.saved_name_fold(int), wc.saved_name_bootstrap(int) TO wc_worker, wc_maint;

DO $$
BEGIN
    IF to_regclass('marketlens_import.local_auction_snapshots') IS NULL THEN
        RETURN;
    END IF;
    CREATE TRIGGER saved_name_ins AFTER INSERT ON marketlens_import.local_auction_snapshots
        REFERENCING NEW TABLE AS new_rows FOR EACH STATEMENT EXECUTE FUNCTION wc.saved_name_ins();
    CREATE TRIGGER saved_name_del AFTER DELETE ON marketlens_import.local_auction_snapshots
        REFERENCING OLD TABLE AS old_rows FOR EACH STATEMENT EXECUTE FUNCTION wc.saved_name_del();
    CREATE TRIGGER saved_name_upd AFTER UPDATE ON marketlens_import.local_auction_snapshots
        REFERENCING OLD TABLE AS old_rows NEW TABLE AS new_rows FOR EACH STATEMENT EXECUTE FUNCTION wc.saved_name_upd();
    CREATE TRIGGER saved_name_trunc AFTER TRUNCATE ON marketlens_import.local_auction_snapshots
        FOR EACH STATEMENT EXECUTE FUNCTION wc.saved_name_truncate();
    ALTER TABLE marketlens_import.local_auction_snapshots
        ENABLE ALWAYS TRIGGER saved_name_ins, ENABLE ALWAYS TRIGGER saved_name_del,
        ENABLE ALWAYS TRIGGER saved_name_upd, ENABLE ALWAYS TRIGGER saved_name_trunc;
END $$;

INSERT INTO wc.job (name, area, owner, every, enabled) VALUES
    ('serve_saved_names', 'serving', 'claude', '1 minute', true)
ON CONFLICT (name) DO NOTHING;
