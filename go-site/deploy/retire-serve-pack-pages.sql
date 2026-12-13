-- Retire legacy serve_pack_pages after keyed pack pages are published and
-- verified in production (step 6 of 2.2 rollout).
DO $$
DECLARE r record;
BEGIN
    IF NOT EXISTS (SELECT 1 FROM wc.serve_pack_state) THEN
        RAISE EXCEPTION 'cannot retire serve_pack_pages: wc.serve_pack_state is empty';
    END IF;
    IF EXISTS (SELECT 1 FROM wc.serve_pack_state WHERE NOT published) THEN
        RAISE EXCEPTION 'cannot retire serve_pack_pages: unpublished editions remain in wc.serve_pack_state';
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
