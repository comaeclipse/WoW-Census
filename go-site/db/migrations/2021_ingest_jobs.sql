-- Jobs are activated by deployment only. Migration never enables API requests.
INSERT INTO wc.job(name,area,owner,every,enabled) VALUES
 ('ingest_submissions','ingest','codex','5 seconds',false),
 ('hourly_armory','ingest','codex','1 hour',false),
 ('daily_auctions','ingest','codex','1 day',false),
 ('daily_professions','ingest','codex','1 day',false),
 ('blizzard_discovery','ingest','codex','1 day',false),
 ('raiderio_discovery','ingest','codex','1 day',false)
ON CONFLICT(name) DO NOTHING;
