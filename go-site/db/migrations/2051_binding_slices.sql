-- One-off inventory, never populated by a periodic scan. Every active slice
-- freezes both its upper PK and UTC interval. Only plan scopes with work.
CREATE TABLE wc.binding_slice (
 src text NOT NULL REFERENCES wc.binding_walk, edition text NOT NULL,
 asof date NOT NULL, total bigint NOT NULL, initial_bound bigint NOT NULL,
 need7 bigint NOT NULL, need30 bigint NOT NULL, need60 bigint NOT NULL,
 enabled boolean NOT NULL DEFAULT false, done boolean NOT NULL DEFAULT false,
 pos text[], high_key text[], examined bigint NOT NULL DEFAULT 0,
 bound bigint NOT NULL DEFAULT 0, ambiguous bigint NOT NULL DEFAULT 0,
 unresolved bigint NOT NULL DEFAULT 0, touched timestamptz,
 PRIMARY KEY(src,edition),
 CHECK (0<=need7 AND need7<=need30 AND need30<=need60 AND need60<=total-initial_bound),
 CHECK (examined=bound+ambiguous+unresolved)
);
-- Count actually inserted rows, including those initially lacking a binding.
-- One key per writer transaction/source/edition. No shared hot counter.
CREATE TABLE wc.binding_arrival (
 arrived timestamptz NOT NULL DEFAULT statement_timestamp(),
 src text NOT NULL,edition text NOT NULL,writer xid8 NOT NULL DEFAULT pg_current_xact_id(),
 inserted bigint NOT NULL, unbound bigint NOT NULL,
 PRIMARY KEY(writer,src,edition)
);
CREATE INDEX binding_arrival_time ON wc.binding_arrival(arrived);
CREATE FUNCTION wc.binding_arrivals() RETURNS trigger LANGUAGE plpgsql
 SECURITY DEFINER SET search_path=pg_catalog,wc AS $$
BEGIN
 IF TG_TABLE_NAME IN ('character_armory_profiles','character_inspects') THEN
  INSERT INTO wc.binding_arrival AS a(src,edition,inserted,unbound)
  SELECT TG_TABLE_NAME,source_game,count(*),count(*)-count(identity_id)
  FROM incoming GROUP BY source_game
  ON CONFLICT(writer,src,edition) DO UPDATE SET inserted=a.inserted+excluded.inserted,unbound=a.unbound+excluded.unbound;
 ELSE
  INSERT INTO wc.binding_arrival AS a(src,edition,inserted,unbound)
  SELECT TG_TABLE_NAME,'forever',count(*),count(*)-count(identity_id)
  FROM incoming HAVING count(*)>0
  ON CONFLICT(writer,src,edition) DO UPDATE SET inserted=a.inserted+excluded.inserted,unbound=a.unbound+excluded.unbound;
 END IF;
 RETURN NULL;
END $$;
REVOKE ALL ON FUNCTION wc.binding_arrivals() FROM PUBLIC;
DO $$ DECLARE t text; BEGIN
 FOR t IN SELECT src FROM wc.binding_walk ORDER BY src LOOP
  EXECUTE format('CREATE TRIGGER binding_arrivals AFTER INSERT ON marketlens_import.%I
   REFERENCING NEW TABLE AS incoming FOR EACH STATEMENT EXECUTE FUNCTION wc.binding_arrivals()',t);
 END LOOP;
END $$;
GRANT SELECT,UPDATE ON wc.binding_slice TO wc_maint;
GRANT SELECT ON wc.binding_arrival,wc.binding_slice TO wc_worker,wc_maint;
