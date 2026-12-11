CREATE TABLE IF NOT EXISTS marketlens_import.external_classicplus_sources (
              sha256 text PRIMARY KEY REFERENCES marketlens_import.local_source_files(sha256),
              version text NOT NULL, data_format text NOT NULL, saved_at timestamptz NOT NULL,
              locale text, region text NOT NULL CHECK (region IN ('us','eu','kr')),
              realm_id integer NOT NULL, realm_name text NOT NULL, ruleset text NOT NULL,
              faction text NOT NULL CHECK (faction IN ('Alliance','Horde')),
              character_rows integer NOT NULL, first_day date NOT NULL, last_day date NOT NULL,
              scan_passes integer NOT NULL, scan_times integer NOT NULL,
              archive_path text NOT NULL, imported_at timestamptz NOT NULL DEFAULT now());
CREATE TABLE IF NOT EXISTS marketlens_import.external_classicplus_characters (
              source_sha256 text NOT NULL REFERENCES marketlens_import.external_classicplus_sources(sha256),
              name text NOT NULL, race_raw text NOT NULL, class_raw text NOT NULL,
              level integer NOT NULL, guild text NOT NULL, last_seen_day date NOT NULL,
              source_character_id bigint NOT NULL, seen_count integer NOT NULL, surname text NOT NULL,
              PRIMARY KEY (source_sha256,name));
ALTER TABLE marketlens_import.external_classicplus_characters ADD COLUMN IF NOT EXISTS identity_id bigint;
CREATE INDEX ingest_classicplus_identity ON marketlens_import.external_classicplus_characters(identity_id);
GRANT SELECT,INSERT,UPDATE,DELETE ON marketlens_import.external_classicplus_sources,marketlens_import.external_classicplus_characters TO wc_ingest,wc_maint;
GRANT SELECT ON marketlens_import.external_classicplus_sources,marketlens_import.external_classicplus_characters TO wc_worker;
