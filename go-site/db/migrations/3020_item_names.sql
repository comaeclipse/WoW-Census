-- 3020: canonical item-name dictionary (checklist 5.1a).
--
-- Public profession pages and the auction importer both used to resolve a
-- relatively static name by reading marketlens_import.local_auction_snapshots.
-- The page query was DISTINCT ON (item_id) over a whole edition: retail sorted
-- about 11M rows, spilled up to 800 MB of temp files, and was cancelled at the
-- web role's 10 s statement_timeout. The importer did the same history read
-- per incoming item id.
--
-- wc_serve.item_name keeps one current name per edition, locale and item.
-- Snapshots do not record a locale; every current writer is en_US, and a
-- later locale is a different key so it cannot overwrite en_US.
--
-- Precedence, matching the live page query: ignore empty names and names
-- like 'item:%'; the winner is the lowest game in byte order (COLLATE "C"),
-- then the newest captured_at. The snapshot primary key already makes
-- (source_game, game, item_id, captured_at) unique. A batch that still ties
-- on that key orders by name, crafter, item_source, then category, also in
-- byte order, so the merge result does not depend on input order.
-- Provenance of that winning observation is stored on the row. A newer
-- winning capture is always stored, even when the displayed name is
-- unchanged. Skipping that timestamp for a few hours would let a later,
-- older correction replace a newer observation the dictionary had already
-- seen. A placeholder never replaces a real name. A repeated snapshot
-- (ON CONFLICT DO NOTHING) does not fire the insert trigger. A losing
-- observation does not write.
--
-- Inserts maintain the row in the same transaction. Deletes do not: auction
-- retention must not rescan history or forget a name whose snapshots aged
-- out. Unknown items are absent; callers treat absence as unknown.
--
-- Installation, bootstrap, readiness and publication are separate.
-- This migration only installs the table, the trigger and a disabled job.
-- Readers keep their previous queries until wc.item_name_publish(), which
-- refuses to run before wc.item_name_mark_ready(). serve_item_names copies
-- existing names in bounded TID-range pages under the shared bootstrap slot
-- and stops at done_at. It does not mark the dictionary ready or published.

CREATE TABLE wc_serve.item_name (
    source_game text   NOT NULL,
    locale      text   NOT NULL DEFAULT 'en_US',
    item_id     bigint NOT NULL,
    name        text   NOT NULL,
    game        text   NOT NULL,
    captured_at bigint NOT NULL,
    crafter     text,
    item_source text,
    category    text,
    origin      text   NOT NULL DEFAULT 'auction_snapshot',
    PRIMARY KEY (source_game, locale, item_id),
    CHECK (name <> '' AND name NOT ILIKE 'item:%'),
    CHECK (locale <> '')
);
CREATE INDEX item_name_by_name ON wc_serve.item_name (source_game, locale, name, captured_at DESC);
GRANT SELECT ON wc_serve.item_name TO wc_web, wc_ingest, wc_worker, wc_maint;
GRANT INSERT, UPDATE ON wc_serve.item_name TO wc_worker, wc_maint;

CREATE TABLE wc.item_name_bootstrap (
    id           int PRIMARY KEY DEFAULT 1 CHECK (id = 1),
    next_page    bigint NOT NULL DEFAULT 0,
    end_page     bigint,
    done_at      timestamptz,
    ready_at     timestamptz,
    published_at timestamptz
);
INSERT INTO wc.item_name_bootstrap DEFAULT VALUES;
GRANT SELECT ON wc.item_name_bootstrap TO wc_web, wc_ingest, wc_worker, wc_maint;
GRANT UPDATE ON wc.item_name_bootstrap TO wc_worker, wc_maint;

-- Merge already-chosen candidate rows. A candidate replaces the stored name
-- only when it wins precedence. Returns the number of rows inserted or updated.
CREATE FUNCTION wc.item_name_merge(
    p_sg text[], p_item bigint[], p_game text[], p_at bigint[],
    p_name text[], p_crafter text[], p_source text[], p_category text[])
