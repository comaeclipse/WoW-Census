CREATE INDEX IF NOT EXISTS ingest_collection_realm_lookup
ON marketlens_import.census_collection_realms(region,wc.realm_key(realm_name));
