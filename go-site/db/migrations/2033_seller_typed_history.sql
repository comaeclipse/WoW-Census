ALTER TABLE marketlens_import.ingest_seller_history ADD COLUMN items bigint,ADD COLUMN quantity bigint,ADD COLUMN value bigint;
CREATE TABLE marketlens_import.ingest_seller_scan_metadata(
 game text NOT NULL,captured_at bigint NOT NULL,partial boolean NOT NULL,rows bigint NOT NULL,
 pages bigint NOT NULL,scanned_pages bigint NOT NULL,sample_pages bigint NOT NULL,owner_coverage double precision NOT NULL,elapsed double precision NOT NULL,projected_full_seconds double precision NOT NULL,
 PRIMARY KEY(game,captured_at));
GRANT SELECT,INSERT,UPDATE,DELETE ON marketlens_import.ingest_seller_scan_metadata TO wc_ingest,wc_maint;
GRANT SELECT ON marketlens_import.ingest_seller_scan_metadata TO wc_worker,wc_web;
