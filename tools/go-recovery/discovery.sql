-- Only the separate PC cluster. Never run this query on the primary.
\set ON_ERROR_STOP on
BEGIN READ ONLY;
SET LOCAL search_path=pg_catalog,marketlens_import;
SET LOCAL timezone='UTC';
SET LOCAL statement_timeout='75min';
SET LOCAL max_parallel_workers_per_gather=0;
SET LOCAL temp_file_limit='6GB';
SET LOCAL work_mem='64MB';
SET LOCAL jit=off;
SELECT 1 / (current_setting('listen_addresses')='' AND
  current_setting('data_directory') ~ '^/mnt/wc-restore/discovery-[0-9]{8}T[0-9]{6}Z/data$'
  AND current_setting('port')='55917' AND current_database()='marketlens'
  AND system_identifier=7704766174289969549 AND NOT pg_is_in_recovery()
  AND pg_current_wal_lsn() >= :'end'::pg_lsn AND pg_tablespace_location(5867957)=:'vol')::int AS isolated
FROM pg_control_system() \gset
-- The former omission still yielded positive census counts for every edition.
-- Reject a restore without the raw rosters or key supporting sources.
SELECT 1 / (EXISTS(SELECT FROM blizzard_guild_rosters WHERE source_game='retail' AND jsonb_array_length(members)>0)
  AND EXISTS(SELECT FROM blizzard_guild_rosters WHERE source_game='classic-progression' AND jsonb_array_length(members)>0)
  AND EXISTS(SELECT FROM characters)
  AND EXISTS(SELECT FROM character_armory_profiles)
  AND EXISTS(SELECT FROM forever_armory_profiles)
  AND EXISTS(SELECT FROM homepage_leaderboard_observations)
  AND EXISTS(SELECT FROM blizzard_character_discoveries))::int AS covered \gset
-- Last replayed transaction, never the PC clock at query time.
SELECT pg_read_file(current_setting('unix_socket_directories')||'/snapshot')::bigint AS cutoff \gset
SELECT 'reference',source_game,tracked,home_observation_epoch(calculated_at)
 FROM homepage_observation_stats ORDER BY source_game;

