-- Production: prebuild CONCURRENTLY and verify validity/definition before
-- recording this migration. Never launch blocking large index builds at cutover.
CREATE INDEX IF NOT EXISTS rolling_forever_profile_identity ON marketlens_import.forever_armory_profiles(identity_id);
CREATE INDEX IF NOT EXISTS rolling_verified_identity ON marketlens_import.external_verified_characters(identity_id);
CREATE INDEX IF NOT EXISTS rolling_who_identity ON marketlens_import.external_who_sightings(identity_id);
CREATE INDEX IF NOT EXISTS rolling_seller_identity ON marketlens_import.ingest_seller_observations(source_game,identity_id);
