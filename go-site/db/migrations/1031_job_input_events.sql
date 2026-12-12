-- Interim guard for timer jobs while their entity-level serving formats are
-- replaced. Empty statements and unchanged rows never advance these versions.
CREATE TABLE wc.job_input_event (
 job text NOT NULL,
 transaction_id bigint NOT NULL,
 PRIMARY KEY(job,transaction_id)
);
GRANT SELECT,DELETE ON wc.job_input_event TO wc_worker,wc_maint;
CREATE FUNCTION wc.job_input_changed() RETURNS trigger LANGUAGE plpgsql
 SECURITY DEFINER SET search_path=pg_catalog,wc AS $$
DECLARE job_name text;
BEGIN
 IF TG_OP='TRUNCATE' THEN
  NULL;
 ELSIF TG_OP='INSERT' THEN
  IF NOT EXISTS(SELECT FROM new_rows) THEN RETURN NULL; END IF;
 ELSIF TG_OP='DELETE' THEN
  IF NOT EXISTS(SELECT FROM old_rows) THEN RETURN NULL; END IF;
 ELSE
  IF NOT EXISTS((SELECT * FROM new_rows EXCEPT ALL SELECT * FROM old_rows)
    UNION ALL (SELECT * FROM old_rows EXCEPT ALL SELECT * FROM new_rows)) THEN RETURN NULL; END IF;
 END IF;
 FOREACH job_name IN ARRAY TG_ARGV LOOP
  -- Separate transactions never contend on a global generation row. A delayed
  -- commit remains visible as its own event and cannot fall behind a watermark.
  INSERT INTO wc.job_input_event(job,transaction_id) VALUES(job_name,txid_current())
  ON CONFLICT DO NOTHING;
 END LOOP;
 RETURN NULL;
END $$;
REVOKE ALL ON FUNCTION wc.job_input_changed() FROM PUBLIC;
