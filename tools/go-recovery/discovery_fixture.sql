-- Only in the disposable local test cluster created by test_discovery.sh.
CREATE SCHEMA marketlens_import;
SET search_path=marketlens_import,pg_catalog;
CREATE FUNCTION collection_region_at(text,bigint) RETURNS text LANGUAGE sql AS $$ SELECT 'us'::text $$;
CREATE TABLE homepage_observation_stats(source_game text,tracked bigint,calculated_at timestamptz);
CREATE TABLE characters(source_game text,game text,character_key text,first_seen bigint,last_seen bigint,realm text,name text);
CREATE TABLE character_observations(source_game text,game text,character_key text,last_seen bigint,day bigint);
CREATE TABLE character_location_observations(source_game text,game text,character_key text,observed_at bigint);
CREATE TABLE character_inspects_with_region(source_game text,game text,character_key text,collection_region text,captured_at bigint,realm text,name text);
CREATE TABLE external_verified_characters(region text,name text,verified_at timestamptz,last_login_at timestamptz);
CREATE TABLE external_who_sightings(source_sha256 text,scope_id text,batch_id text,name text);
CREATE TABLE external_who_sources(sha256 text,scope_id text,region text);
CREATE TABLE external_who_batches(source_sha256 text,scope_id text,batch_id text,last_observed_at timestamptz);
CREATE TABLE external_classicplus_characters(source_sha256 text,name text,surname text,last_seen_day date);
CREATE TABLE external_classicplus_sources(sha256 text,region text);
CREATE TABLE external_tw_characters(region text,name text,last_seen timestamptz);
CREATE TABLE character_armory_profiles(source_game text,region text,realm_slug text,name text,character_id bigint,fetched_at timestamptz,last_login_at timestamptz);
CREATE TABLE character_armory_snapshots(source_game text,region text,character_id bigint,snapshot_at timestamptz);
CREATE TABLE forever_armory_profiles(region text,full_name text,character_id bigint,fetched_at timestamptz,last_login_at timestamptz);
CREATE TABLE forever_armory_snapshots(region text,character_id bigint,snapshot_at timestamptz);
CREATE TABLE blizzard_guild_rosters(source_game text,region text,members jsonb,fetched_at timestamptz);
CREATE TABLE homepage_guild_observations(source_game text,identity uuid,observed_at bigint);
CREATE TABLE homepage_leaderboard_observations(LIKE homepage_guild_observations);
CREATE TABLE guild_roster_snapshots(source_game text,roster jsonb,stored_at timestamptz);
CREATE TABLE guild_roster_activity(source_game text,region text,character_id bigint,last_login_at timestamptz);
CREATE TABLE forever_armory_guild_rosters(region text,roster_json jsonb,fetched_at timestamptz);
CREATE TABLE blizzard_character_discoveries(source text,region text,realm_key text,name_key text,discovered_at timestamptz);
CREATE TABLE raiderio_character_discoveries(region text,realm_key text,name_key text,discovered_at timestamptz);
CREATE TABLE sellers(game text,owner text,first_seen bigint,last_seen bigint,hist jsonb);
CREATE TABLE datasets(game text,source_game text);

INSERT INTO characters VALUES('retail','g','a',100,200,'Area 52',' Test '),('classic','g','a',100,200,'Area 52','Test');
INSERT INTO character_armory_profiles VALUES('retail','us','area-52','test',1,to_timestamp(300),NULL);
INSERT INTO blizzard_guild_rosters VALUES
 ('retail','us','[{"character":{"name":"Test","realm":{"slug":"area-52"}}},{"character":{"name":"Other","realm":{"slug":"area-52"}}}]',to_timestamp(200)),
 ('retail','us','[{"character":{"name":"Other","realm":{"slug":"area-52"}}}]',to_timestamp(400)),
 ('forever','us','[{"character":{"name":"Alex","surname":"Doe","realm":{"slug":"one"}}}]',to_timestamp(100));
INSERT INTO forever_armory_profiles VALUES('us','alex   doe',2,to_timestamp(100),NULL);
INSERT INTO homepage_leaderboard_observations VALUES
 ('retail',home_observation_identity('retail','us','Area 52','Other'),100),
 ('retail',home_observation_identity('retail','us','different','Test'),100);
INSERT INTO raiderio_character_discoveries VALUES
 ('eu','area-52','test',to_timestamp(100)),('us','area-52','future',to_timestamp(5000)),
 ('us','area-52',' ',to_timestamp(100)),('','area-52','unknown',to_timestamp(100));
INSERT INTO external_verified_characters VALUES('us','Alex Doe',to_timestamp(100),NULL);
INSERT INTO blizzard_guild_rosters VALUES
 ('classic-progression','us','[{"character":{"name":"Test","realm":{"slug":"area-52"}}}]',to_timestamp(200));
INSERT INTO blizzard_character_discoveries VALUES('retail','us','area-52','test',to_timestamp(100));
