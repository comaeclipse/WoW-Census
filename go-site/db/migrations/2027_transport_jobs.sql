-- Deployment enables these only after legacy writers stop and subscription ends.
INSERT INTO wc.job(name,area,owner,every,enabled) VALUES
 ('companion_pull','ingest','codex','1 minute',false),
 ('companion_ack','ingest','codex','1 minute',false),
 ('ingest_prune','ingest','codex','1 day',false)
ON CONFLICT(name) DO NOTHING;
ALTER TABLE marketlens_import.ingest_receipts ADD COLUMN spool_pruned_at timestamptz;
CREATE INDEX ingest_receipts_prune ON marketlens_import.ingest_receipts(imported_at,submission_key) WHERE spool_pruned_at IS NULL;
CREATE FUNCTION marketlens_import.ingest_assert_single_writer() RETURNS void
LANGUAGE plpgsql SECURITY DEFINER SET search_path=pg_catalog AS $$ BEGIN
 IF EXISTS(SELECT 1 FROM pg_subscription WHERE subdbid=(SELECT oid FROM pg_database WHERE datname=current_database()) AND subenabled) THEN
  RAISE EXCEPTION 'native ingest is disabled while this database is a logical subscriber';
 END IF;
END $$;
REVOKE ALL ON FUNCTION marketlens_import.ingest_assert_single_writer() FROM PUBLIC;
GRANT EXECUTE ON FUNCTION marketlens_import.ingest_assert_single_writer() TO wc_ingest,wc_maint;
