CREATE TABLE marketlens_import.ingest_seller_observations (
 source_game text NOT NULL,game text NOT NULL,owner text NOT NULL,observed_at bigint NOT NULL,
 document jsonb NOT NULL,source_sha256 text NOT NULL,
 PRIMARY KEY(source_game,game,owner,observed_at));
GRANT SELECT,INSERT,UPDATE,DELETE ON marketlens_import.ingest_seller_observations TO wc_ingest,wc_maint;
GRANT SELECT ON marketlens_import.ingest_seller_observations TO wc_worker;

CREATE TABLE IF NOT EXISTS marketlens_import.auction_row_scans (
 source_game text NOT NULL,bucket text NOT NULL,scanned_at bigint NOT NULL,mode text NOT NULL,
 row_count integer NOT NULL,item_count integer NOT NULL,source_sha256 text NOT NULL,
 PRIMARY KEY(source_game,bucket,scanned_at));
CREATE TABLE IF NOT EXISTS marketlens_import.auction_scan_rows (
 source_game text NOT NULL,bucket text NOT NULL,scanned_at bigint NOT NULL,item_id integer NOT NULL,
 stack integer NOT NULL,buyout bigint NOT NULL,time_left smallint NOT NULL,n integer NOT NULL,
 PRIMARY KEY(source_game,bucket,scanned_at,item_id,stack,buyout,time_left));
GRANT SELECT,INSERT,UPDATE,DELETE ON marketlens_import.auction_row_scans,marketlens_import.auction_scan_rows TO wc_ingest,wc_maint;
GRANT SELECT ON marketlens_import.auction_row_scans,marketlens_import.auction_scan_rows TO wc_worker;
