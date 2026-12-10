-- 1001 grants default SELECT privileges if marketlens_import already existed.
-- Operational receipt/retry metadata should not inherit public-serving access.
REVOKE ALL ON marketlens_import.ingest_receipts,
    marketlens_import.ingest_acknowledgements,
    marketlens_import.ingest_retry FROM wc_web, wc_worker;
