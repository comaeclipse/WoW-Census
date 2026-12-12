package rolling

import (
	"context"
	"fmt"
	"github.com/jackc/pgx/v5"
)

func keyArrays(keys []Key) ([]string, []int64) {
	ed, ids := make([]string, len(keys)), make([]int64, len(keys))
	for i, k := range keys {
		ed[i] = k.Edition
		ids[i] = k.Identity
	}
	return ed, ids
}

// ExpandCanonical includes each requested key and its current canonical root.
// No display-name equality is used to merge distinct identities.
func ExpandCanonical(ctx context.Context, tx pgx.Tx, keys []Key) ([]Key, error) {
	ed, ids := keyArrays(keys)
	rows, err := tx.Query(ctx, `WITH RECURSIVE chain AS (
 SELECT i.edition,i.id,i.merged_into,ARRAY[i.id] path,false cycle
 FROM unnest($1::text[],$2::bigint[]) k(edition,id)
 JOIN wc.character_identity i USING(edition,id)
 UNION ALL
 SELECT p.edition,p.id,p.merged_into,c.path||p.id,p.id=ANY(c.path)
 FROM chain c JOIN wc.character_identity p ON p.id=c.merged_into AND p.edition=c.edition
 WHERE NOT c.cycle AND cardinality(c.path)<=64
 ) SELECT edition,id,cycle,cardinality(path)>64 FROM chain WHERE merged_into IS NULL OR cycle OR cardinality(path)>64`, ed, ids)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := append([]Key(nil), keys...)
	for rows.Next() {
		var k Key
		var cycle, deep bool
		if err = rows.Scan(&k.Edition, &k.Identity, &cycle, &deep); err != nil {
			return nil, err
		}
		if cycle || deep {
			return nil, fmt.Errorf("rolling: invalid identity merge chain for %s/%d", k.Edition, k.Identity)
		}
		out = append(out, k)
	}
	return sortedKeys(out), rows.Err()
}

// CensusEvidence reads only source keys owned by requested canonical identities
// and their explicitly merged descendants. It is one component of the future
// complete authoritative reader, not a claim of Armory/seller source coverage.
// Native bindings supersede legacy bindings per raw source key. Daily evidence
// comes from character_observations as well as location observations; no
// aggregate cache is treated as authoritative.
func CensusEvidence(ctx context.Context, tx pgx.Tx, keys []Key, today int) (map[Key][]Evidence, error) {
	aliases, err := collectionAliases(ctx, tx)
	if err != nil {
		return nil, err
	}
	facts, err := censusEvidence(ctx, tx, keys, today, aliases)
	if err != nil {
		return nil, err
	}
	return currentRealmEvidence(ctx, tx, keys, facts)
}

