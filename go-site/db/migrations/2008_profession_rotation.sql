-- Maintain rotation state incrementally, without scanning snapshots for MAX().
ALTER TABLE marketlens_import.ingest_profession_queue ADD COLUMN last_sample_at timestamptz;
CREATE INDEX ingest_profession_sampled_due ON marketlens_import.ingest_profession_queue(due_at,region,character_id) WHERE last_sample_at IS NOT NULL;
CREATE INDEX ingest_profession_new_due ON marketlens_import.ingest_profession_queue(due_at,region,character_id) WHERE last_sample_at IS NULL;
