CREATE FUNCTION wc.capture_ingest_alert() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
 INSERT INTO wc.alert_event(source,entity,summary)
 VALUES('ingestion',NEW.submission_key,'Submission quarantined or repeatedly failing. Original bytes and receipt remain retained; inspect marketlens_import.ingest_alert for details.');
 RETURN NULL;
END $$;
CREATE TRIGGER ingest_alert_delivery AFTER INSERT ON marketlens_import.ingest_alert
 FOR EACH ROW EXECUTE FUNCTION wc.capture_ingest_alert();
