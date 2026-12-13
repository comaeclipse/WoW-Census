-- Exact inverse of migration 3013, for install-serve-pack.py --rollback.
-- Removes the keyed pack tables, change log and triggers, restores the 3011
-- input-event triggers for serve_pack_pages, re-enables serve_pack_pages, and
-- deletes the 3013 row from wc.schema_migrations.
DO $$
DECLARE r record;
BEGIN
    FOR r IN SELECT * FROM (VALUES
        ('wc_serve.profile_seen'),
        ('wc.serve_item_applied'),
        ('marketlens_import.character_inspects'),
        ('marketlens_import.character_armory_builds'),
        ('marketlens_import.character_armory_gear'),
        ('marketlens_import.forever_armory_talents'),
        ('marketlens_import.forever_armory_gear'),
        ('marketlens_import.character_armory_profiles'),
        ('marketlens_import.forever_armory_profiles'),
        ('wc.serve_item_backfill')
    ) x(tbl) LOOP
        CONTINUE WHEN to_regclass(r.tbl) IS NULL;
        EXECUTE format('DROP TRIGGER IF EXISTS serve_pack_ins ON %s', r.tbl);
        EXECUTE format('DROP TRIGGER IF EXISTS serve_pack_del ON %s', r.tbl);
        EXECUTE format('DROP TRIGGER IF EXISTS serve_pack_upd ON %s', r.tbl);
    END LOOP;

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
        EXECUTE format('CREATE TRIGGER job_input_ins AFTER INSERT ON %s REFERENCING NEW TABLE AS new_rows FOR EACH STATEMENT EXECUTE FUNCTION wc.job_input_changed(%L)', r.tbl, 'serve_pack_pages');
        EXECUTE format('CREATE TRIGGER job_input_del AFTER DELETE ON %s REFERENCING OLD TABLE AS old_rows FOR EACH STATEMENT EXECUTE FUNCTION wc.job_input_changed(%L)', r.tbl, 'serve_pack_pages');
        EXECUTE format('CREATE TRIGGER job_input_upd AFTER UPDATE ON %s REFERENCING OLD TABLE AS old_rows NEW TABLE AS new_rows FOR EACH STATEMENT EXECUTE FUNCTION wc.job_input_changed(%L)', r.tbl, 'serve_pack_pages');
        EXECUTE format('CREATE TRIGGER job_input_trunc AFTER TRUNCATE ON %s FOR EACH STATEMENT EXECUTE FUNCTION wc.job_input_changed(%L)', r.tbl, 'serve_pack_pages');
    END LOOP;
END $$;

-- One pending event so the restored timer runs once and catches up.
INSERT INTO wc.job_input_event (job, transaction_id) VALUES ('serve_pack_pages', txid_current());

DROP FUNCTION IF EXISTS wc.serve_pack_log_ins(), wc.serve_pack_log_del(),
    wc.serve_pack_log_upd(), wc.serve_pack_log_profile(),
    wc.serve_pack_rank(timestamptz, boolean);
DROP TABLE IF EXISTS wc.serve_pack_change, wc.serve_pack_watch, wc.serve_pack_bootstrap,
    wc.serve_pack_bootstrap_cursor, wc.serve_pack_state, wc.serve_pack_row, wc.serve_pack_dict,
    wc.serve_pack_member, wc.serve_pack_inspect;

DELETE FROM wc.job WHERE name = 'serve_pack_fold';
UPDATE wc.job SET enabled = true WHERE name = 'serve_pack_pages';
DELETE FROM wc.schema_migrations WHERE version = 3013;
