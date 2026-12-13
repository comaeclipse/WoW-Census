-- Retire legacy serve_pack_pages after keyed pack pages are published and
-- verified in production (step 6 of 2.2 rollout).
-- Refuses if site publication marker is absent, any bootstrap cursor is active,
-- or any edition with pack input is missing or unpublished.
DO $$
DECLARE
    r record;
    missing text;
BEGIN
    IF NOT EXISTS (SELECT 1 FROM wc.serve_pack_bootstrap WHERE name = 'published') THEN
        RAISE EXCEPTION 'cannot retire serve_pack_pages: wc.serve_pack_bootstrap published marker missing';
    END IF;
    IF EXISTS (SELECT 1 FROM wc.serve_pack_bootstrap_cursor) THEN
        RAISE EXCEPTION 'cannot retire serve_pack_pages: active bootstrap cursor(s) still present';
    END IF;
    IF NOT EXISTS (SELECT 1 FROM wc.serve_pack_state) THEN
        RAISE EXCEPTION 'cannot retire serve_pack_pages: wc.serve_pack_state is empty';
    END IF;
    IF EXISTS (SELECT 1 FROM wc.serve_pack_state WHERE NOT published) THEN
        RAISE EXCEPTION 'cannot retire serve_pack_pages: unpublished editions remain in wc.serve_pack_state';
    END IF;
    SELECT string_agg(e.edition, ', ' ORDER BY e.edition) INTO missing
      FROM (
          SELECT edition FROM wc_serve.profile_seen
          UNION SELECT edition FROM wc.serve_item_applied
          UNION SELECT source_game FROM marketlens_import.character_armory_builds
          UNION SELECT source_game FROM marketlens_import.character_inspects
          UNION SELECT 'forever' WHERE EXISTS (SELECT 1 FROM marketlens_import.forever_armory_profiles)
      ) e
     WHERE (SELECT count(*) FROM wc.serve_pack_state s WHERE s.source_game = e.edition AND s.published) < 2;
    IF missing IS NOT NULL THEN
        RAISE EXCEPTION 'cannot retire serve_pack_pages: newly discovered or unpublished edition(s): %', missing;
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

UPDATE wc.job SET enabled = false WHERE name = 'serve_pack_pages';
