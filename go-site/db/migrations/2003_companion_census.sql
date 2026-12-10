-- Authoritative census source tables, matching the legacy column order/types.
CREATE TABLE IF NOT EXISTS marketlens_import.characters (
 game text NOT NULL, source_game text NOT NULL, character_key text NOT NULL,
 full_name text NOT NULL, name text NOT NULL, realm text NOT NULL, guild text,
 level bigint, race text, class text, class_file text, zone text,
 first_seen bigint NOT NULL, last_seen bigint NOT NULL, seen_count bigint NOT NULL DEFAULT 0,
 PRIMARY KEY(game,source_game,character_key));
CREATE TABLE IF NOT EXISTS marketlens_import.character_observations (
 game text NOT NULL,source_game text NOT NULL,character_key text NOT NULL,day bigint NOT NULL,
 sightings bigint NOT NULL DEFAULT 0,first_seen bigint NOT NULL,last_seen bigint NOT NULL,
 PRIMARY KEY(game,source_game,character_key,day));
CREATE TABLE IF NOT EXISTS marketlens_import.pop_samples (
 game text NOT NULL,t bigint NOT NULL,faction text,observed bigint,total bigint,filter text,classes text,races text,
 PRIMARY KEY(game,t));
CREATE TABLE IF NOT EXISTS marketlens_import.population_sweeps (
 game text NOT NULL,source_game text NOT NULL,sweep_id text NOT NULL,started_at bigint NOT NULL,
 completed_at bigint,status text NOT NULL,label text,faction text,query_count bigint NOT NULL DEFAULT 0,
 character_count bigint NOT NULL DEFAULT 0,capped_count bigint NOT NULL DEFAULT 0,
 PRIMARY KEY(game,source_game,sweep_id));
CREATE TABLE IF NOT EXISTS marketlens_import.population_sweep_queries (
 game text NOT NULL,source_game text NOT NULL,sweep_id text NOT NULL,query_index bigint NOT NULL,
 observed_at bigint NOT NULL,filter text,observed bigint NOT NULL DEFAULT 0,total bigint NOT NULL DEFAULT 0,
 capped bigint NOT NULL DEFAULT 0,PRIMARY KEY(game,source_game,sweep_id,query_index));
CREATE TABLE IF NOT EXISTS marketlens_import.character_location_observations (
 game text NOT NULL,source_game text NOT NULL,sweep_id text NOT NULL,character_key text NOT NULL,
 query_index bigint NOT NULL,observed_at bigint NOT NULL,zone text,level bigint,class_file text,race text,
 PRIMARY KEY(game,source_game,sweep_id,character_key));
CREATE TABLE IF NOT EXISTS marketlens_import.census_collection_realms (
 game text PRIMARY KEY,source_game text NOT NULL,region text NOT NULL,region_id integer,realm_id integer,
 realm_name text NOT NULL,realm_normalized text,faction text,UNIQUE(source_game,region,realm_id,faction));
CREATE TABLE IF NOT EXISTS marketlens_import.datasets (
 game text PRIMARY KEY,source_game text NOT NULL,updated_at text,seller_updated_at text,seller_meta text);
CREATE TABLE IF NOT EXISTS marketlens_import.local_source_files (
 sha256 text PRIMARY KEY,relative_path text NOT NULL,source_modified_utc text NOT NULL,bytes bigint NOT NULL,content bytea);
CREATE TABLE IF NOT EXISTS marketlens_import.local_imports (
 source_sha256 text NOT NULL,kind text NOT NULL,bucket text NOT NULL,source_game text NOT NULL,
 imported_at_utc text NOT NULL,details_json text NOT NULL,PRIMARY KEY(source_sha256,kind,bucket));
-- Stable mappings supplement the legacy source keys; names are not normalized
-- by ingest. Identity owns all canonicalization and stable id assignment.
CREATE TABLE marketlens_import.ingest_character_identity (
 game text NOT NULL,source_game text NOT NULL,character_key text NOT NULL,
 identity_id bigint NOT NULL,guild_identity_id bigint,
 PRIMARY KEY(game,source_game,character_key));
CREATE INDEX ingest_character_identity_id ON marketlens_import.ingest_character_identity(identity_id);
CREATE TABLE marketlens_import.ingest_chunks (
 submission_key text NOT NULL,chunk_index integer NOT NULL,content_sha256 text NOT NULL,
 rows_changed bigint NOT NULL,committed_at timestamptz NOT NULL DEFAULT now(),
 PRIMARY KEY(submission_key,chunk_index));
GRANT SELECT,INSERT,UPDATE,DELETE ON marketlens_import.characters,marketlens_import.character_observations,
 marketlens_import.pop_samples,marketlens_import.population_sweeps,marketlens_import.population_sweep_queries,
 marketlens_import.character_location_observations,marketlens_import.census_collection_realms,
 marketlens_import.datasets,marketlens_import.local_source_files,marketlens_import.local_imports,
 marketlens_import.ingest_character_identity,marketlens_import.ingest_chunks TO wc_ingest,wc_maint;
GRANT SELECT ON marketlens_import.characters,marketlens_import.character_observations,
 marketlens_import.pop_samples,marketlens_import.population_sweeps,marketlens_import.population_sweep_queries,
 marketlens_import.character_location_observations,marketlens_import.census_collection_realms,
 marketlens_import.datasets,marketlens_import.ingest_character_identity TO wc_worker;
