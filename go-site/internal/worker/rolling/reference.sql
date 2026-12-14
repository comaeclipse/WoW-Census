
WITH roots AS MATERIALIZED (
 SELECT id FROM wc.character_identity WHERE edition=$1 AND id>$2
 ORDER BY id LIMIT 32
), bindings AS MATERIALIZED (
 SELECT r.id,b.game,b.source_game,b.character_key FROM roots r
 JOIN ingest_character_identity b ON b.identity_id=r.id AND b.source_game=$1
 UNION ALL
 SELECT r.id,l.game,l.source_game,l.character_key FROM roots r
 JOIN wc.legacy_identity l ON l.id=r.id AND l.source_game=$1
 WHERE NOT EXISTS (SELECT FROM ingest_character_identity n
 WHERE (n.game,n.source_game,n.character_key)=(l.game,l.source_game,l.character_key))
), raw AS MATERIALIZED (
 SELECT b.* FROM bindings b JOIN datasets d USING(game,source_game)
), prof AS MATERIALIZED (
 SELECT p.identity_id id,p.source_game,p.region,p.character_id,p.last_login_at
 FROM roots r JOIN character_armory_profiles p ON p.identity_id=r.id AND p.source_game=$1
), sellers AS MATERIALIZED (
 SELECT s.* FROM roots r JOIN ingest_seller_observations s ON s.identity_id=r.id AND s.source_game=$1
), obs AS (
 SELECT id,unnest(array[c.first_seen,c.last_seen])/86400 d FROM raw
 JOIN characters c USING(game,source_game,character_key)
 UNION ALL SELECT id,o.day FROM raw JOIN character_observations o USING(game,source_game,character_key)
 UNION ALL SELECT id,l.observed_at/86400 FROM raw JOIN character_location_observations l USING(game,source_game,character_key)
 UNION ALL SELECT id,last_login_at::date-date '1970-01-01' FROM prof
 UNION ALL SELECT p.id,(s.profile_json->>'last_login_timestamp')::bigint/86400000
 FROM prof p JOIN character_armory_snapshots s USING(source_game,region,character_id)
 WHERE s.profile_json->>'last_login_timestamp' ~ '^[0-9]{1,16}$'
 UNION ALL SELECT r.id,i.captured_at/86400 FROM roots r JOIN character_inspects i
 ON i.identity_id=r.id AND i.source_game=$1
 UNION ALL SELECT r.id,g.last_login_at::date-date '1970-01-01' FROM roots r
 JOIN ingest_guild_member_observations g ON g.identity_id=r.id AND g.source_game=$1
 UNION ALL SELECT s.identity_id,unnest(array[s.first_seen,s.last_seen])/86400 FROM sellers s
 UNION ALL SELECT s.identity_id,h.stamp/86400 FROM sellers s JOIN ingest_seller_history h
 USING(source_game,game,owner,observed_at)
)
SELECT r.id,coalesce(array_agg(DISTINCT o.d::int) FILTER(WHERE o.d>0 AND o.d<=$3),'{}'::int[]) AS days,
 (SELECT payload FROM wc.rolling_member WHERE identity=r.id AND edition=$1),
 EXISTS(SELECT FROM wc.character_identity WHERE id=r.id AND merged_into IS NOT NULL)
 OR EXISTS(SELECT FROM wc.character_identity WHERE merged_into=r.id AND edition=$1)
 FROM roots r LEFT JOIN obs o USING(id) GROUP BY r.id ORDER BY r.id
