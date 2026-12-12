ALTER TABLE wc.job ADD COLUMN consecutive_failures integer NOT NULL DEFAULT 0;
CREATE TABLE wc.job_alert (
 job text PRIMARY KEY REFERENCES wc.job(name),
 raised_at timestamptz NOT NULL DEFAULT now(),
 last_error text NOT NULL,
 failures integer NOT NULL
);
GRANT SELECT,INSERT,UPDATE,DELETE ON wc.job_alert TO wc_worker,wc_ingest,wc_maint;
