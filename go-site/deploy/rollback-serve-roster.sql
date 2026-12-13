-- Exact inverse of migration 3014 + retire-serve-roster.sql.
DO $$
DECLARE r record;
BEGIN
    FOR r IN SELECT * FROM (VALUES
        ('marketlens_import.blizzard_guild_rosters'),
        ('marketlens_import.character_armory_profiles'),
        ('marketlens_import.forever_armory_profiles')
    ) x(tbl) LOOP
        CONTINUE WHEN to_regclass(r.tbl) IS NULL;
        EXECUTE format('DROP TRIGGER IF EXISTS serve_roster_ins ON %s', r.tbl);
        EXECUTE format('DROP TRIGGER IF EXISTS serve_roster_del ON %s', r.tbl);
        EXECUTE format('DROP TRIGGER IF EXISTS serve_roster_upd ON %s', r.tbl);
    END LOOP;
END $$;

DROP FUNCTION IF EXISTS wc.serve_roster_log_ins(), wc.serve_roster_log_del(), wc.serve_roster_log_upd();
DROP VIEW IF EXISTS wc.serve_roster_read,wc.serve_profile_read,wc.serve_meta_read;
DROP TABLE IF EXISTS wc.serve_roster_next,wc.serve_profile_next,wc.serve_meta_next;
DROP TABLE IF EXISTS wc.serve_roster_change, wc.serve_roster_profile_change,
    wc.serve_roster_profile_applied, wc.serve_roster_bootstrap, wc.serve_roster_bootstrap_cursor;

DELETE FROM wc.job WHERE name = 'serve_roster_fold';
UPDATE wc.job SET enabled = true WHERE name = 'serve_guild_roster_active';
DELETE FROM wc.schema_migrations WHERE version = 3014;
