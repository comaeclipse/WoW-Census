-- Owner: Codex. Operational import receipts, not derived/public data.
CREATE SCHEMA IF NOT EXISTS marketlens_import;
CREATE TABLE marketlens_import.ingest_receipts (
    submission_key text PRIMARY KEY,
    source text NOT NULL,
    source_receipt_id text NOT NULL,
    source_game text NOT NULL,
    adapter text NOT NULL,
    content_sha256 text NOT NULL,
    rows_changed bigint NOT NULL CHECK (rows_changed >= 0),
    imported_at timestamptz NOT NULL DEFAULT now(),
    UNIQUE (source, source_receipt_id)
);
-- Remote acknowledgements are an outbox, populated only when imports commit.
-- An external sender must use the original source receipt id and confirm success
-- before recording sent_at. Staging acceptance never creates one of these rows.
CREATE TABLE marketlens_import.ingest_acknowledgements (
    submission_key text PRIMARY KEY REFERENCES marketlens_import.ingest_receipts,
    source text NOT NULL,
    source_receipt_id text NOT NULL,
    created_at timestamptz NOT NULL DEFAULT now(),
    sent_at timestamptz
);
CREATE INDEX ingest_acknowledgements_pending
    ON marketlens_import.ingest_acknowledgements(created_at, submission_key) WHERE sent_at IS NULL;
CREATE TABLE marketlens_import.ingest_retry (
    submission_key text PRIMARY KEY,
    attempts integer NOT NULL DEFAULT 1,
    last_error text NOT NULL,
    not_before timestamptz NOT NULL,
    updated_at timestamptz NOT NULL DEFAULT now()
);
-- 1001 runs before this schema exists on a fresh database. Explicit grants are
-- necessary here; operational payload/receipt metadata is not public web data.
GRANT USAGE ON SCHEMA marketlens_import TO wc_ingest, wc_maint, wc_worker, wc_web;
GRANT SELECT, INSERT, UPDATE, DELETE ON
    marketlens_import.ingest_receipts,
    marketlens_import.ingest_acknowledgements,
    marketlens_import.ingest_retry TO wc_ingest, wc_maint;
