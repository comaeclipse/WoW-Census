-- Content-addressed API documents; endpoint refs contain no duplicate bodies.
-- These tables are native-only/local so far. Refuse an unbudgeted large migration.
DO $$ BEGIN
 IF (SELECT count(*) FROM (SELECT 1 FROM marketlens_import.ingest_armory_documents LIMIT 5001) q)>5000 THEN
  RAISE EXCEPTION 'more than 5000 native documents: perform a separately budgeted document migration first';
 END IF;
END $$;
ALTER TABLE marketlens_import.ingest_armory_documents RENAME TO ingest_armory_document_refs;
CREATE TABLE marketlens_import.ingest_armory_documents (
 content_sha256 text PRIMARY KEY,document jsonb NOT NULL);
INSERT INTO marketlens_import.ingest_armory_documents(content_sha256,document)
 SELECT DISTINCT ON(content_sha256) content_sha256,document
 FROM marketlens_import.ingest_armory_document_refs ORDER BY content_sha256;
ALTER TABLE marketlens_import.ingest_armory_document_refs DROP COLUMN document;
ALTER TABLE marketlens_import.ingest_armory_document_refs ADD CONSTRAINT ingest_armory_document_fk
 FOREIGN KEY(content_sha256) REFERENCES marketlens_import.ingest_armory_documents;
GRANT SELECT,INSERT,UPDATE,DELETE ON marketlens_import.ingest_armory_documents,marketlens_import.ingest_armory_document_refs TO wc_ingest,wc_maint;
GRANT SELECT ON marketlens_import.ingest_armory_documents,marketlens_import.ingest_armory_document_refs TO wc_worker;
