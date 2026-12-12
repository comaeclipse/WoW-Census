-- A resource-guard pause is not a failure, but a prolonged one is an incident.
-- paused_since is set on the first deferral and cleared by the next success.
ALTER TABLE wc.job ADD COLUMN paused_since timestamptz;
-- Free space on the attached tablespace volume, sampled next to free_mb (root).
ALTER TABLE wc.server_health_sample ADD COLUMN vol_free_mb bigint;
CREATE OR REPLACE FUNCTION wc.capture_job_alert() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
 INSERT INTO wc.alert_event(source,entity,summary)
 VALUES('job',NEW.job,CASE WHEN NEW.failures=0
  THEN 'Job paused by resource guards: '||NEW.last_error
  ELSE 'Job failed '||NEW.failures||' consecutive attempts. Inspect wc.job_alert and service logs for details.' END);
 RETURN NULL;
END $$;
