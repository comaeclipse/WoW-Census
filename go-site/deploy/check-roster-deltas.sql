\set ON_ERROR_STOP on
BEGIN READ ONLY;
SET LOCAL statement_timeout='3500ms';
SET LOCAL lock_timeout='250ms';
SET LOCAL max_parallel_workers_per_gather=0;
SET LOCAL work_mem='4MB';
-- Run after 3014 on PG16 under shared bootstrap/foreground admission.
-- Compare changed counts to independent login evidence. Restrict one edition
-- and keyset at a time. Repeat after initial replay until no queues remain.
WITH page AS MATERIALIZED (
 SELECT n.edition,n.region,n.realm_key,n.name_key,n.faction,n.members,n.member_ids,
        o.members previous
 FROM wc.serve_roster_next n LEFT JOIN wc.serve_guild_roster_active o
 USING(edition,region,realm_key,name_key,faction)
 WHERE n.edition=:'edition' AND n.members IS DISTINCT FROM o.members
 AND (n.region,n.realm_key,n.name_key,n.faction)>(:'region',:'realm',:'guild',:'faction')
 ORDER BY 2,3,4,5 LIMIT 8
), official AS MATERIALIZED (
 SELECT p.*,r.fetched_at,ARRAY(
   SELECT DISTINCT (m#>>'{character,id}')::bigint
   FROM jsonb_array_elements(CASE WHEN jsonb_typeof(r.members)='array' THEN r.members ELSE '[]'::jsonb END) m
   WHERE (m#>>'{character,id}') ~ '^[0-9]{1,18}$' ORDER BY 1) ids
 FROM page p LEFT JOIN marketlens_import.blizzard_guild_rosters r
 ON (r.source_game,r.region,r.realm_key,r.name_key,r.faction)=(p.edition,p.region,p.realm_key,p.name_key,p.faction)
)
SELECT region,realm_key,name_key,faction,previous,members,
 (SELECT count(*) FROM unnest(ids) k(id) WHERE k.id<>0 AND EXISTS(
   SELECT FROM marketlens_import.character_armory_profiles c
   WHERE o.edition<>'forever' AND (c.source_game,c.region,c.character_id)=(o.edition,o.region,k.id)
   AND c.last_login_at>='2026-09-23 05:00Z'
   UNION ALL SELECT FROM marketlens_import.forever_armory_profiles f
   WHERE o.edition='forever' AND (f.region,f.character_id)=(o.region,k.id)
   AND f.last_login_at>='2026-09-23 05:00Z')) reference_count,
 ids=member_ids AS same_ids
FROM official o ORDER BY 1,2,3,4;
COMMIT;
