-- A remote API crawl cannot hold the scheduler area needed to commit uploads
-- or acknowledge completed files. Receipts retain per-file transaction locks.
ALTER TABLE wc.job DROP CONSTRAINT job_area_check;
ALTER TABLE wc.job ADD CONSTRAINT job_area_check CHECK(area IN
 ('ingest','fetch','transport','census','serving','maintenance'));
UPDATE wc.job SET area='fetch' WHERE name IN
 ('hourly_armory','daily_auctions','daily_professions','blizzard_discovery','raiderio_discovery');
UPDATE wc.job SET area='transport' WHERE name IN
 ('companion_pull','companion_ack','ingest_prune','refresh_ingest_cache');