RETURNS int
LANGUAGE plpgsql SECURITY DEFINER SET search_path = pg_catalog, wc, wc_serve AS $$
DECLARE n int;
BEGIN
    INSERT INTO wc_serve.item_name AS s
        (source_game, locale, item_id, name, game, captured_at, crafter, item_source, category, origin)
    SELECT c.sg, 'en_US', c.item, c.name, c.game, c.at, c.crafter, c.src, c.cat, 'auction_snapshot'
      FROM (SELECT DISTINCT ON (sg, item) sg, item, game, at, name, crafter, src, cat
              FROM unnest(p_sg, p_item, p_game, p_at, p_name, p_crafter, p_source, p_category)
                AS u(sg, item, game, at, name, crafter, src, cat)
             WHERE name <> '' AND name NOT ILIKE 'item:%'
             ORDER BY sg, item, game COLLATE "C", at DESC, name COLLATE "C",
                      coalesce(crafter, '') COLLATE "C",
                      coalesce(src, '') COLLATE "C",
                      coalesce(cat, '') COLLATE "C") c
     ORDER BY 1, 3
    ON CONFLICT (source_game, locale, item_id) DO UPDATE
        SET name = excluded.name,
            game = excluded.game,
            captured_at = excluded.captured_at,
            crafter = excluded.crafter,
            item_source = excluded.item_source,
            category = excluded.category
      WHERE (excluded.game COLLATE "C", -excluded.captured_at, excluded.name COLLATE "C",
             coalesce(excluded.crafter, '') COLLATE "C",
             coalesce(excluded.item_source, '') COLLATE "C",
             coalesce(excluded.category, '') COLLATE "C")
            <
            (s.game COLLATE "C", -s.captured_at, s.name COLLATE "C",
             coalesce(s.crafter, '') COLLATE "C",
             coalesce(s.item_source, '') COLLATE "C",
             coalesce(s.category, '') COLLATE "C");
    GET DIAGNOSTICS n = ROW_COUNT;
    RETURN n;
END $$;

CREATE FUNCTION wc.item_name_observe(
    p_sg text, p_item bigint, p_game text, p_at bigint,
    p_name text, p_crafter text, p_source text, p_category text)
RETURNS void
LANGUAGE plpgsql SECURITY DEFINER SET search_path = pg_catalog, wc AS $$
BEGIN
    IF p_sg IS NULL OR p_item IS NULL OR p_game IS NULL OR p_at IS NULL THEN
        RETURN;
    END IF;
    PERFORM wc.item_name_merge(
        ARRAY[p_sg], ARRAY[p_item], ARRAY[p_game], ARRAY[p_at],
        ARRAY[p_name], ARRAY[p_crafter], ARRAY[p_source], ARRAY[p_category]);
END $$;

CREATE FUNCTION wc.item_name_capture() RETURNS trigger
LANGUAGE plpgsql SECURITY DEFINER SET search_path = pg_catalog, wc AS $$
BEGIN
    PERFORM wc.item_name_observe(NEW.source_game, NEW.item_id, NEW.game, NEW.captured_at,
        NEW.name, NEW.crafter, NEW.item_source, NEW.category);
    RETURN NULL;
END $$;

-- One bootstrap page. Returns the number of heap pages read (0 = finished).
CREATE FUNCTION wc.item_name_bootstrap_step(p_pages int) RETURNS int
LANGUAGE plpgsql SECURITY DEFINER SET search_path = pg_catalog, wc, wc_serve AS $$
DECLARE
    st wc.item_name_bootstrap;
    upto bigint;
    csg text[]; citem bigint[]; cgame text[]; cat bigint[];
    cname text[]; ccrafter text[]; csrc text[]; ccat text[];
