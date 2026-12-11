-- Per-identity indexed source reads for serving consumers.
CREATE INDEX ingest_armory_identity ON marketlens_import.character_armory_profiles(source_game,identity_id);
CREATE TABLE IF NOT EXISTS marketlens_import.character_inspects (
 source_game text NOT NULL,guid text NOT NULL,captured_at bigint NOT NULL,
 raw_name text NOT NULL,name text NOT NULL,realm text,faction text,observer_realm text,
 observer_faction text,observer_zone text,class_file text NOT NULL,race text,level bigint,guild text,
 raw_spec_id bigint,raw_role text,import_string text,schema_version bigint NOT NULL,client_build text,locale text,
 game text,character_key text,match_status text NOT NULL,collector text NOT NULL,nodes_json text NOT NULL,raw_json text NOT NULL,gear_json text,
 PRIMARY KEY(source_game,guid,captured_at));
ALTER TABLE marketlens_import.character_inspects ADD COLUMN IF NOT EXISTS identity_id bigint;
-- captured_at is the legacy epoch; inspected_at is its timestamp read contract.
ALTER TABLE marketlens_import.character_inspects ADD COLUMN IF NOT EXISTS inspected_at timestamptz GENERATED ALWAYS AS (to_timestamp(captured_at)) STORED;
CREATE INDEX ingest_inspect_identity ON marketlens_import.character_inspects(source_game,identity_id,inspected_at DESC);
CREATE INDEX IF NOT EXISTS ingest_inspect_name ON marketlens_import.characters(source_game,lower(name),class_file);
CREATE TABLE IF NOT EXISTS marketlens_import.inspect_talents (
 source_game text NOT NULL,guid text NOT NULL,captured_at bigint NOT NULL,node_id bigint NOT NULL,
 tree_id bigint,spell_id bigint,name text NOT NULL,rank bigint NOT NULL,max_rank bigint NOT NULL,
 x real,y real,entry_id bigint,definition_id bigint,groups_json text,
 PRIMARY KEY(source_game,guid,captured_at,node_id));
GRANT SELECT,INSERT,UPDATE,DELETE ON marketlens_import.character_inspects,marketlens_import.inspect_talents TO wc_ingest,wc_maint;
GRANT SELECT ON marketlens_import.character_inspects,marketlens_import.inspect_talents TO wc_worker,wc_web;
