CREATE TABLE marketlens_import.ingest_queue_seed(
 lane text PRIMARY KEY,source_game text NOT NULL DEFAULT '',region text NOT NULL DEFAULT '',character_id bigint NOT NULL DEFAULT 0,done boolean NOT NULL DEFAULT false);
INSERT INTO marketlens_import.ingest_queue_seed(lane) VALUES('standard'),('forever');
GRANT SELECT,INSERT,UPDATE ON marketlens_import.ingest_queue_seed TO wc_ingest,wc_maint;
INSERT INTO wc.job(name,area,owner,every,enabled) VALUES('seed_ingest_queues','ingest','codex','1 minute',false) ON CONFLICT(name) DO NOTHING;