BEGIN
    PERFORM set_config('statement_timeout', '3500ms', true);
    PERFORM set_config('lock_timeout', '500ms', true);
    SELECT * INTO st FROM wc.item_name_bootstrap WHERE id = 1 FOR UPDATE;
    IF st.done_at IS NOT NULL THEN
        RETURN 0;
    END IF;
    IF st.end_page IS NULL THEN
        st.end_page := pg_relation_size('marketlens_import.local_auction_snapshots')
            / current_setting('block_size')::bigint;
        UPDATE wc.item_name_bootstrap SET end_page = st.end_page WHERE id = 1;
    END IF;
    IF st.next_page >= st.end_page THEN
        UPDATE wc.item_name_bootstrap SET done_at = now() WHERE id = 1;
        RETURN 0;
    END IF;
    upto := least(st.next_page + p_pages, st.end_page);
    SELECT array_agg(source_game), array_agg(item_id), array_agg(game), array_agg(captured_at),
           array_agg(name), array_agg(crafter), array_agg(item_source), array_agg(category)
      INTO csg, citem, cgame, cat, cname, ccrafter, csrc, ccat
      FROM (SELECT DISTINCT ON (source_game, item_id)
                   source_game, item_id, game, captured_at, name, crafter, item_source, category
              FROM marketlens_import.local_auction_snapshots
             WHERE ctid >= format('(%s,0)', st.next_page)::tid
               AND ctid < format('(%s,0)', upto)::tid
               AND name <> '' AND name NOT ILIKE 'item:%'
             ORDER BY source_game, item_id, game COLLATE "C", captured_at DESC, name COLLATE "C",
                      coalesce(crafter, '') COLLATE "C",
                      coalesce(item_source, '') COLLATE "C",
                      coalesce(category, '') COLLATE "C") c;
    IF csg IS NOT NULL THEN
        PERFORM wc.item_name_merge(csg, citem, cgame, cat, cname, ccrafter, csrc, ccat);
    END IF;
    UPDATE wc.item_name_bootstrap SET next_page = upto WHERE id = 1;
    IF upto >= st.end_page THEN
        UPDATE wc.item_name_bootstrap SET done_at = now() WHERE id = 1;
    END IF;
    RETURN upto - st.next_page;
END $$;

-- True only after the explicit publication step. Missing state is not published.
CREATE FUNCTION wc.item_name_published() RETURNS boolean
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = pg_catalog, wc AS $$
    SELECT coalesce((SELECT published_at IS NOT NULL FROM wc.item_name_bootstrap WHERE id = 1), false)
$$;

-- Bounded sample against the per-item winner. This does not sort an edition.
-- It refuses to run before bootstrap finishes and does not publish.
CREATE FUNCTION wc.item_name_mark_ready(p_per_edition int) RETURNS int
LANGUAGE plpgsql SECURITY DEFINER SET search_path = pg_catalog, wc, wc_serve AS $$
DECLARE
    st wc.item_name_bootstrap;
    ed text;
    item bigint;
    snap text;
    dict text;
    compared int := 0;
BEGIN
    IF p_per_edition IS NULL OR p_per_edition < 1 OR p_per_edition > 200 THEN
        RAISE EXCEPTION 'item_name_mark_ready sample must be between 1 and 200';
    END IF;
    PERFORM set_config('statement_timeout', '4000ms', true);
    PERFORM set_config('lock_timeout', '500ms', true);
    SELECT * INTO st FROM wc.item_name_bootstrap WHERE id = 1 FOR UPDATE;
    IF st.done_at IS NULL THEN
        RAISE EXCEPTION 'item name bootstrap is not finished';
    END IF;
    IF st.published_at IS NOT NULL THEN
        RAISE EXCEPTION 'item name dictionary is already published';
    END IF;
    IF to_regclass('marketlens_import.local_auction_snapshots') IS NULL THEN
        UPDATE wc.item_name_bootstrap SET ready_at = now() WHERE id = 1;
        RETURN 0;
    END IF;
    FOR ed IN SELECT DISTINCT source_game FROM wc_serve.item_name WHERE locale = 'en_US'
    LOOP
        FOR item IN
            SELECT s.item_id FROM (
                SELECT item_id FROM marketlens_import.local_auction_snapshots
                 WHERE source_game = ed AND name <> '' AND name NOT ILIKE 'item:%'
                 LIMIT 4000
            ) s
            GROUP BY s.item_id
            LIMIT p_per_edition
        LOOP
            SELECT name INTO snap FROM marketlens_import.local_auction_snapshots
             WHERE source_game = ed AND item_id = item
               AND name <> '' AND name NOT ILIKE 'item:%'
             ORDER BY game COLLATE "C", captured_at DESC, name COLLATE "C",
                      coalesce(crafter, '') COLLATE "C",
                      coalesce(item_source, '') COLLATE "C",
                      coalesce(category, '') COLLATE "C"
             LIMIT 1;
            SELECT name INTO dict FROM wc_serve.item_name
             WHERE source_game = ed AND locale = 'en_US' AND item_id = item;
            IF snap IS DISTINCT FROM dict THEN
                RAISE EXCEPTION 'item name mismatch edition % item % snapshot % dictionary %', ed, item, snap, dict;
            END IF;
            compared := compared + 1;
        END LOOP;
    END LOOP;
    IF compared = 0 AND EXISTS (
        SELECT 1 FROM marketlens_import.local_auction_snapshots
         WHERE name <> '' AND name NOT ILIKE 'item:%' LIMIT 1
    ) AND EXISTS (SELECT 1 FROM wc_serve.item_name LIMIT 1) THEN
        RAISE EXCEPTION 'item name readiness saw names but compared nothing';
    END IF;
    IF compared = 0 AND NOT EXISTS (SELECT 1 FROM wc_serve.item_name LIMIT 1)
       AND EXISTS (
            SELECT 1 FROM marketlens_import.local_auction_snapshots
             WHERE name <> '' AND name NOT ILIKE 'item:%' LIMIT 1
       ) THEN
        RAISE EXCEPTION 'item name bootstrap finished with no dictionary rows';
    END IF;
    UPDATE wc.item_name_bootstrap SET ready_at = now() WHERE id = 1;
    RETURN compared;
