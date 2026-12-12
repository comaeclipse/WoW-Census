-- Durable notification snapshots survive resolution/deletion of the incident.
-- Sending is performed outside database transactions by a separately bounded
-- process, so email outages never hold ingestion or scheduler locks.
CREATE TABLE wc.alert_delivery (
 id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
 created_at timestamptz NOT NULL DEFAULT now(),
 payload jsonb NOT NULL,
 attempts integer NOT NULL DEFAULT 0,
 next_at timestamptz NOT NULL DEFAULT now(),
 lease_until timestamptz,
 accepted_at timestamptz,
 provider_id text,
 quarantined_at timestamptz,
 last_error text
);
CREATE INDEX alert_delivery_ready ON wc.alert_delivery(next_at,id)
 WHERE accepted_at IS NULL AND quarantined_at IS NULL;
CREATE INDEX alert_delivery_retention ON wc.alert_delivery(accepted_at,id)
 WHERE accepted_at IS NOT NULL;
CREATE TABLE wc.alert_event (
 id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
 created_at timestamptz NOT NULL DEFAULT now(),
 source text NOT NULL,
 entity text NOT NULL,
 summary text NOT NULL,
 delivery_id bigint REFERENCES wc.alert_delivery(id) ON DELETE CASCADE
);
CREATE INDEX alert_event_pending ON wc.alert_event(id) WHERE delivery_id IS NULL;
CREATE FUNCTION wc.capture_job_alert() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
 INSERT INTO wc.alert_event(source,entity,summary)
 VALUES('job',NEW.job,'Job failed '||NEW.failures||' consecutive attempts. Inspect wc.job_alert and service logs for details.');
 RETURN NULL;
END $$;
CREATE TRIGGER job_alert_delivery AFTER INSERT ON wc.job_alert
 FOR EACH ROW EXECUTE FUNCTION wc.capture_job_alert();
GRANT SELECT,INSERT,UPDATE,DELETE ON wc.alert_event,wc.alert_delivery TO wc_maint;
GRANT INSERT ON wc.alert_event TO wc_worker,wc_ingest;
GRANT USAGE,SELECT ON SEQUENCE wc.alert_event_id_seq TO wc_maint,wc_worker,wc_ingest;
GRANT USAGE,SELECT ON SEQUENCE wc.alert_delivery_id_seq TO wc_maint;
