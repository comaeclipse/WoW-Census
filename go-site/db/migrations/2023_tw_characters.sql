CREATE TABLE IF NOT EXISTS marketlens_import.external_tw_characters (
 region text NOT NULL DEFAULT 'tw', slug text NOT NULL, name text NOT NULL,
 level integer, race text, class text, faction text, guild text, item_level integer,
 honorable_kills integer, first_seen timestamptz, last_seen timestamptz,
 source_sha256 text NOT NULL REFERENCES marketlens_import.local_source_files(sha256),
 imported_at timestamptz NOT NULL DEFAULT now(), PRIMARY KEY(region,slug));
CREATE UNIQUE INDEX IF NOT EXISTS external_tw_characters_name_idx ON marketlens_import.external_tw_characters(region,lower(name));
ALTER TABLE marketlens_import.external_tw_characters ADD COLUMN IF NOT EXISTS identity_id bigint;
CREATE INDEX ingest_tw_identity ON marketlens_import.external_tw_characters(identity_id);
GRANT SELECT,INSERT,UPDATE,DELETE ON marketlens_import.external_tw_characters TO wc_ingest,wc_maint;
GRANT SELECT ON marketlens_import.external_tw_characters TO wc_worker;
