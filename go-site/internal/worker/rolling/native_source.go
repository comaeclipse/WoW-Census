package rolling

import (
	"context"
	"github.com/jackc/pgx/v5"
)

// AuthoritativeEvidence unions source observations before any identity count.
// Fetch/listing timestamps are deliberately excluded from activity. Historical
// logins come from retained snapshots, rather than the lossy latest-profile row
// or the append-only activity cache. Publication still requires bootstrap and
// source/deletion coverage verification, not just construction of this reader.
func AuthoritativeEvidence(ctx context.Context, tx pgx.Tx, keys []Key, today int) (map[Key][]Evidence, error) {
	aliases, err := collectionAliases(ctx, tx)
	if err != nil {
		return nil, err
	}
	out, err := censusEvidence(ctx, tx, keys, today, aliases)
	if err != nil {
		return nil, err
	}
	native, err := nativeEvidence(ctx, tx, keys, today, aliases)
	if err != nil {
		return nil, err
	}
	for k, e := range native {
		out[k] = append(out[k], e...)
	}
	return currentRealmEvidence(ctx, tx, keys, out)
}

// NativeEvidence probes indexed identity bindings for only the changed roots.
// Missing provenance remains absent; neither a fetch nor discovery implies play.
func NativeEvidence(ctx context.Context, tx pgx.Tx, keys []Key, today int) (map[Key][]Evidence, error) {
	aliases, err := collectionAliases(ctx, tx)
	if err != nil {
		return nil, err
	}
	facts, err := nativeEvidence(ctx, tx, keys, today, aliases)
	if err != nil {
		return nil, err
	}
	return currentRealmEvidence(ctx, tx, keys, facts)
}

