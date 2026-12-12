-- Read-only, private operational report. Source keys and names never leave PostgreSQL.
-- History counts are decisions at traversal time. Change retries count as attempts.
SELECT src,coverage,scanned,estimated_total,touched FROM wc.binding_coverage b
 JOIN LATERAL (SELECT greatest(reltuples,0)::bigint estimated_total FROM pg_class
 WHERE oid=to_regclass('marketlens_import.'||b.src)) s ON true ORDER BY src;
SELECT src,edition,lane,examined,already_bound,newly_bound,ambiguous,unresolved
 FROM wc.binding_stat ORDER BY 1,2,3;
-- Bounded audit. Restrict before joining the ledger to source PKs. A stale
-- decision must never be treated as an active membership or a rollback target.
WITH sample AS MATERIALIZED (SELECT * FROM wc.binding_applied ORDER BY src,k LIMIT 128),
 facts AS (
 SELECT a.src,a.identity_id id,i.identity_id owner,i.source_game edition FROM sample a
 JOIN marketlens_import.character_inspects i ON (i.source_game,i.guid,i.captured_at)=
 (a.k[1],a.k[2],CASE WHEN a.src='character_inspects' THEN a.k[3]::bigint END)
 WHERE a.src='character_inspects'
 UNION ALL SELECT a.src,a.identity_id,p.identity_id,p.source_game FROM sample a
 JOIN marketlens_import.character_armory_profiles p ON (p.source_game,p.region,p.character_id)=
 (a.k[1],a.k[2],CASE WHEN a.src='character_armory_profiles' THEN a.k[3]::bigint END)
 WHERE a.src='character_armory_profiles'
 UNION ALL SELECT a.src,a.identity_id,p.identity_id,'forever' FROM sample a
 JOIN marketlens_import.forever_armory_profiles p ON (p.region,p.character_id)=
 (a.k[1],CASE WHEN a.src='forever_armory_profiles' THEN a.k[2]::bigint END)
 WHERE a.src='forever_armory_profiles'
 UNION ALL SELECT a.src,a.identity_id,p.identity_id,'forever' FROM sample a
 JOIN marketlens_import.external_verified_characters p ON (p.region,p.name)=(a.k[1],a.k[2])
 WHERE a.src='external_verified_characters'
 UNION ALL SELECT a.src,a.identity_id,p.identity_id,'forever' FROM sample a
 JOIN marketlens_import.external_classicplus_characters p ON (p.source_sha256,p.name)=(a.k[1],a.k[2])
 WHERE a.src='external_classicplus_characters'
 UNION ALL SELECT a.src,a.identity_id,p.identity_id,'forever' FROM sample a
 JOIN marketlens_import.external_who_sightings p ON (p.scope_id,p.batch_id,p.name)=(a.k[1],a.k[2],a.k[3])
 WHERE a.src='external_who_sightings'
 UNION ALL SELECT a.src,a.identity_id,p.identity_id,'forever' FROM sample a
 JOIN marketlens_import.external_tw_characters p ON (p.region,p.slug)=(a.k[1],a.k[2])
 WHERE a.src='external_tw_characters'
)
SELECT (SELECT count(*) FROM sample) audited,count(*) present,
 count(*) FILTER(WHERE i.id IS NOT NULL AND i.merged_into IS NULL AND i.id=wc.character_survivor(f.id)) matched,
 count(DISTINCT i.id) roots
 FROM facts f LEFT JOIN wc.character_identity i ON i.edition=f.edition AND i.id=wc.character_survivor(f.owner);
SELECT phase,count(*) cursors FROM wc.census_collection_cursor GROUP BY phase;
SELECT c.relname,t.spcname,pg_total_relation_size(c.oid) bytes
 FROM pg_class c LEFT JOIN pg_tablespace t ON t.oid=c.reltablespace
 WHERE c.relnamespace='wc'::regnamespace AND c.relkind='r' AND c.relname LIKE 'binding_%';
