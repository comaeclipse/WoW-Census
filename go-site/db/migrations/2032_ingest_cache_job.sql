INSERT INTO wc.job(name,area,owner,every,enabled) VALUES('refresh_ingest_cache','ingest','codex','30 seconds',false) ON CONFLICT(name) DO NOTHING;
CREATE INDEX IF NOT EXISTS ingest_armory_cache_due ON marketlens_import.hourly_armory_cache(queued_at,path);