-- Project just the discovery key and evidence time from home-observations-pg.sql.
-- Reconstruct the guild overlay from rosters too. The imported projection
-- alone omits much of Retail and Classic Progression.
WITH evidence(ed,k,stamp) AS (
 SELECT c.source_game,home_observation_identity(c.source_game,
   coalesce(collection_region_at(c.game,c.last_seen),'unresolved:'||c.game),c.realm,c.name),
   greatest(c.first_seen,c.last_seen) FROM characters c
 UNION ALL
 SELECT o.source_game,home_observation_identity(o.source_game,
   coalesce(collection_region_at(o.game,o.last_seen),'unresolved:'||o.game),c.realm,c.name),o.last_seen
 FROM character_observations o JOIN characters c USING(source_game,game,character_key)
 WHERE o.day>=:cutoff::bigint/86400-14
 UNION ALL
 SELECT o.source_game,home_observation_identity(o.source_game,
   coalesce(collection_region_at(o.game,o.observed_at),'unresolved:'||o.game),c.realm,c.name),o.observed_at
 FROM character_location_observations o JOIN characters c USING(source_game,game,character_key)
 WHERE o.observed_at>=(:cutoff::bigint/86400-14)*86400
 UNION ALL
 SELECT i.source_game,home_observation_identity(i.source_game,
   coalesce(i.collection_region,collection_region_at(i.game,i.captured_at),'unresolved:'||i.game),
   coalesce(nullif(i.realm,''),c.realm),i.name),i.captured_at
 FROM character_inspects_with_region i LEFT JOIN characters c USING(source_game,game,character_key)
 UNION ALL
 SELECT 'forever',home_observation_identity('forever',region,'',name),
    home_observation_epoch(greatest(verified_at,last_login_at)) FROM external_verified_characters
 UNION ALL
 SELECT 'forever',home_observation_identity('forever',s.region,'',w.name),home_observation_epoch(b.last_observed_at)
 FROM external_who_sightings w JOIN external_who_sources s ON s.sha256=w.source_sha256
 JOIN external_who_batches b ON (b.source_sha256,b.scope_id,b.batch_id)=(w.source_sha256,w.scope_id,w.batch_id)
 UNION ALL
 SELECT 'forever',home_observation_identity('forever',s.region,'',
   CASE WHEN position(' ' in c.name)>0 THEN c.name ELSE concat_ws(' ',c.name,nullif(c.surname,'')) END),
   (c.last_seen_day-date '1970-01-01')::bigint*86400
 FROM external_classicplus_characters c JOIN external_classicplus_sources s ON s.sha256=c.source_sha256
 UNION ALL
 SELECT 'forever',home_observation_identity('forever',region,'',name),home_observation_epoch(last_seen)
 FROM external_tw_characters
 UNION ALL
 SELECT source_game,home_observation_identity(source_game,region,realm_slug,name),
   home_observation_epoch(greatest(fetched_at,last_login_at)) FROM character_armory_profiles
 UNION ALL
 SELECT s.source_game,home_observation_identity(s.source_game,s.region,p.realm_slug,p.name),
   home_observation_epoch(s.snapshot_at)
 FROM character_armory_snapshots s JOIN character_armory_profiles p USING(source_game,region,character_id)
 WHERE s.snapshot_at>=to_timestamp((:cutoff::bigint/86400-14)*86400)
 UNION ALL
 SELECT 'forever',home_observation_identity('forever',region,'',full_name),
   home_observation_epoch(greatest(fetched_at,last_login_at)) FROM forever_armory_profiles
 UNION ALL
 SELECT 'forever',home_observation_identity('forever',s.region,'',p.full_name),home_observation_epoch(s.snapshot_at)
 FROM forever_armory_snapshots s JOIN forever_armory_profiles p USING(region,character_id)
 WHERE s.snapshot_at>=to_timestamp((:cutoff::bigint/86400-14)*86400)
 UNION ALL
 SELECT r.source_game,k.identity,home_observation_epoch(r.fetched_at)
 FROM blizzard_guild_rosters r CROSS JOIN LATERAL home_guild_member_keys(r.source_game,r.region,r.members) k
 UNION ALL
 SELECT source_game,identity,observed_at FROM homepage_guild_observations
 UNION ALL
 SELECT r.source_game,k.identity,home_observation_epoch(r.stored_at)
 FROM guild_roster_snapshots r CROSS JOIN LATERAL home_guild_member_keys(r.source_game,
    coalesce(substring(r.roster::jsonb #>> '{guild,key,href}' from '^https://(us|eu|kr|tw)[.]api[.]blizzard[.]com/'),
      lower(r.roster::jsonb->>'region')),r.roster::jsonb->'members') k
 WHERE r.roster::jsonb #>> '{guild,id}' IS NOT NULL
 UNION ALL
 SELECT a.source_game,home_observation_identity(a.source_game,a.region,c #>> '{realm,slug}',c->>'name'),
    home_observation_epoch(a.last_login_at)
 FROM guild_roster_snapshots r CROSS JOIN LATERAL jsonb_array_elements(r.roster::jsonb->'members') member
 CROSS JOIN LATERAL (SELECT member->'character' c) m
 JOIN guild_roster_activity a ON a.source_game=r.source_game AND a.character_id=(c->>'id')::bigint
    AND a.region=substring(r.roster::jsonb #>> '{guild,key,href}' from '^https://(us|eu|kr|tw)[.]api[.]blizzard[.]com/')
 WHERE r.source_game<>'forever'
 UNION ALL
 SELECT 'forever',k.identity,home_observation_epoch(r.fetched_at)
 FROM forever_armory_guild_rosters r CROSS JOIN LATERAL home_guild_member_keys('forever',r.region,r.roster_json->'members') k
 UNION ALL
 SELECT source,home_observation_identity(source,region,realm_key,name_key),home_observation_epoch(discovered_at)
 FROM blizzard_character_discoveries
 UNION ALL
 SELECT 'retail',home_observation_identity('retail',region,realm_key,name_key),home_observation_epoch(discovered_at)
 FROM raiderio_character_discoveries
 UNION ALL
 SELECT source_game,identity,observed_at FROM homepage_leaderboard_observations
 UNION ALL
 SELECT d.source_game,home_observation_identity(d.source_game,collection_region_at(s.game,t.stamp),
   CASE WHEN strpos(s.owner,'-')>0 THEN substr(s.owner,strpos(s.owner,'-')+1) ELSE
     regexp_replace(regexp_replace(s.game,'^realm:((us|eu|kr|tw|cn):[^:]+:)?',''), '-(Alliance|Horde|Neutral)$','') END,
   split_part(s.owner,'-',1)),t.stamp
 FROM sellers s JOIN datasets d USING(game) CROSS JOIN LATERAL (
    SELECT s.first_seen stamp UNION ALL SELECT s.last_seen
    UNION ALL SELECT (h->>0)::bigint FROM jsonb_array_elements(s.hist::jsonb) h
 ) t WHERE s.game LIKE 'realm:%' AND s.owner<>''
)
SELECT 'discovered',ed,count(*),:cutoff::bigint FROM (
 SELECT DISTINCT ed,k FROM evidence WHERE k IS NOT NULL AND stamp BETWEEN 1 AND :cutoff::bigint
) unique_keys GROUP BY ed ORDER BY ed;
COMMIT;
