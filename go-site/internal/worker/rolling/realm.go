package rolling

import (
	"context"
	"github.com/jackc/pgx/v5"
)

// Current realm is location evidence, not activity. A profile fetch may confirm
// location while its login is old; its fetch must never activate a window.
// Indexed current records outrank historical snapshot realm fields. Equal-time
// conflicting locations remain unknown rather than counting multiple realms.
func currentRealms(ctx context.Context, tx pgx.Tx, keys []Key) (map[Key]string, error) {
	editions, ids := keyArrays(keys)
	rows, err := tx.Query(ctx, `WITH RECURSIVE lineage AS (
  SELECT i.edition,i.id root,i.id,i.region FROM unnest($1::text[],$2::bigint[]) k(edition,id)
  JOIN wc.character_identity i USING(edition,id) WHERE i.merged_into IS NULL
  UNION SELECT p.edition,p.root,c.id,p.region FROM lineage p
  JOIN wc.character_identity c ON c.edition=p.edition AND c.merged_into=p.id
 ), bindings AS (
  SELECT l.*,b.game,b.source_game,b.character_key FROM lineage l CROSS JOIN LATERAL (
   SELECT n.game,n.source_game,n.character_key FROM marketlens_import.ingest_character_identity n WHERE n.source_game=l.edition AND n.identity_id=l.id
   UNION ALL SELECT o.game,o.source_game,o.character_key FROM wc.legacy_identity o
   WHERE o.source_game=l.edition AND o.id=l.id AND NOT EXISTS (
    SELECT 1 FROM marketlens_import.ingest_character_identity n WHERE (n.game,n.source_game,n.character_key)=(o.game,o.source_game,o.character_key))
  ) b
 ), candidates AS (
  SELECT b.edition,b.root,b.region,wc.realm_key(coalesce(nullif(c.realm,''),r.realm_name)) realm,
   c.last_seen stamp,(CASE WHEN b.id=b.root THEN 10 ELSE 0 END)+1 priority
  FROM bindings b JOIN marketlens_import.datasets d ON (d.game,d.source_game)=(b.game,b.source_game)
  JOIN marketlens_import.characters c ON (c.game,c.source_game,c.character_key)=(b.game,b.source_game,b.character_key)
  LEFT JOIN marketlens_import.census_collection_realms r ON (r.game,r.source_game)=(b.game,b.source_game)
  UNION ALL
  SELECT l.edition,l.root,l.region,wc.realm_key(p.realm_name),floor(extract(epoch FROM p.fetched_at))::bigint,
   (CASE WHEN l.id=l.root THEN 10 ELSE 0 END)+3
  FROM lineage l JOIN marketlens_import.character_armory_profiles p ON p.source_game=l.edition AND p.identity_id=l.id
  UNION ALL
  SELECT l.edition,l.root,l.region,wc.realm_key(p.profile_json#>>'{realm,name}'),floor(extract(epoch FROM p.fetched_at))::bigint,
   (CASE WHEN l.id=l.root THEN 10 ELSE 0 END)+3
  FROM lineage l JOIN marketlens_import.forever_armory_profiles p ON l.edition='forever' AND p.identity_id=l.id
  UNION ALL
  SELECT l.edition,l.root,l.region,wc.realm_key(i.realm),i.captured_at,
   (CASE WHEN l.id=l.root THEN 10 ELSE 0 END)+2
  FROM lineage l JOIN marketlens_import.character_inspects i ON i.source_game=l.edition AND i.identity_id=l.id
  UNION ALL
  SELECT l.edition,l.root,l.region,wc.realm_key(g.realm),floor(extract(epoch FROM g.captured_at))::bigint,
   (CASE WHEN l.id=l.root THEN 10 ELSE 0 END)+1
  FROM lineage l JOIN marketlens_import.ingest_guild_member_observations g
   ON g.source_game=l.edition AND g.identity_id=l.id AND g.region=l.region
  UNION ALL
  SELECT l.edition,l.root,l.region,wc.realm_key(s.realm_name),floor(extract(epoch FROM b.last_observed_at))::bigint,
   (CASE WHEN l.id=l.root THEN 10 ELSE 0 END)+1
  FROM lineage l JOIN marketlens_import.external_who_sightings w ON l.edition='forever' AND w.identity_id=l.id
  JOIN marketlens_import.external_who_batches b USING(scope_id,batch_id)
  JOIN marketlens_import.external_who_sources s ON s.sha256=w.source_sha256 AND s.region=l.region
  UNION ALL
  SELECT l.edition,l.root,l.region,wc.realm_key(s.realm_name),
   (c.last_seen_day-date '1970-01-01')::bigint*86400,
   (CASE WHEN l.id=l.root THEN 10 ELSE 0 END)
  FROM lineage l JOIN marketlens_import.external_classicplus_characters c ON l.edition='forever' AND c.identity_id=l.id
  JOIN marketlens_import.external_classicplus_sources s ON s.sha256=c.source_sha256 AND s.region=l.region
  UNION ALL
  SELECT l.edition,l.root,l.region,wc.realm_key(r.realm_name),floor(extract(epoch FROM v.verified_at))::bigint,
   (CASE WHEN l.id=l.root THEN 10 ELSE 0 END)+3
  FROM lineage l JOIN marketlens_import.external_verified_characters v
   ON l.edition='forever' AND v.identity_id=l.id AND v.region=l.region
  JOIN marketlens_import.census_collection_realms r
   ON r.source_game=l.edition AND r.region=l.region AND r.realm_id=v.realm_id_observed
 ), ranked AS (
  SELECT *,dense_rank() OVER(PARTITION BY edition,root ORDER BY stamp DESC,priority DESC) rank
  FROM candidates WHERE region<>'' AND realm<>'' AND stamp>0
 ) SELECT edition,root,min(region||':'||realm) FROM ranked WHERE rank=1
 GROUP BY edition,root HAVING count(DISTINCT region||':'||realm)=1`, editions, ids)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[Key]string{}
	for rows.Next() {
		var k Key
		var realm string
		if err = rows.Scan(&k.Edition, &k.Identity, &realm); err != nil {
			return nil, err
		}
		out[k] = realm
	}
	return out, rows.Err()
}

func currentRealmEvidence(ctx context.Context, tx pgx.Tx, keys []Key, facts map[Key][]Evidence) (map[Key][]Evidence, error) {
	realms, err := currentRealms(ctx, tx, keys)
	if err != nil {
		return nil, err
	}
	for k, entries := range facts {
		next := make([]Evidence, 0, len(entries))
		var activity Evidence
		activity.Scope = Scope{k.Edition, "realm", realms[k]}
		for _, e := range entries {
			if e.Scope.Kind != "realm" {
				next = append(next, e)
			}
			if e.Scope.Kind == "edition" {
				if activity.First == 0 || e.First < activity.First {
					activity.First = e.First
				}
				activity.Days = append(activity.Days, e.Days...)
			}
		}
		// A missing current realm is unknown coverage, never a fabricated location.
		if activity.Scope.Key != "" && activity.First > 0 {
			next = append(next, activity)
		} else if activity.First > 0 {
			activity.Scope = Scope{k.Edition, "coverage", "realm_unknown"}
			next = append(next, activity)
		}
		facts[k] = next
	}
	return facts, nil
}
