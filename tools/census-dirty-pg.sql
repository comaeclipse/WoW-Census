-- Change tracking for the incremental census build (laragon-php/build-census-cache.php).
--
-- Every write to the tables the census tables are built from records the character it
-- touched in census_dirty, from statement triggers on the tables themselves, so every
-- writer is covered: SavedVariables imports, ClassicPlus / Forever Pulse merges,
-- reconcile_armory_characters, reconcile_forever_characters, repairs, cleanups.
--
--   characters, character_location_observations, character_observations
--       inserted, updated (both old and new keys) and deleted rows
--   population_sweeps, population_sweep_queries
--       every observation of the sweep (labels and filters decide census_sightings)
--   TRUNCATE of any of them, or a mark the build cannot narrow down
--       game '*': the next build is a full rebuild
--
-- The census build reads census_dirty in its REPEATABLE READ snapshot and deletes the rows
-- it saw: a write committed after the snapshot is neither in the tables it read nor in the
-- rows it deleted, so the next build picks it up.
--
-- Installed under the marketlens-import lock, so no import or reconcile is half written
-- when the triggers appear (CREATE TRIGGER also waits for open writers of each table).
--
--   sudo -u postgres psql -d marketlens -v ON_ERROR_STOP=1 -f tools/census-dirty-pg.sql
SET search_path = marketlens_import;
SET lock_timeout = '5min';
BEGIN;
SELECT pg_advisory_xact_lock(hashtext('marketlens-import'));

CREATE TABLE IF NOT EXISTS census_dirty (
  id bigserial PRIMARY KEY,
  game text NOT NULL,
  source_game text NOT NULL,
  character_key text NOT NULL
);
ALTER TABLE census_dirty OWNER TO wowcensus;
-- Older duplicates are dropped every 10 minutes by laragon-php/wowcensus-census-dirty-compact, which also
-- rewrites the table once its dead tuples (each build's DELETE) pass 256 MB. Vacuum it as soon as dead rows pile up.
ALTER TABLE census_dirty SET (autovacuum_vacuum_scale_factor = 0, autovacuum_vacuum_threshold = 200000);
CREATE INDEX IF NOT EXISTS census_dirty_key ON census_dirty (game, source_game, character_key, id);
ALTER SEQUENCE census_dirty_id_seq OWNER TO wowcensus;

CREATE OR REPLACE FUNCTION census_dirty_new() RETURNS trigger LANGUAGE plpgsql SECURITY DEFINER
SET search_path = marketlens_import AS $$
BEGIN
  INSERT INTO census_dirty (game, source_game, character_key)
  SELECT DISTINCT game, source_game, character_key FROM new_rows;
  RETURN NULL;
END $$;

CREATE OR REPLACE FUNCTION census_dirty_old() RETURNS trigger LANGUAGE plpgsql SECURITY DEFINER
SET search_path = marketlens_import AS $$
BEGIN
  INSERT INTO census_dirty (game, source_game, character_key)
  SELECT DISTINCT game, source_game, character_key FROM old_rows;
  RETURN NULL;
END $$;

CREATE OR REPLACE FUNCTION census_dirty_both() RETURNS trigger LANGUAGE plpgsql SECURITY DEFINER
SET search_path = marketlens_import AS $$
BEGIN
  INSERT INTO census_dirty (game, source_game, character_key)
  SELECT game, source_game, character_key FROM new_rows
  UNION SELECT game, source_game, character_key FROM old_rows;
  RETURN NULL;
END $$;

CREATE OR REPLACE FUNCTION census_dirty_all() RETURNS trigger LANGUAGE plpgsql SECURITY DEFINER
SET search_path = marketlens_import AS $$
BEGIN
  INSERT INTO census_dirty (game, source_game, character_key) VALUES ('*', '*', TG_TABLE_NAME);
  RETURN NULL;
END $$;

-- A sweep's label or a query's filter decides which of its observations are census sightings.
CREATE OR REPLACE FUNCTION census_dirty_sweep_new() RETURNS trigger LANGUAGE plpgsql SECURITY DEFINER
SET search_path = marketlens_import AS $$
BEGIN
  INSERT INTO census_dirty (game, source_game, character_key)
  SELECT DISTINCT o.game, o.source_game, o.character_key
  FROM (SELECT DISTINCT game, source_game, sweep_id FROM new_rows) s
  JOIN character_location_observations o USING (game, source_game, sweep_id);
  RETURN NULL;
END $$;

CREATE OR REPLACE FUNCTION census_dirty_sweep_old() RETURNS trigger LANGUAGE plpgsql SECURITY DEFINER
SET search_path = marketlens_import AS $$
BEGIN
  INSERT INTO census_dirty (game, source_game, character_key)
  SELECT DISTINCT o.game, o.source_game, o.character_key
  FROM (SELECT DISTINCT game, source_game, sweep_id FROM old_rows) s
  JOIN character_location_observations o USING (game, source_game, sweep_id);
  RETURN NULL;
END $$;

-- Only sweeps whose row really changed: every import re-upserts each sweep its saves have ever
-- recorded, one statement per sweep, and marking every observation of each unchanged sweep wrote
-- ~158M census_dirty rows in one import and filled the disk (2026-12-08).
CREATE OR REPLACE FUNCTION census_dirty_sweep_both() RETURNS trigger LANGUAGE plpgsql SECURITY DEFINER
SET search_path = marketlens_import AS $$
BEGIN
  INSERT INTO census_dirty (game, source_game, character_key)
  SELECT DISTINCT o.game, o.source_game, o.character_key
  FROM (SELECT DISTINCT game, source_game, sweep_id FROM (
          (SELECT * FROM new_rows EXCEPT SELECT * FROM old_rows)
          UNION ALL (SELECT * FROM old_rows EXCEPT SELECT * FROM new_rows)) c) s
  JOIN character_location_observations o USING (game, source_game, sweep_id);
  RETURN NULL;
END $$;

-- A query's filter decides only its own observations (same query_index). Marking the whole sweep for
-- every query row was quadratic: imports add a sweep's queries one statement at a time (~1,900 for a
-- large sweep), which wrote millions of census_dirty rows a minute (2026-12-08).
CREATE OR REPLACE FUNCTION census_dirty_query_new() RETURNS trigger LANGUAGE plpgsql SECURITY DEFINER
SET search_path = marketlens_import AS $$
BEGIN
  INSERT INTO census_dirty (game, source_game, character_key)
  SELECT DISTINCT o.game, o.source_game, o.character_key
  FROM (SELECT DISTINCT game, source_game, sweep_id, query_index FROM new_rows) q
  JOIN character_location_observations o USING (game, source_game, sweep_id, query_index);
  RETURN NULL;
