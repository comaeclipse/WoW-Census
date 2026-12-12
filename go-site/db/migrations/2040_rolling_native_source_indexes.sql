-- Production: prebuild CONCURRENTLY and verify validity/definition before
-- recording this migration. Never launch blocking large index builds at cutover.
DO $$ DECLARE r record; BEGIN
 FOR r IN SELECT * FROM (VALUES
 ('forever_armory_profiles','rolling_forever_profile_identity'),
 ('external_verified_characters','rolling_verified_identity'),
 ('external_who_sightings','rolling_who_identity'),
 ('ingest_seller_observations','rolling_seller_identity')) x(tbl,idx) LOOP
  IF pg_relation_size(to_regclass('marketlens_import.'||r.tbl))>16*1024*1024 AND NOT EXISTS(
   SELECT 1 FROM pg_index WHERE indexrelid=to_regclass('marketlens_import.'||r.idx) AND indisvalid AND indisready
  ) THEN RAISE EXCEPTION 'Prebuild and verify % CONCURRENTLY under the maintenance/disk budget before migration 2040',r.idx; END IF;
 END LOOP;
END $$;
CREATE INDEX IF NOT EXISTS rolling_forever_profile_identity ON marketlens_import.forever_armory_profiles(identity_id);
CREATE INDEX IF NOT EXISTS rolling_verified_identity ON marketlens_import.external_verified_characters(identity_id);
CREATE INDEX IF NOT EXISTS rolling_who_identity ON marketlens_import.external_who_sightings(identity_id);
CREATE INDEX IF NOT EXISTS rolling_seller_identity ON marketlens_import.ingest_seller_observations(source_game,identity_id);
