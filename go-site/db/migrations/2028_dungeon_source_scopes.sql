CREATE TABLE marketlens_import.ingest_dungeon_documents(
 content_sha256 text PRIMARY KEY,source_bytes bytea NOT NULL);
CREATE TABLE marketlens_import.ingest_dungeon_scopes(
 edition text NOT NULL CHECK(edition='forever'),scope text NOT NULL,
 format text NOT NULL,content_sha256 text NOT NULL REFERENCES marketlens_import.ingest_dungeon_documents,
 captured_at timestamptz NOT NULL,PRIMARY KEY(edition,scope));
GRANT SELECT,INSERT,UPDATE,DELETE ON marketlens_import.ingest_dungeon_documents,marketlens_import.ingest_dungeon_scopes TO wc_ingest,wc_maint;
GRANT SELECT ON marketlens_import.ingest_dungeon_documents,marketlens_import.ingest_dungeon_scopes TO wc_worker,wc_web;
