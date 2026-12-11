CREATE TABLE IF NOT EXISTS marketlens_import.history(
 game text NOT NULL,id bigint NOT NULL,ts bigint NOT NULL,mv bigint,asp bigint,sr double precision,spd double precision,q bigint,PRIMARY KEY(game,id,ts));
CREATE TABLE marketlens_import.ingest_history_watermarks(
 game text NOT NULL,id bigint NOT NULL,day bigint NOT NULL,captured_at bigint NOT NULL,PRIMARY KEY(game,id,day));
CREATE TABLE IF NOT EXISTS marketlens_import.sellers(
 game text NOT NULL,owner text NOT NULL,slug text NOT NULL,first_seen bigint,last_seen bigint,seen_count bigint,items bigint,qty bigint,value bigint,hist text,PRIMARY KEY(game,owner));
CREATE TABLE IF NOT EXISTS marketlens_import.seller_listings(
 game text NOT NULL,owner text NOT NULL,id bigint NOT NULL,q bigint,l bigint,last_seen bigint,PRIMARY KEY(game,owner,id));
GRANT SELECT,INSERT,UPDATE,DELETE ON marketlens_import.history,marketlens_import.ingest_history_watermarks,marketlens_import.sellers,marketlens_import.seller_listings TO wc_ingest,wc_maint;
GRANT SELECT ON marketlens_import.history,marketlens_import.ingest_history_watermarks,marketlens_import.sellers,marketlens_import.seller_listings TO wc_worker,wc_web;