func nativeEvidence(ctx context.Context, tx pgx.Tx, keys []Key, today int, aliases map[string]string) (map[Key][]Evidence, error) {
	ed, ids := keyArrays(keys)
	rows, err := tx.Query(ctx, `WITH RECURSIVE lineage AS (
 SELECT i.edition,i.id root,i.id,i.region
 FROM unnest($1::text[],$2::bigint[]) k(edition,id)
 JOIN wc.character_identity i USING(edition,id) WHERE i.merged_into IS NULL
 UNION
 SELECT p.edition,p.root,c.id,p.region FROM lineage p
 JOIN wc.character_identity c ON c.merged_into=p.id AND c.edition=p.edition
 ), facts AS (
 SELECT l.edition,l.root,p.region,p.realm_name realm,'' collection,
 floor(extract(epoch FROM p.last_login_at)/86400)::integer AS day
 FROM lineage l JOIN marketlens_import.character_armory_profiles p ON p.source_game=l.edition AND p.identity_id=l.id
 UNION ALL
 SELECT l.edition,l.root,s.region,coalesce(nullif(s.profile_json#>>'{realm,name}',''),p.realm_name),'',
 CASE WHEN s.profile_json->>'last_login_timestamp' ~ '^[0-9]{1,16}$'
 THEN ((s.profile_json->>'last_login_timestamp')::bigint/86400000)::integer END
 FROM lineage l JOIN marketlens_import.character_armory_profiles p ON p.source_game=l.edition AND p.identity_id=l.id
 JOIN marketlens_import.character_armory_snapshots s ON (s.source_game,s.region,s.character_id)=(p.source_game,p.region,p.character_id)
 UNION ALL
 SELECT l.edition,l.root,p.region,coalesce(p.profile_json#>>'{realm,name}',''),'',
 floor(extract(epoch FROM p.last_login_at)/86400)::integer
 FROM lineage l JOIN marketlens_import.forever_armory_profiles p ON l.edition='forever' AND p.identity_id=l.id
 UNION ALL
 SELECT l.edition,l.root,s.region,coalesce(s.profile_json#>>'{realm,name}',''),'',
 floor(extract(epoch FROM s.last_login_at)/86400)::integer
 FROM lineage l JOIN marketlens_import.forever_armory_profiles p ON l.edition='forever' AND p.identity_id=l.id
 JOIN marketlens_import.forever_armory_snapshots s ON (s.region,s.character_id)=(p.region,p.character_id)
 UNION ALL
 SELECT l.edition,l.root,l.region,coalesce(i.realm,''),coalesce(i.game,''),(i.captured_at/86400)::integer
 FROM lineage l JOIN marketlens_import.character_inspects i ON i.source_game=l.edition AND i.identity_id=l.id
 UNION ALL
 SELECT l.edition,l.root,s.region,s.realm_name,'',(c.last_seen_day-date '1970-01-01')::integer
 FROM lineage l JOIN marketlens_import.external_classicplus_characters c ON l.edition='forever' AND c.identity_id=l.id
 JOIN marketlens_import.external_classicplus_sources s ON s.sha256=c.source_sha256
 UNION ALL
 SELECT l.edition,l.root,c.region,'','',floor(extract(epoch FROM t.stamp)/86400)::integer
 FROM lineage l JOIN marketlens_import.external_tw_characters c ON l.edition='forever' AND c.identity_id=l.id
 CROSS JOIN LATERAL (VALUES(c.first_seen),(c.last_seen)) t(stamp)
 UNION ALL
 SELECT l.edition,l.root,c.region,'','',floor(extract(epoch FROM c.last_login_at)/86400)::integer
 FROM lineage l JOIN marketlens_import.external_verified_characters c ON l.edition='forever' AND c.identity_id=l.id
 UNION ALL
 SELECT l.edition,l.root,s.region,s.realm_name,'',floor(extract(epoch FROM b.last_observed_at)/86400)::integer
 FROM lineage l JOIN marketlens_import.external_who_sightings c ON l.edition='forever' AND c.identity_id=l.id
 JOIN marketlens_import.external_who_batches b USING(scope_id,batch_id)
 JOIN marketlens_import.external_who_sources s ON s.sha256=c.source_sha256
 UNION ALL
 SELECT l.edition,l.root,c.region,c.realm,'',floor(extract(epoch FROM c.last_login_at)/86400)::integer
 FROM lineage l JOIN marketlens_import.ingest_guild_member_observations c ON c.source_game=l.edition AND c.identity_id=l.id
 UNION ALL
 SELECT l.edition,l.root,l.region,'',c.game,(t.stamp/86400)::integer
 FROM lineage l JOIN marketlens_import.ingest_seller_observations c ON c.source_game=l.edition AND c.identity_id=l.id
 CROSS JOIN LATERAL (VALUES(c.first_seen),(c.last_seen)) t(stamp)
 UNION ALL
 SELECT l.edition,l.root,l.region,'',c.game,(h.stamp/86400)::integer
 FROM lineage l JOIN marketlens_import.ingest_seller_observations c ON c.source_game=l.edition AND c.identity_id=l.id
 JOIN marketlens_import.ingest_seller_history h USING(source_game,game,owner,observed_at)
 )
 SELECT edition,root,region,wc.realm_key(realm),collection,min(day),
 coalesce(array_agg(DISTINCT day) FILTER(WHERE day >= $3::integer-59),'{}'::integer[])
 FROM facts WHERE day>0 AND day<=$3
 GROUP BY edition,root,region,wc.realm_key(realm),collection`, ed, ids, today)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[Key][]Evidence{}
	for rows.Next() {
		var k Key
		var region, realm, collection string
		var first int
		var days []int
		if err = rows.Scan(&k.Edition, &k.Identity, &region, &realm, &collection, &first, &days); err != nil {
			return nil, err
		}
		scopes := []Scope{{k.Edition, "edition", k.Edition}}
		if region != "" {
			scopes = append(scopes, Scope{k.Edition, "region", region})
			if realm != "" {
				scopes = append(scopes, Scope{k.Edition, "realm", region + ":" + realm})
			}
		}
		// Native activity has no census collection unless its source explicitly
		// supplies one. Never synthesize a guessed collection.
		if collection != "" {
			collection, err = canonicalCollection(collection, aliases)
			if err != nil {
				return nil, err
			}
			scopes = append(scopes, Scope{k.Edition, "collection", collection})
		}
		for _, scope := range scopes {
			out[k] = append(out[k], Evidence{Scope: scope, First: first, Days: days})
		}
	}
	return out, rows.Err()
}
