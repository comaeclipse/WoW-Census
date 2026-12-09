-- Run outside a transaction. Exact-name provenance lookups cannot use the lower(name) index.
SET maintenance_work_mem = '128MB';
CREATE INDEX CONCURRENTLY IF NOT EXISTS characters_source_name_lookup
  ON marketlens_import.characters(source_game,name);
