-- Read-only, bounded production sample. Redirect stdout to a private artifact;
-- character data must not be committed. Run psql -XqAt -v ON_ERROR_STOP=1.
BEGIN READ ONLY ISOLATION LEVEL REPEATABLE READ;
SET LOCAL statement_timeout='3500ms';
SET LOCAL lock_timeout='500ms';
WITH scopes AS MATERIALIZED (
 (SELECT DISTINCT ON(source_game) source_game edition,game
  FROM marketlens_import.datasets ORDER BY source_game,game)
 UNION SELECT edition,game FROM wc.census_collection_cursor
), seeds AS MATERIALIZED (
 SELECT s.edition,b.id FROM scopes s CROSS JOIN LATERAL (
  (SELECT id FROM wc.legacy_identity WHERE source_game=s.edition AND game=s.game ORDER BY character_key LIMIT 15)
  UNION (SELECT identity_id FROM marketlens_import.ingest_character_identity WHERE source_game=s.edition AND game=s.game ORDER BY character_key LIMIT 10)
 ) b
), ids AS MATERIALIZED (
 SELECT DISTINCT i.* FROM seeds s JOIN wc.character_identity i ON (i.edition,i.id)=(s.edition,s.id) WHERE i.merged_into IS NULL
), li AS MATERIALIZED (
 SELECT b.* FROM ids i JOIN wc.legacy_identity b ON b.id=i.id AND b.source_game=i.edition
), ni AS MATERIALIZED (
 SELECT b.* FROM ids i JOIN marketlens_import.ingest_character_identity b ON b.identity_id=i.id AND b.source_game=i.edition
), bindings AS MATERIALIZED (
 SELECT source_game,game,character_key,id FROM li
 UNION SELECT source_game,game,character_key,identity_id FROM ni
), raw_keys AS MATERIALIZED (
 SELECT DISTINCT source_game,game,character_key FROM bindings
), chars AS MATERIALIZED (
 SELECT c.* FROM raw_keys k JOIN marketlens_import.characters c USING(source_game,game,character_key)
), reference AS MATERIALIZED (
 SELECT DISTINCT ON(c.source_game,y.pg,b.id)
 c.source_game edition,y.pg,b.id identity,c.game,c.character_key,x.cg cgame,
 c.race,c.class_file,c.level::bigint level,c.guild,c.zone,c.last_seen,d.game IS NOT NULL counted
 FROM bindings b JOIN chars c USING(source_game,game,character_key)
 LEFT JOIN wc.collection_alias a ON a.old_game=c.game
 CROSS JOIN LATERAL (SELECT coalesce(a.alias,c.game) cg) x
 CROSS JOIN LATERAL (SELECT CASE WHEN c.source_game='mop-classic' THEN '' ELSE x.cg END pg) y
 LEFT JOIN marketlens_import.datasets d ON (d.source_game,d.game)=(c.source_game,c.game)
 ORDER BY c.source_game,y.pg,b.id,c.last_seen DESC,c.game COLLATE "C"
)
SELECT json_build_object('captured_at',clock_timestamp(),'server_version',version(),
 'tables',json_build_object(
 'wc.character_identity',(SELECT coalesce(json_agg(i),'[]') FROM ids i),
 'wc.character_name',(SELECT coalesce(json_agg(n),'[]') FROM wc.character_name n JOIN ids i ON i.id=n.id),
 'wc.legacy_identity',(SELECT coalesce(json_agg(x),'[]') FROM li x),
 'marketlens_import.ingest_character_identity',(SELECT coalesce(json_agg(x),'[]') FROM ni x),
 'marketlens_import.characters',(SELECT coalesce(json_agg(x),'[]') FROM chars x),
 'marketlens_import.character_observations',(SELECT coalesce(json_agg(x),'[]') FROM (
  SELECT o.* FROM raw_keys k JOIN marketlens_import.character_observations o USING(source_game,game,character_key) LIMIT 20000) x),
 'marketlens_import.character_location_observations',(SELECT coalesce(json_agg(x),'[]') FROM (
  SELECT o.* FROM raw_keys k JOIN marketlens_import.character_location_observations o USING(source_game,game,character_key) LIMIT 20000) x),
 'marketlens_import.datasets',(SELECT coalesce(json_agg(x),'[]') FROM marketlens_import.datasets x),
 'marketlens_import.census_collection_realms',(SELECT coalesce(json_agg(x),'[]') FROM marketlens_import.census_collection_realms x),
 'wc.collection_alias',(SELECT coalesce(json_agg(x),'[]') FROM wc.collection_alias x),
 'wc.feed_consumer',(SELECT coalesce(json_agg(x),'[]') FROM wc.feed_consumer x)),
 'reference',(SELECT coalesce(json_agg(x),'[]') FROM reference x));
COMMIT;
