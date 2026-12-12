-- Exact inverse of migration 3012, for install-serve-fresh.py --rollback.
-- Restores the 3011 input-event triggers and the 5-minute serve_page_fresh
-- timer, removes the change log, its triggers and the apply functions, and
-- deletes the 3012 row. Serving rows stay; the previous worker rebuilds them.
DO $$
DECLARE r record;
BEGIN
    FOR r IN SELECT * FROM (VALUES
        ('wc.census_cnt_zone_day'), ('wc.census_latest'), ('wc.census_cnt_race_day'),
        ('wc.census_cnt_combo'), ('wc.census_cnt_guild'), ('wc.serve_pop_game'),
        ('marketlens_import.pop_samples'), ('marketlens_import.datasets'),
        ('marketlens_import.character_inspects'), ('marketlens_import.items')
    ) x(tbl) LOOP
        IF to_regclass(r.tbl) IS NULL THEN CONTINUE; END IF;
        EXECUTE format('DROP TRIGGER IF EXISTS serve_fresh_ins ON %s', r.tbl);
        EXECUTE format('DROP TRIGGER IF EXISTS serve_fresh_del ON %s', r.tbl);
        EXECUTE format('DROP TRIGGER IF EXISTS serve_fresh_upd ON %s', r.tbl);
    END LOOP;

    FOR r IN SELECT * FROM (VALUES
        ('marketlens_import.character_armory_profiles', 'serve_page_fresh'),
        ('marketlens_import.forever_armory_profiles', 'serve_page_fresh'),
        ('marketlens_import.guild_roster_snapshots', 'serve_page_fresh'),
        ('marketlens_import.character_inspects', 'serve_pack_pages,serve_page_fresh'),
        ('marketlens_import.pop_samples', 'serve_page_fresh'),
        ('marketlens_import.datasets', 'serve_page_fresh'),
        ('marketlens_import.items', 'serve_page_fresh'),
        ('wc.census_member_s', 'serve_page_fresh'),
        ('wc.census_latest', 'serve_page_fresh')
    ) x(tbl, jobs) LOOP
        IF to_regclass(r.tbl) IS NULL THEN CONTINUE; END IF;
        EXECUTE format('DROP TRIGGER IF EXISTS job_input_ins ON %s', r.tbl);
        EXECUTE format('DROP TRIGGER IF EXISTS job_input_del ON %s', r.tbl);
        EXECUTE format('DROP TRIGGER IF EXISTS job_input_upd ON %s', r.tbl);
        EXECUTE format('DROP TRIGGER IF EXISTS job_input_trunc ON %s', r.tbl);
        EXECUTE format('CREATE TRIGGER job_input_ins AFTER INSERT ON %s REFERENCING NEW TABLE AS new_rows FOR EACH STATEMENT EXECUTE FUNCTION wc.job_input_changed(%s)',
            r.tbl, (SELECT string_agg(quote_literal(j), ',') FROM unnest(string_to_array(r.jobs, ',')) j));
        EXECUTE format('CREATE TRIGGER job_input_del AFTER DELETE ON %s REFERENCING OLD TABLE AS old_rows FOR EACH STATEMENT EXECUTE FUNCTION wc.job_input_changed(%s)',
            r.tbl, (SELECT string_agg(quote_literal(j), ',') FROM unnest(string_to_array(r.jobs, ',')) j));
        EXECUTE format('CREATE TRIGGER job_input_upd AFTER UPDATE ON %s REFERENCING OLD TABLE AS old_rows NEW TABLE AS new_rows FOR EACH STATEMENT EXECUTE FUNCTION wc.job_input_changed(%s)',
            r.tbl, (SELECT string_agg(quote_literal(j), ',') FROM unnest(string_to_array(r.jobs, ',')) j));
        EXECUTE format('CREATE TRIGGER job_input_trunc AFTER TRUNCATE ON %s FOR EACH STATEMENT EXECUTE FUNCTION wc.job_input_changed(%s)',
            r.tbl, (SELECT string_agg(quote_literal(j), ',') FROM unnest(string_to_array(r.jobs, ',')) j));
    END LOOP;
END $$;

-- One pending event so the restored timer runs once and catches up.
INSERT INTO wc.job_input_event (job, transaction_id) VALUES ('serve_page_fresh', txid_current());

DROP FUNCTION IF EXISTS wc.serve_zone_apply(text, text[], bigint), wc.serve_realm_apply(text, text[]),
    wc.serve_pop_apply(text[]), wc.serve_inspects_apply(text[]), wc.serve_fresh_source_triggers(),
    wc.serve_fresh_source_ins(), wc.serve_fresh_source_del(), wc.serve_fresh_source_upd(),
    wc.serve_fresh_popgame(), wc.serve_fresh_cgame();
DROP TABLE IF EXISTS wc.serve_fresh_change, wc.serve_fresh_state;
UPDATE wc.job SET every = '5 minutes' WHERE name = 'serve_page_fresh';
DELETE FROM wc.schema_migrations WHERE version = 3012;
