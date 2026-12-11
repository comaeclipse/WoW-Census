INSERT INTO wc.job(name,area,owner,every,enabled) VALUES('manual_submissions','ingest','codex','5 seconds',false) ON CONFLICT(name) DO NOTHING;
