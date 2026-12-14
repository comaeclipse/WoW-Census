-- Admission has two commits. Start capturing one untouched edition, then
-- drain old snapshots before admitting its private bootstrap. Never move
-- the common high water, disable existing capture or replay a prior range.
CREATE OR REPLACE FUNCTION wc.guard_capture_editions() RETURNS trigger LANGUAGE plpgsql
 SET search_path=pg_catalog,wc AS $$
DECLARE ed text; n int; fence xid;
BEGIN
 IF TG_TABLE_NAME='rolling_bootstrap' THEN
  IF OLD.capture_editions IS NOT DISTINCT FROM NEW.capture_editions OR
    (OLD.through_identity IS NULL AND NOT EXISTS(SELECT FROM wc.feed_consumer WHERE name='rolling_activity' AND enabled))
  THEN RETURN NEW; END IF;
  n:=cardinality(OLD.capture_editions);
  ed:=NEW.capture_editions[n+1];
  IF current_setting('is_superuser')<>'on' OR ed IS NULL OR ed=ANY(OLD.capture_editions)
    OR NEW.capture_editions IS DISTINCT FROM array_append(OLD.capture_editions,ed)
    OR OLD.through_identity IS NULL OR NEW.through_identity IS DISTINCT FROM OLD.through_identity
    OR OLD.done OR OLD.after_identity<>0 OR NEW.done OR NEW.after_identity<>0
    OR NOT EXISTS(SELECT FROM wc.feed_consumer WHERE name='rolling_activity' AND enabled)
    OR EXISTS(SELECT FROM wc.rolling_edition_bootstrap WHERE NOT done OR edition=ed)
    OR EXISTS(SELECT FROM wc.rolling_release WHERE edition=ed)
    OR EXISTS(SELECT FROM wc.rolling_gap WHERE edition IN ('*',ed))
    OR EXISTS(SELECT FROM wc.binding_slice WHERE edition=ed AND need60>0 AND NOT done)
    OR EXISTS(SELECT FROM wc.binding_review WHERE edition=ed AND reason='pending')
    OR NOT EXISTS(SELECT FROM wc.character_identity WHERE edition=ed)
    OR EXISTS(SELECT FROM wc.character_identity WHERE edition=ed AND id>OLD.through_identity)
  THEN RAISE EXCEPTION 'capture scope frozen'; END IF;
 ELSIF NOT wc.rolling_accepts(NEW.edition) THEN
  RAISE EXCEPTION 'edition outside frozen capture';
 ELSE
  SELECT xmin INTO fence FROM wc.rolling_bootstrap WHERE id AND capture_editions IS NOT NULL AND through_identity IS NOT NULL;
  IF FOUND THEN
   -- A writer might have committed with a snapshot preceding activation.
   -- All pre-cutoff keys will be read by the new private walk. Reject a
   -- later key rather than assuming it was captured.
   IF current_setting('is_superuser')<>'on' OR fence=pg_current_xact_id()::xid
    OR EXISTS(SELECT FROM pg_stat_activity WHERE datname=current_database() AND pid<>pg_backend_pid()
              AND backend_xmin IS NOT NULL AND age(backend_xmin)>=age(fence))
    OR EXISTS(SELECT FROM pg_prepared_xacts WHERE database=current_database())
    OR EXISTS(SELECT FROM wc.character_identity i,wc.rolling_bootstrap b
              WHERE b.id AND i.edition=NEW.edition AND i.id>b.through_identity)
   THEN RAISE EXCEPTION 'old snapshot or post-cutoff keys require review'; END IF;
  END IF;
 END IF;
 RETURN NEW;
END $$;
