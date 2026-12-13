-- Per-class denominators for the same applied equipment set as serve_item_wear.
-- Each worker replaces a character's entire set in one transaction. A person
-- contributes once regardless of slot count. No source inventory reads.
DO $$ BEGIN
 IF pg_relation_size('wc.serve_item_applied')>16777216 AND NOT EXISTS(
  SELECT FROM pg_index WHERE indexrelid=to_regclass('wc.serve_item_by_item') AND indisvalid AND indisready)
 THEN RAISE EXCEPTION 'prebuild serve_item_by_item concurrently'; END IF;
END $$;
CREATE INDEX IF NOT EXISTS serve_item_by_item ON wc.serve_item_applied(edition,item_id,identity) INCLUDE(slot);
CREATE TABLE wc.item_pool_member(
 edition text NOT NULL,identity text NOT NULL,class_file text NOT NULL,faction text NOT NULL,
 PRIMARY KEY(edition,identity));
CREATE TABLE wc.item_pool_count(
 edition text NOT NULL,class_file text NOT NULL,faction text NOT NULL,shard int NOT NULL,n int NOT NULL,
 PRIMARY KEY(edition,class_file,faction,shard));
CREATE TABLE wc.item_pool_cursor(id boolean PRIMARY KEY DEFAULT true CHECK(id),
 ed text NOT NULL DEFAULT '',ident text NOT NULL DEFAULT '',done boolean NOT NULL DEFAULT false);
INSERT INTO wc.item_pool_cursor DEFAULT VALUES;
CREATE FUNCTION wc.item_pool_count_delta() RETURNS trigger LANGUAGE plpgsql SECURITY DEFINER
 SET search_path=pg_catalog,wc AS $$
BEGIN
 -- Independent partial sums per backend, including negative deltas.
 -- Concurrent batches can share items and classes before acquiring their
 -- next identity locks. They must never lock one another's counters.
 IF TG_OP='INSERT' THEN
  INSERT INTO wc.item_pool_count AS p
   SELECT edition,class_file,faction,pg_backend_pid(),count(*)::int FROM added GROUP BY 1,2,3
   ON CONFLICT(edition,class_file,faction,shard) DO UPDATE SET n=p.n+excluded.n;
 ELSE
  INSERT INTO wc.item_pool_count AS p
   SELECT edition,class_file,faction,pg_backend_pid(),-count(*)::int FROM removed GROUP BY 1,2,3
   ON CONFLICT(edition,class_file,faction,shard) DO UPDATE SET n=p.n+excluded.n;
 END IF;
 RETURN NULL;
END $$;
CREATE TRIGGER pool_add AFTER INSERT ON wc.item_pool_member REFERENCING NEW TABLE AS added
 FOR EACH STATEMENT EXECUTE FUNCTION wc.item_pool_count_delta();
CREATE TRIGGER pool_remove AFTER DELETE ON wc.item_pool_member REFERENCING OLD TABLE AS removed
 FOR EACH STATEMENT EXECUTE FUNCTION wc.item_pool_count_delta();

CREATE FUNCTION wc.item_pool_update() RETURNS trigger LANGUAGE plpgsql SECURITY DEFINER
 SET search_path=pg_catalog,wc AS $$
BEGIN
 IF TG_OP='DELETE' THEN
  DELETE FROM wc.item_pool_member p USING (SELECT DISTINCT edition,identity FROM removed) d
   WHERE (p.edition,p.identity)=(d.edition,d.identity)
   AND NOT EXISTS(SELECT FROM wc.serve_item_applied a WHERE (a.edition,a.identity)=(d.edition,d.identity));
 ELSE
  IF NOT EXISTS(SELECT FROM added a WHERE NOT EXISTS(
    SELECT FROM wc.item_pool_member p WHERE (p.edition,p.identity)=(a.edition,a.identity))) THEN RETURN NULL; END IF;
  INSERT INTO wc.item_pool_member SELECT DISTINCT ON(edition,identity) edition,identity,class_file,faction
   FROM added ORDER BY edition,identity,item_id ON CONFLICT DO NOTHING;
 END IF;
 RETURN NULL;
END $$;
CREATE TRIGGER pool_ins AFTER INSERT ON wc.serve_item_applied REFERENCING NEW TABLE AS added
 FOR EACH STATEMENT EXECUTE FUNCTION wc.item_pool_update();
CREATE TRIGGER pool_del AFTER DELETE ON wc.serve_item_applied REFERENCING OLD TABLE AS removed
 FOR EACH STATEMENT EXECUTE FUNCTION wc.item_pool_update();

-- A single bounded, restartable pass over distinct applied keys. Lock the
-- representative item until commit so a concurrent replacement cannot leave
-- a stale person. Never skip a locked key or advance a timed-out page.
CREATE FUNCTION wc.item_pool_seed() RETURNS boolean LANGUAGE plpgsql AS $$
DECLARE c wc.item_pool_cursor; e text; i text;
BEGIN
 SELECT * INTO STRICT c FROM wc.item_pool_cursor FOR UPDATE;
 IF c.done THEN RETURN true; END IF;
 WITH page AS MATERIALIZED (
  SELECT edition,identity,class_file,faction,item_id FROM wc.serve_item_applied
  WHERE (edition,identity)>(c.ed,c.ident) ORDER BY edition,identity,item_id LIMIT 4096 FOR KEY SHARE
 ), put AS (
  INSERT INTO wc.item_pool_member SELECT DISTINCT ON(edition,identity) edition,identity,class_file,faction
   FROM page ORDER BY edition,identity,item_id ON CONFLICT DO NOTHING
 )
 SELECT edition,identity INTO e,i FROM page ORDER BY edition DESC,identity DESC LIMIT 1;
 UPDATE wc.item_pool_cursor SET ed=coalesce(e,ed),ident=coalesce(i,ident),done=e IS NULL;
 RETURN e IS NULL;
END $$;
REVOKE ALL ON FUNCTION wc.item_pool_seed(),wc.item_pool_update(),wc.item_pool_count_delta() FROM PUBLIC;
GRANT SELECT ON wc.item_pool_count,wc.item_pool_cursor TO wc_web,wc_maint;
