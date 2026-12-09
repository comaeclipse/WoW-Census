-- Run once as the schema owner, separately from collection/import transactions.
CREATE TABLE IF NOT EXISTS marketlens_import.character_pull_receipts (
  sha256 text PRIMARY KEY CHECK (length(sha256)=64),
  source_game text NOT NULL,
  region text NOT NULL,
  fetched_at timestamptz NOT NULL,
  character_id bigint,
  provenance jsonb NOT NULL DEFAULT '[]'::jsonb,
  received_at timestamptz NOT NULL DEFAULT clock_timestamp()
);
ALTER TABLE marketlens_import.character_pull_receipts OWNER TO wowcensus;
ALTER TABLE marketlens_import.character_pull_receipts ADD COLUMN IF NOT EXISTS character_id bigint;
CREATE INDEX IF NOT EXISTS character_pull_receipts_received ON marketlens_import.character_pull_receipts(received_at);