END $$;

CREATE FUNCTION wc.item_name_publish() RETURNS void
LANGUAGE plpgsql SECURITY DEFINER SET search_path = pg_catalog, wc AS $$
DECLARE st wc.item_name_bootstrap;
BEGIN
    PERFORM set_config('lock_timeout', '500ms', true);
    SELECT * INTO st FROM wc.item_name_bootstrap WHERE id = 1 FOR UPDATE;
    IF st.ready_at IS NULL THEN
        RAISE EXCEPTION 'item name dictionary is not ready';
    END IF;
    IF st.published_at IS NULL THEN
        UPDATE wc.item_name_bootstrap SET published_at = now() WHERE id = 1;
    END IF;
END $$;

CREATE FUNCTION wc.item_name_unpublish() RETURNS void
LANGUAGE plpgsql SECURITY DEFINER SET search_path = pg_catalog, wc AS $$
BEGIN
    PERFORM set_config('lock_timeout', '500ms', true);
    UPDATE wc.item_name_bootstrap SET published_at = NULL WHERE id = 1;
END $$;

REVOKE ALL ON FUNCTION wc.item_name_merge(text[], bigint[], text[], bigint[], text[], text[], text[], text[]),
    wc.item_name_observe(text, bigint, text, bigint, text, text, text, text),
    wc.item_name_capture(), wc.item_name_bootstrap_step(int),
    wc.item_name_published(), wc.item_name_mark_ready(int),
    wc.item_name_publish(), wc.item_name_unpublish() FROM PUBLIC;
GRANT EXECUTE ON FUNCTION wc.item_name_merge(text[], bigint[], text[], bigint[], text[], text[], text[], text[]),
    wc.item_name_observe(text, bigint, text, bigint, text, text, text, text),
    wc.item_name_bootstrap_step(int) TO wc_worker, wc_maint;
GRANT EXECUTE ON FUNCTION wc.item_name_capture() TO wc_ingest, wc_worker, wc_maint;
GRANT EXECUTE ON FUNCTION wc.item_name_published() TO wc_web, wc_ingest, wc_worker, wc_maint;
GRANT EXECUTE ON FUNCTION wc.item_name_mark_ready(int), wc.item_name_publish(), wc.item_name_unpublish() TO wc_maint;

DO $$
BEGIN
    IF to_regclass('marketlens_import.local_auction_snapshots') IS NULL THEN
        RETURN;
    END IF;
    CREATE TRIGGER item_name_capture
        AFTER INSERT ON marketlens_import.local_auction_snapshots
        FOR EACH ROW EXECUTE FUNCTION wc.item_name_capture();
    ALTER TABLE marketlens_import.local_auction_snapshots ENABLE ALWAYS TRIGGER item_name_capture;
END $$;

INSERT INTO wc.job (name, area, owner, every, enabled) VALUES
    ('serve_item_names', 'serving', 'grok', '1 minute', false)
ON CONFLICT (name) DO NOTHING;
