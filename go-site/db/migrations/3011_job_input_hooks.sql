INSERT INTO wc.job_input_event(job,transaction_id)
 SELECT job,txid_current() FROM unnest(ARRAY['census_seen_windows','census_realm_windows','serve_pack_pages','serve_page_fresh']) job;
DO $$
DECLARE r record; tbl text; args text;
BEGIN
 FOR r IN SELECT * FROM (VALUES
 ('wc.census_seen','census_seen_windows'),
 ('wc.census_seen_first','census_seen_windows'),
 ('wc.census_seen_daily','census_seen_windows'),
 ('wc.census_realm_member_s','census_realm_windows'),
 ('wc.census_game_latest','census_realm_windows'),
 ('wc_serve.profile_seen','serve_pack_pages'),
 ('wc.serve_item_applied','serve_pack_pages'),
 ('marketlens_import.character_armory_builds','serve_pack_pages'),
 ('marketlens_import.forever_armory_talents','serve_pack_pages'),
 ('marketlens_import.character_armory_profiles','serve_page_fresh'),
 ('marketlens_import.forever_armory_profiles','serve_page_fresh'),
 ('marketlens_import.guild_roster_snapshots','serve_page_fresh'),
 ('marketlens_import.character_inspects','serve_pack_pages,serve_page_fresh'),
 ('marketlens_import.pop_samples','serve_page_fresh'),
 ('marketlens_import.datasets','serve_page_fresh'),
 ('marketlens_import.items','serve_page_fresh'),
 ('wc.census_member_s','serve_page_fresh'),
 ('wc.census_latest','serve_page_fresh')
 ) x(tbl,jobs) LOOP
  IF to_regclass(r.tbl) IS NULL THEN CONTINUE; END IF;
  SELECT string_agg(quote_literal(j),',') INTO args FROM unnest(string_to_array(r.jobs,',')) j;
  EXECUTE format('CREATE TRIGGER job_input_ins AFTER INSERT ON %s REFERENCING NEW TABLE AS new_rows FOR EACH STATEMENT EXECUTE FUNCTION wc.job_input_changed(%s)',r.tbl,args);
  EXECUTE format('CREATE TRIGGER job_input_del AFTER DELETE ON %s REFERENCING OLD TABLE AS old_rows FOR EACH STATEMENT EXECUTE FUNCTION wc.job_input_changed(%s)',r.tbl,args);
  EXECUTE format('CREATE TRIGGER job_input_upd AFTER UPDATE ON %s REFERENCING OLD TABLE AS old_rows NEW TABLE AS new_rows FOR EACH STATEMENT EXECUTE FUNCTION wc.job_input_changed(%s)',r.tbl,args);
  EXECUTE format('CREATE TRIGGER job_input_trunc AFTER TRUNCATE ON %s FOR EACH STATEMENT EXECUTE FUNCTION wc.job_input_changed(%s)',r.tbl,args);
 END LOOP;
END $$;
