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
-- then the newest captured_at. Provenance of that winning observation is
-- stored on the row (game, captured_at, crafter, item_source, category).
-- A placeholder never replaces a real name. An unchanged winner is not
-- rewritten until its capture is at least 6 h newer, so a daily rescan does
-- not rewrite the dictionary.
--
-- Inserts maintain the row in the same transaction. Deletes do not: auction
-- retention must not rescan history or forget a name whose snapshots aged
-- out. Unknown items are absent; callers treat absence as unknown.
--
-- Existing names are copied once, in bounded TID-range pages, by
-- serve_item_names under the shared bootstrap slot. The job is inserted
-- disabled; the deployment enables it. After done_at is set the job reads
-- one state row and returns. There is no refresh loop.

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
    id        int PRIMARY KEY DEFAULT 1 CHECK (id = 1),
    next_page bigint NOT NULL DEFAULT 0,
    end_page  bigint,
    done_at   timestamptz
);
INSERT INTO wc.item_name_bootstrap DEFAULT VALUES;
GRANT SELECT, UPDATE ON wc.item_name_bootstrap TO wc_worker, wc_maint;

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
             ORDER BY sg, item, game COLLATE "C", at DESC) c
     ORDER BY 1, 3
    ON CONFLICT (source_game, locale, item_id) DO UPDATE
        SET name = excluded.name,
            game = excluded.game,
            captured_at = excluded.captured_at,
            crafter = excluded.crafter,
            item_source = excluded.item_source,
            category = excluded.category
      WHERE (excluded.game COLLATE "C" < s.game COLLATE "C"
             OR (excluded.game = s.game AND excluded.captured_at >= s.captured_at))
        AND ((s.name, s.game, s.crafter, s.item_source, s.category)
                IS DISTINCT FROM
             (excluded.name, excluded.game, excluded.crafter, excluded.item_source, excluded.category)
             OR excluded.captured_at >= s.captured_at + 21600);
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
             ORDER BY source_game, item_id, game COLLATE "C", captured_at DESC) c;
    IF csg IS NOT NULL THEN
        PERFORM wc.item_name_merge(csg, citem, cgame, cat, cname, ccrafter, csrc, ccat);
    END IF;
    UPDATE wc.item_name_bootstrap SET next_page = upto WHERE id = 1;
    IF upto >= st.end_page THEN
        UPDATE wc.item_name_bootstrap SET done_at = now() WHERE id = 1;
    END IF;
    RETURN upto - st.next_page;
END $$;

REVOKE ALL ON FUNCTION wc.item_name_merge(text[], bigint[], text[], bigint[], text[], text[], text[], text[]),
    wc.item_name_observe(text, bigint, text, bigint, text, text, text, text),
    wc.item_name_capture(), wc.item_name_bootstrap_step(int) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION wc.item_name_merge(text[], bigint[], text[], bigint[], text[], text[], text[], text[]),
    wc.item_name_observe(text, bigint, text, bigint, text, text, text, text),
    wc.item_name_bootstrap_step(int) TO wc_worker, wc_maint;
GRANT EXECUTE ON FUNCTION wc.item_name_capture() TO wc_ingest, wc_worker, wc_maint;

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
