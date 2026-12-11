-- Version chunk positions when a preparer's transaction layout changes.
ALTER TABLE marketlens_import.ingest_chunks ADD COLUMN plan_version integer NOT NULL DEFAULT 1;
ALTER TABLE marketlens_import.ingest_chunks DROP CONSTRAINT ingest_chunks_pkey;
ALTER TABLE marketlens_import.ingest_chunks ADD PRIMARY KEY(submission_key,plan_version,chunk_index);
CREATE TABLE marketlens_import.ingest_prepared_plan (
 submission_key text PRIMARY KEY,
 content_sha256 text NOT NULL,
 buckets jsonb NOT NULL,
 prepared_at timestamptz NOT NULL DEFAULT now()
);
GRANT SELECT,INSERT,DELETE ON marketlens_import.ingest_prepared_plan TO wc_ingest,wc_maint;
