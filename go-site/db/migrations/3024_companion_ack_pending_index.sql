-- Only companion acknowledgements are delivered (companion.DeliverAcknowledgements),
-- and since this release only companion submissions create them. Match the
-- delivery query's predicate exactly so it reads pending companion rows in
-- order, whatever else the table holds.
SET LOCAL lock_timeout = '5s';
CREATE INDEX IF NOT EXISTS ingest_acknowledgements_companion_pending
    ON marketlens_import.ingest_acknowledgements(created_at, submission_key)
    WHERE source = 'companion' AND sent_at IS NULL;
DROP INDEX IF EXISTS marketlens_import.ingest_acknowledgements_pending;
