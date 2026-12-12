-- Independently deployable before rolling. Set LOCAL default_tablespace to
-- vol_pgdata in the production migration transaction. No source scans here.
CREATE TABLE wc.binding_walk(
 src text PRIMARY KEY, priority int NOT NULL, pos text[], high_key text[],
 scanned bigint NOT NULL DEFAULT 0, done boolean NOT NULL DEFAULT false,
 touched timestamptz);
INSERT INTO wc.binding_walk(src,priority) VALUES
 ('character_inspects',1),('external_verified_characters',2),
 ('forever_armory_profiles',3),('external_who_sightings',4),
 ('external_classicplus_characters',5),('external_tw_characters',6),
 ('character_armory_profiles',7);
CREATE TABLE wc.binding_stat(
 src text NOT NULL, edition text NOT NULL, lane text NOT NULL,
 examined bigint NOT NULL, already_bound bigint NOT NULL, newly_bound bigint NOT NULL,
 ambiguous bigint NOT NULL, unresolved bigint NOT NULL,
 PRIMARY KEY(src,edition,lane));
-- Sparse keyed exceptions. A fresh source write replaces an old disposition.
CREATE TABLE wc.binding_review(
 src text NOT NULL, k text[] NOT NULL, edition text NOT NULL,
 reason text NOT NULL, queued_at timestamptz NOT NULL DEFAULT clock_timestamp(),
 PRIMARY KEY(src,k));
CREATE INDEX binding_wait ON wc.binding_review(queued_at,src) WHERE reason='pending';
CREATE INDEX binding_reason ON wc.binding_review(src,edition,reason);
-- Retain a scoped reversal record. No profile payloads or display names
-- beyond the table's own primary key are copied.
CREATE TABLE wc.binding_applied(
 src text NOT NULL,k text[] NOT NULL,identity_id bigint NOT NULL,
 evidence text NOT NULL, applied_at timestamptz NOT NULL DEFAULT clock_timestamp(),
 PRIMARY KEY(src,k));
CREATE FUNCTION wc.binding_key(t text,r anyelement) RETURNS text[]
LANGUAGE plpgsql IMMUTABLE AS $$
BEGIN
 CASE t
 WHEN 'character_inspects' THEN RETURN ARRAY[r.source_game,r.guid,r.captured_at::text];
 WHEN 'character_armory_profiles' THEN RETURN ARRAY[r.source_game,r.region,r.character_id::text];
 WHEN 'forever_armory_profiles' THEN RETURN ARRAY[r.region,r.character_id::text];
 WHEN 'external_verified_characters' THEN RETURN ARRAY[r.region,r.name];
 WHEN 'external_classicplus_characters' THEN RETURN ARRAY[r.source_sha256,r.name];
 WHEN 'external_who_sightings' THEN RETURN ARRAY[r.scope_id,r.batch_id,r.name];
 WHEN 'external_tw_characters' THEN RETURN ARRAY[r.region,r.slug];
 ELSE RAISE EXCEPTION 'unknown binding source %',t;
 END CASE;
END $$;
CREATE FUNCTION wc.binding_changed() RETURNS trigger LANGUAGE plpgsql
 SECURITY DEFINER SET search_path=pg_catalog,wc AS $$
DECLARE k text[]; ed text;
BEGIN
 IF TG_OP<>'DELETE' THEN k:=wc.binding_key(TG_TABLE_NAME,NEW); END IF;
 IF TG_OP<>'INSERT' AND OLD.identity_id IS NULL THEN
  IF TG_OP='DELETE' OR NEW.identity_id IS NOT NULL OR wc.binding_key(TG_TABLE_NAME,OLD)<>k THEN
   DELETE FROM wc.binding_review q WHERE q.src=TG_TABLE_NAME AND q.k=wc.binding_key(TG_TABLE_NAME,OLD);
  END IF;
 END IF;
 IF TG_OP<>'DELETE' AND NEW.identity_id IS NULL THEN
  ed:=CASE WHEN TG_TABLE_NAME IN ('character_inspects','character_armory_profiles') THEN k[1] ELSE 'forever' END;
  INSERT INTO wc.binding_review AS q(src,k,edition,reason) VALUES(TG_TABLE_NAME,k,ed,'pending')
   ON CONFLICT ON CONSTRAINT binding_review_pkey DO UPDATE SET reason='pending',queued_at=excluded.queued_at WHERE q.reason<>'pending';
 END IF;
 RETURN NULL;
END $$;
REVOKE ALL ON FUNCTION wc.binding_changed() FROM PUBLIC;
DO $$ DECLARE t text; BEGIN
 FOR t IN SELECT src FROM wc.binding_walk ORDER BY src LOOP
  EXECUTE format('CREATE TRIGGER binding_insert AFTER INSERT ON marketlens_import.%I FOR EACH ROW
    WHEN (NEW.identity_id IS NULL) EXECUTE FUNCTION wc.binding_changed()',t);
  EXECUTE format('CREATE TRIGGER binding_update AFTER UPDATE ON marketlens_import.%I FOR EACH ROW
    WHEN (NEW.identity_id IS NULL OR OLD.identity_id IS NULL) EXECUTE FUNCTION wc.binding_changed()',t);
  EXECUTE format('CREATE TRIGGER binding_delete AFTER DELETE ON marketlens_import.%I FOR EACH ROW
    WHEN (OLD.identity_id IS NULL) EXECUTE FUNCTION wc.binding_changed()',t);
 END LOOP;
END $$;
CREATE VIEW wc.binding_coverage AS
 SELECT w.src,w.scanned,w.done,w.touched,
  CASE WHEN NOT w.done THEN 'unscanned'
       WHEN EXISTS(SELECT FROM wc.binding_review r WHERE r.src=w.src) THEN 'incomplete'
       ELSE 'awaiting validation' END AS coverage
 FROM wc.binding_walk w;
GRANT SELECT,INSERT,UPDATE,DELETE ON wc.binding_review,wc.binding_walk,wc.binding_stat,wc.binding_applied TO wc_maint;
GRANT SELECT ON wc.binding_coverage TO wc_worker,wc_maint;