func censusEvidence(ctx context.Context, tx pgx.Tx, keys []Key, today int, aliases map[string]string) (map[Key][]Evidence, error) {
	ed, ids := keyArrays(keys)
	rows, err := tx.Query(ctx, `WITH RECURSIVE lineage AS (
 SELECT i.edition,i.id root,i.id,i.region
 FROM unnest($1::text[],$2::bigint[]) k(edition,id)
 JOIN wc.character_identity i USING(edition,id) WHERE i.merged_into IS NULL
 UNION
 SELECT p.edition,p.root,c.id,p.region FROM lineage p
 JOIN wc.character_identity c ON c.merged_into=p.id AND c.edition=p.edition
 ), bindings AS MATERIALIZED (
 SELECT l.edition,l.root,l.region,b.game,b.source_game,b.character_key
 FROM lineage l CROSS JOIN LATERAL (
  SELECT n.game,n.source_game,n.character_key FROM marketlens_import.ingest_character_identity n
   WHERE n.identity_id=l.id AND n.source_game=l.edition
  UNION ALL
  SELECT o.game,o.source_game,o.character_key FROM wc.legacy_identity o
   WHERE o.id=l.id AND o.source_game=l.edition AND NOT EXISTS(
    SELECT 1 FROM marketlens_import.ingest_character_identity n
    WHERE (n.game,n.source_game,n.character_key)=(o.game,o.source_game,o.character_key))
 ) b
 ), raw AS MATERIALIZED (
 SELECT b.*,coalesce(nullif(r.region,''),b.region) scope_region,
 coalesce(nullif(c.realm,''),nullif(r.realm_name,''),'') realm,
 c.first_seen,c.last_seen
 FROM bindings b
 JOIN marketlens_import.datasets d ON d.game=b.game AND d.source_game=b.source_game
 LEFT JOIN marketlens_import.characters c ON (c.game,c.source_game,c.character_key)=(b.game,b.source_game,b.character_key)
 LEFT JOIN marketlens_import.census_collection_realms r ON r.game=b.game AND r.source_game=b.source_game
 )
 SELECT r.edition,r.root,r.game,r.scope_region,wc.realm_key(r.realm),
 coalesce(min(v.day),0)::integer,
 coalesce(array_agg(DISTINCT v.day::integer) FILTER(WHERE v.day BETWEEN $3::integer-59 AND $3::integer),'{}'::integer[])
 FROM raw r CROSS JOIN LATERAL (
  SELECT r.first_seen/86400 AS day WHERE r.first_seen>0 AND r.first_seen/86400<=$3
  UNION ALL SELECT r.last_seen/86400 WHERE r.last_seen>0 AND r.last_seen/86400<=$3
  UNION ALL (SELECT o.day FROM marketlens_import.character_observations o
   WHERE (o.game,o.source_game,o.character_key)=(r.game,r.source_game,r.character_key)
    AND o.day>0 AND o.day<=$3 ORDER BY o.day LIMIT 1)
  UNION ALL SELECT o.day FROM marketlens_import.character_observations o
   WHERE (o.game,o.source_game,o.character_key)=(r.game,r.source_game,r.character_key)
    AND o.day BETWEEN $3::integer-59 AND $3::integer
  UNION ALL (SELECT o.observed_at/86400 FROM marketlens_import.character_location_observations o
   WHERE (o.game,o.source_game,o.character_key)=(r.game,r.source_game,r.character_key)
    AND o.observed_at>0 AND o.observed_at<($3::bigint+1)*86400 ORDER BY o.observed_at LIMIT 1)
  UNION ALL SELECT o.observed_at/86400 FROM marketlens_import.character_location_observations o
   WHERE (o.game,o.source_game,o.character_key)=(r.game,r.source_game,r.character_key)
    AND o.observed_at BETWEEN ($3::bigint-59)*86400 AND ($3::bigint+1)*86400-1
 ) v
 GROUP BY r.edition,r.root,r.game,r.scope_region,wc.realm_key(r.realm)`, ed, ids, today)
	if err != nil {
		return nil, err
	}
	out := map[Key][]Evidence{}
	type rawEvidence struct {
		key                 Key
		game, region, realm string
		first               int
		days                []int
	}
	var raw []rawEvidence
	for rows.Next() {
		var r rawEvidence
		if err = rows.Scan(&r.key.Edition, &r.key.Identity, &r.game, &r.region, &r.realm, &r.first, &r.days); err != nil {
			rows.Close()
			return nil, err
		}
		raw = append(raw, r)
	}
	rows.Close()
	if err = rows.Err(); err != nil {
		return nil, err
	}
	for _, r := range raw {
		game, err := canonicalCollection(r.game, aliases)
		if err != nil {
			return nil, err
		}
		scopes := []Scope{{r.key.Edition, "edition", r.key.Edition}, {r.key.Edition, "collection", game}}
		if r.region != "" {
			scopes = append(scopes, Scope{r.key.Edition, "region", r.region})
			if r.realm != "" {
				scopes = append(scopes, Scope{r.key.Edition, "realm", r.region + ":" + r.realm})
			}
		}
		for _, scope := range scopes {
			out[r.key] = append(out[r.key], Evidence{Scope: scope, First: r.first, Days: r.days})
		}
	}
	return out, nil
}

func collectionAliases(ctx context.Context, tx pgx.Tx) (map[string]string, error) {
	rows, err := tx.Query(ctx, `SELECT old_game,alias FROM wc.collection_alias`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	aliases := map[string]string{}
	for rows.Next() {
		var a, b string
		if err = rows.Scan(&a, &b); err != nil {
			return nil, err
		}
		aliases[a] = b
	}
	return aliases, rows.Err()
}

func canonicalCollection(game string, aliases map[string]string) (string, error) {
	visited := map[string]bool{}
	for aliases[game] != "" && aliases[game] != game {
		if visited[game] {
			return "", fmt.Errorf("rolling: collection alias cycle at %s", game)
		}
		visited[game] = true
		game = aliases[game]
	}
	return game, nil
}
