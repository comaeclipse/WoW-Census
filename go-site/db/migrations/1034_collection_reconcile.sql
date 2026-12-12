-- Separate true collection-definition reconciliation from character changes.
ALTER TABLE wc.census_collection_cursor
 ADD COLUMN phase text NOT NULL DEFAULT 'legacy' CHECK(phase IN ('legacy','native','applied')),
 ADD COLUMN after_key text,
 ADD COLUMN definition jsonb,
 ADD COLUMN started_at timestamptz NOT NULL DEFAULT now();
-- Old ID cursors cannot be translated into source-key cursors. Restart their
-- bounded, state-based walks once; completed identity contributions are no-ops.
UPDATE wc.census_collection_cursor SET after=0;
CREATE TABLE wc.census_collection_applied (
 edition text NOT NULL,game text NOT NULL,definition jsonb NOT NULL,
 applied_at timestamptz NOT NULL DEFAULT now(),PRIMARY KEY(edition,game)
);
INSERT INTO wc.feed_consumer(name,owner,kinds,enabled)
 SELECT 'census_collections','codex','{collection}',enabled FROM wc.feed_consumer WHERE name='census';
UPDATE wc.feed_consumer SET kinds=array_remove(kinds,'collection') WHERE name='census';
INSERT INTO wc.feed_pending(consumer,kind,edition,key,version,changed_at)
 SELECT 'census_collections',kind,edition,key,version,changed_at FROM wc.feed_pending
 WHERE consumer='census' AND kind='collection';
DELETE FROM wc.feed_pending WHERE consumer='census' AND kind='collection';
GRANT SELECT ON wc.census_collection_applied TO wc_web,wc_ingest;
GRANT SELECT,INSERT,UPDATE,DELETE ON wc.census_collection_applied TO wc_worker,wc_maint;

CREATE FUNCTION wc.collection_alias_changed() RETURNS trigger LANGUAGE plpgsql
 SECURITY DEFINER SET search_path=pg_catalog,wc AS $$
DECLARE games text[];g text;ed text;
BEGIN
 IF TG_OP='UPDATE' AND OLD IS NOT DISTINCT FROM NEW THEN RETURN NULL; END IF;
 IF TG_OP<>'INSERT' THEN games:=array_append(games,OLD.old_game); END IF;
 IF TG_OP<>'DELETE' THEN games:=array_append(games,NEW.old_game); END IF;
 FOR g IN SELECT DISTINCT unnest(games) LOOP
  FOR ed IN
   SELECT source_game FROM marketlens_import.datasets WHERE game=g
   UNION SELECT source_game FROM marketlens_import.census_collection_realms WHERE game=g
   UNION SELECT edition FROM wc.census_collection_applied WHERE game=g
   UNION SELECT edition FROM wc.census_collection_cursor WHERE game=g
  LOOP PERFORM wc.feed_emit('collection',ed,ARRAY[g]); END LOOP;
 END LOOP;
 RETURN NULL;
END $$;
CREATE TRIGGER collection_alias_changed AFTER INSERT OR UPDATE OR DELETE ON wc.collection_alias
 FOR EACH ROW EXECUTE FUNCTION wc.collection_alias_changed();

CREATE FUNCTION wc.collection_realm_changed() RETURNS trigger LANGUAGE plpgsql
 SECURITY DEFINER SET search_path=pg_catalog,wc AS $$
BEGIN
 IF TG_OP='UPDATE' AND OLD IS NOT DISTINCT FROM NEW THEN RETURN NULL; END IF;
 IF TG_OP<>'INSERT' THEN PERFORM wc.feed_emit('collection',OLD.source_game,ARRAY[OLD.game]); END IF;
 IF TG_OP<>'DELETE' THEN PERFORM wc.feed_emit('collection',NEW.source_game,ARRAY[NEW.game]); END IF;
 RETURN NULL;
END $$;
CREATE FUNCTION wc.install_collection_scope_feed() RETURNS void LANGUAGE plpgsql AS $$
BEGIN
 IF to_regclass('marketlens_import.census_collection_realms') IS NOT NULL AND NOT EXISTS(
  SELECT 1 FROM pg_trigger WHERE tgrelid=to_regclass('marketlens_import.census_collection_realms') AND tgname='wc_collection_scope'
 ) THEN
  EXECUTE 'CREATE TRIGGER wc_collection_scope AFTER INSERT OR UPDATE OR DELETE ON marketlens_import.census_collection_realms FOR EACH ROW EXECUTE FUNCTION wc.collection_realm_changed()';
 END IF;
END $$;
SELECT wc.install_collection_scope_feed();
REVOKE ALL ON FUNCTION wc.collection_alias_changed(),wc.collection_realm_changed(),wc.install_collection_scope_feed() FROM PUBLIC;
