CREATE TABLE marketlens_import.ingest_row_scan_state (
 source_game text NOT NULL,bucket text NOT NULL,scanned_at bigint NOT NULL,submission text NOT NULL,
 completed boolean NOT NULL DEFAULT false,PRIMARY KEY(source_game,bucket,scanned_at));
GRANT SELECT,INSERT,UPDATE,DELETE ON marketlens_import.ingest_row_scan_state TO wc_ingest,wc_maint;
GRANT SELECT ON marketlens_import.ingest_row_scan_state TO wc_worker;
