-- Run against the migrated database. All fixtures and queued pages roll back.
BEGIN;
INSERT INTO marketlens_import.blizzard_guild_rosters
 (source_game,region,realm_key,name_key,faction,members)
VALUES ('classic','kr','catalogtestrealm','catalog ingestion test','Alliance',
 '[{"character":{"id":-987654321,"name":"CatalogTest","realm":{"slug":"catalog-test-realm","name":"Catalog Test Realm"}}}]');
DO $$ BEGIN
 IF NOT EXISTS (SELECT 1 FROM marketlens_import.armory_guild_catalog WHERE realm_key='catalogtestrealm' AND name_key='catalog ingestion test')
 THEN RAISE EXCEPTION 'Roster ingestion did not register guild'; END IF;
END $$;
INSERT INTO marketlens_import.character_armory_profiles
 (source_game,public_id,region,character_id,realm_name,realm_slug,name,name_slug,faction,guild_name,last_login_at,fetched_at,profile_json)
VALUES ('classic','999999999998','kr',-987654321,'Catalog Test Realm','catalog-test-realm','CatalogTest','catalogtest','Alliance','Catalog Ingestion Test',now(),now(),
 '{"guild":{"name":"Catalog Ingestion Test","realm":{"name":"Catalog Test Realm","slug":"catalog-test-realm"}}}');
DO $$ DECLARE n int; BEGIN
 SELECT count(*) INTO n FROM marketlens_import.armory_guild_catalog
 WHERE realm_key='catalogtestrealm' AND name_key='catalog ingestion test' AND guild_name='Catalog Ingestion Test' AND authoritative;
 IF n<>1 THEN RAISE EXCEPTION 'Profile ingestion did not enrich/deduplicate guild'; END IF;
 IF NOT EXISTS (SELECT 1 FROM marketlens_import.hourly_armory_cache WHERE path='/classic/guilds')
 THEN RAISE EXCEPTION 'Directory refresh was not queued'; END IF;
END $$;
ROLLBACK;
