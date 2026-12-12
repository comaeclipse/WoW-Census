-- Before production application, build this index CONCURRENTLY in the
-- controlled maintenance procedure and verify its exact definition/validity.
-- IF NOT EXISTS makes the subsequently recorded migration inexpensive.
DO $$ BEGIN
 IF pg_relation_size('marketlens_import.character_location_observations')>16*1024*1024 AND NOT EXISTS(
  SELECT 1 FROM pg_index WHERE indexrelid=to_regclass('marketlens_import.rolling_location_identity_day') AND indisvalid AND indisready
 ) THEN RAISE EXCEPTION 'Prebuild and verify rolling_location_identity_day CONCURRENTLY under the maintenance/disk budget before migration 2039'; END IF;
END $$;
CREATE INDEX IF NOT EXISTS rolling_location_identity_day
 ON marketlens_import.character_location_observations(game,source_game,character_key,observed_at);
