-- Permanent source errors retain their original spool bytes and are never acked.
ALTER TABLE marketlens_import.ingest_retry ADD COLUMN quarantined_at timestamptz;
CREATE TABLE marketlens_import.ingest_alert (
 submission_key text PRIMARY KEY REFERENCES marketlens_import.ingest_retry ON DELETE CASCADE,
 raised_at timestamptz NOT NULL DEFAULT now(),
 reason text NOT NULL
);
GRANT SELECT,INSERT,UPDATE,DELETE ON marketlens_import.ingest_alert TO wc_ingest,wc_maint;