END $$;

CREATE OR REPLACE FUNCTION census_dirty_query_old() RETURNS trigger LANGUAGE plpgsql SECURITY DEFINER
SET search_path = marketlens_import AS $$
BEGIN
  INSERT INTO census_dirty (game, source_game, character_key)
  SELECT DISTINCT o.game, o.source_game, o.character_key
  FROM (SELECT DISTINCT game, source_game, sweep_id, query_index FROM old_rows) q
  JOIN character_location_observations o USING (game, source_game, sweep_id, query_index);
  RETURN NULL;
END $$;

CREATE OR REPLACE FUNCTION census_dirty_query_both() RETURNS trigger LANGUAGE plpgsql SECURITY DEFINER
SET search_path = marketlens_import AS $$
BEGIN
  INSERT INTO census_dirty (game, source_game, character_key)
  SELECT DISTINCT o.game, o.source_game, o.character_key
  FROM (SELECT DISTINCT game, source_game, sweep_id, query_index FROM (
          (SELECT * FROM new_rows EXCEPT SELECT * FROM old_rows)
          UNION ALL (SELECT * FROM old_rows EXCEPT SELECT * FROM new_rows)) c) q
  JOIN character_location_observations o USING (game, source_game, sweep_id, query_index);
  RETURN NULL;
END $$;

DO $$
DECLARE t text; kind text;
BEGIN
  FOREACH t IN ARRAY ARRAY['characters', 'character_location_observations', 'character_observations',
                           'population_sweeps', 'population_sweep_queries'] LOOP
    kind := CASE WHEN t = 'population_sweeps' THEN 'census_dirty_sweep_'
                 WHEN t = 'population_sweep_queries' THEN 'census_dirty_query_' ELSE 'census_dirty_' END;
    -- CREATE OR REPLACE TRIGGER takes SHARE ROW EXCLUSIVE (waits for writers, never blocks page reads); DROP TRIGGER would take ACCESS EXCLUSIVE.
    EXECUTE format('CREATE OR REPLACE TRIGGER census_dirty_ins AFTER INSERT ON %I REFERENCING NEW TABLE AS new_rows
      FOR EACH STATEMENT EXECUTE FUNCTION %Inew()', t, kind);
    EXECUTE format('CREATE OR REPLACE TRIGGER census_dirty_upd AFTER UPDATE ON %I REFERENCING OLD TABLE AS old_rows NEW TABLE AS new_rows
      FOR EACH STATEMENT EXECUTE FUNCTION %Iboth()', t, kind);
    EXECUTE format('CREATE OR REPLACE TRIGGER census_dirty_del AFTER DELETE ON %I REFERENCING OLD TABLE AS old_rows
      FOR EACH STATEMENT EXECUTE FUNCTION %Iold()', t, kind);
    EXECUTE format('CREATE OR REPLACE TRIGGER census_dirty_trunc AFTER TRUNCATE ON %I
      FOR EACH STATEMENT EXECUTE FUNCTION census_dirty_all()', t);
  END LOOP;
END $$;

ALTER FUNCTION census_dirty_new() OWNER TO wowcensus;
ALTER FUNCTION census_dirty_old() OWNER TO wowcensus;
ALTER FUNCTION census_dirty_both() OWNER TO wowcensus;
ALTER FUNCTION census_dirty_all() OWNER TO wowcensus;
ALTER FUNCTION census_dirty_query_new() OWNER TO wowcensus;
ALTER FUNCTION census_dirty_query_old() OWNER TO wowcensus;
ALTER FUNCTION census_dirty_query_both() OWNER TO wowcensus;
ALTER FUNCTION census_dirty_sweep_new() OWNER TO wowcensus;
ALTER FUNCTION census_dirty_sweep_old() OWNER TO wowcensus;
ALTER FUNCTION census_dirty_sweep_both() OWNER TO wowcensus;

-- Until the first full build after this clears it, every census table predates the tracking.
INSERT INTO census_dirty (game, source_game, character_key) VALUES ('*', '*', 'installed');
COMMIT;

-- The incremental build looks characters and sightings up by character key in every collection.
CREATE INDEX CONCURRENTLY IF NOT EXISTS characters_character_key ON characters (character_key);
CREATE INDEX CONCURRENTLY IF NOT EXISTS character_location_observations_key ON character_location_observations (character_key);
