CREATE TABLE IF NOT EXISTS marketlens_import.addon_ledger_sources (
 sha256 text PRIMARY KEY,kind text NOT NULL,path text NOT NULL,edition text,region text,
 rows integer NOT NULL,new_rows integer NOT NULL,imported_at timestamptz NOT NULL DEFAULT now());
CREATE TABLE IF NOT EXISTS marketlens_import.addon_ledger_events (
 event_key text PRIMARY KEY,edition text NOT NULL,source_game text NOT NULL,region text NOT NULL,
 realm text,faction text,character text,section text NOT NULL,t bigint NOT NULL,item_id integer,item_name text,
 quantity integer,money bigint,row jsonb NOT NULL,source_sha256 text NOT NULL,imported_at timestamptz NOT NULL DEFAULT now());
CREATE INDEX IF NOT EXISTS addon_ledger_events_item ON marketlens_import.addon_ledger_events(source_game,item_id,t DESC) WHERE item_id IS NOT NULL;
GRANT SELECT,INSERT,UPDATE,DELETE ON marketlens_import.addon_ledger_sources,marketlens_import.addon_ledger_events TO wc_ingest,wc_maint;
GRANT SELECT ON marketlens_import.addon_ledger_sources,marketlens_import.addon_ledger_events TO wc_worker;

CREATE INDEX IF NOT EXISTS ingest_collection_realm_source ON marketlens_import.census_collection_realms(source_game,wc.realm_key(realm_name),region);

CREATE INDEX IF NOT EXISTS ingest_ledger_sha ON marketlens_import.addon_ledger_events(source_sha256);
