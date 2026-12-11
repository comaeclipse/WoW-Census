-- Typed provenance for listings, guild member sightings, and seller history.
CREATE TABLE marketlens_import.ingest_character_listings(
 source_game text NOT NULL,provider text NOT NULL,region text NOT NULL,
 realm_key text NOT NULL,name_key text NOT NULL,scope text NOT NULL,
 identity_id bigint NOT NULL,observed_at timestamptz NOT NULL,
 PRIMARY KEY(source_game,provider,region,realm_key,name_key,scope));
CREATE INDEX ingest_listing_identity ON marketlens_import.ingest_character_listings(source_game,identity_id);
CREATE TABLE marketlens_import.ingest_guild_member_observations(
 source_game text NOT NULL,region text NOT NULL,guild_scope text NOT NULL,
 captured_at timestamptz NOT NULL,member_key text NOT NULL,identity_id bigint NOT NULL,
 name text NOT NULL,realm text NOT NULL,character_id bigint,last_login_at timestamptz,
 PRIMARY KEY(source_game,region,guild_scope,captured_at,member_key));
CREATE INDEX ingest_guild_member_identity ON marketlens_import.ingest_guild_member_observations(source_game,identity_id,captured_at DESC);
ALTER TABLE marketlens_import.ingest_seller_observations
 ADD COLUMN identity_id bigint, ADD COLUMN first_seen bigint, ADD COLUMN last_seen bigint;
CREATE TABLE marketlens_import.ingest_seller_history(
 source_game text NOT NULL,game text NOT NULL,owner text NOT NULL,observed_at bigint NOT NULL,
 stamp bigint NOT NULL,PRIMARY KEY(source_game,game,owner,observed_at,stamp),
 FOREIGN KEY(source_game,game,owner,observed_at) REFERENCES marketlens_import.ingest_seller_observations ON DELETE CASCADE);
GRANT SELECT,INSERT,UPDATE,DELETE ON marketlens_import.ingest_character_listings,marketlens_import.ingest_guild_member_observations,marketlens_import.ingest_seller_history TO wc_ingest,wc_maint;
GRANT SELECT ON marketlens_import.ingest_character_listings,marketlens_import.ingest_guild_member_observations,marketlens_import.ingest_seller_history TO wc_worker,wc_web;
CREATE TRIGGER ingest_previous_identity_update AFTER UPDATE OF identity_id ON marketlens_import.ingest_character_listings
 FOR EACH ROW WHEN(OLD.identity_id IS DISTINCT FROM NEW.identity_id)
 EXECUTE FUNCTION marketlens_import.ingest_previous_identity_feed('source_game','character');
CREATE TRIGGER ingest_deleted_identity AFTER DELETE ON marketlens_import.ingest_character_listings
 FOR EACH ROW EXECUTE FUNCTION marketlens_import.ingest_previous_identity_feed('source_game','character');
CREATE TRIGGER ingest_previous_identity_update AFTER UPDATE OF identity_id ON marketlens_import.ingest_guild_member_observations
 FOR EACH ROW WHEN(OLD.identity_id IS DISTINCT FROM NEW.identity_id)
 EXECUTE FUNCTION marketlens_import.ingest_previous_identity_feed('source_game','character');
CREATE TRIGGER ingest_deleted_identity AFTER DELETE ON marketlens_import.ingest_guild_member_observations
 FOR EACH ROW EXECUTE FUNCTION marketlens_import.ingest_previous_identity_feed('source_game','character');
