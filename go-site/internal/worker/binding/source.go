// Package binding walks immutable source key ranges once, then consumes only
// keyed exceptions. SQL identifiers below come exclusively from this registry.
package binding

import (
	"fmt"
	"strings"
)

type source struct{ keys, projection, joins string }

// Each projection yields region, name, realm, class, race, observed epoch,
// raw game, raw character key and an optional strong identity. Fetch and
// verification times are never inserted as activity.
var sources = map[string]source{
	"character_inspects": {"source_game,guid,captured_at",
		`coalesce(nullif(r.region,''),ci.region),p.name,p.realm,p.class_file,p.race,p.captured_at,p.game,p.character_key,NULL::bigint`,
		`LEFT JOIN marketlens_import.census_collection_realms r ON r.game=p.game AND r.source_game=p.source_game
		 LEFT JOIN marketlens_import.ingest_character_identity n ON (n.source_game,n.game,n.character_key)=(p.source_game,p.game,p.character_key)
		 LEFT JOIN wc.legacy_identity l ON (l.source_game,l.game,l.character_key)=(p.source_game,p.game,p.character_key)
		 LEFT JOIN wc.character_identity ci ON ci.id=coalesce(n.identity_id,l.id) AND ci.edition=p.source_game`},
	"character_armory_profiles": {"source_game,region,character_id",
		`p.region,p.name,p.realm_name,p.class_name,p.race_name,extract(epoch from p.last_login_at)::bigint,NULL,NULL,i.id`,
		`LEFT JOIN wc.character_identity i ON p.source_game<>'forever' AND p.character_id>0 AND (i.edition,i.region,i.armory_id)=(p.source_game,p.region,p.character_id)`},
	"external_verified_characters": {"region,name",
		`p.region,p.name,r.realm,p.class,p.race,extract(epoch from p.last_login_at)::bigint,NULL,NULL,f.identity_id`,
		`LEFT JOIN LATERAL (SELECT min(realm_name) realm FROM marketlens_import.census_collection_realms
 WHERE source_game='forever' AND region=p.region AND realm_id=p.realm_id_observed
 HAVING count(DISTINCT wc.realm_key(realm_name))=1) r ON true
 LEFT JOIN marketlens_import.forever_armory_profiles f ON (f.region,f.character_id)=(p.region,p.blizzard_character_id)
 AND p.blizzard_character_id>0 AND lower(f.full_name)=lower(p.name) AND lower(f.class_name)=lower(p.class)
 AND lower(f.race_name)=lower(p.race) AND f.last_login_at=p.last_login_at`},
	"forever_armory_profiles": {"region,character_id",
		`p.region,p.full_name,NULL,p.class_name,p.race_name,extract(epoch from p.last_login_at)::bigint,NULL,NULL,v.identity_id`,
		`LEFT JOIN marketlens_import.external_verified_characters v ON (v.region,v.name)=(p.region,p.full_name)
 AND v.blizzard_character_id=p.character_id AND p.character_id>0 AND lower(p.class_name)=lower(v.class)
 AND lower(p.race_name)=lower(v.race) AND lower(p.faction)=lower(v.faction)
 AND NOT EXISTS (SELECT FROM marketlens_import.armory_identity_collision z
   WHERE z.edition='forever' AND z.region=p.region AND z.public_id=p.public_id)`},
	"external_classicplus_characters": {"source_sha256,name",
		`s.region,p.name,s.realm_name,p.class_raw,p.race_raw,(p.last_seen_day-date '1970-01-01')::bigint*86400,NULL,NULL,NULL::bigint`,
		`LEFT JOIN marketlens_import.external_classicplus_sources s ON s.sha256=p.source_sha256`},
	"external_who_sightings": {"scope_id,batch_id,name",
		`s.region,p.name,s.realm_name,p.class,p.race,floor(extract(epoch from b.last_observed_at))::bigint,NULL,NULL,NULL::bigint`,
		`LEFT JOIN marketlens_import.external_who_sources s ON s.sha256=p.source_sha256 AND s.scope_id=p.scope_id
 LEFT JOIN marketlens_import.external_who_batches b ON (b.scope_id,b.batch_id)=(p.scope_id,p.batch_id) AND b.source_sha256=p.source_sha256`},
	"external_tw_characters": {"region,slug",
		`p.region,p.name,NULL,p.class,p.race,extract(epoch from p.last_seen)::bigint,NULL,NULL,NULL::bigint`, ""},
}

// Compare the native PK types (including bigint), never their text encoding.
func (s source) tuple(arg string) string {
	return s.tupleFrom(arg, 0)
}
func (s source) tupleFrom(arg string, offset int) string {
	a := strings.Split(s.keys, ",")
	for i, k := range a {
		cast := ""
		if k == "captured_at" || k == "character_id" {
			cast = "::bigint"
		}
		a[i] = fmt.Sprintf("(%s::text[])[%d]%s", arg, i+1, cast)
	}
	return "(" + strings.Join(a[offset:], ",") + ")"
}
func (s source) key() string {
	return "ARRAY[" + strings.ReplaceAll(s.keys, ",", "::text,") + "::text]"
}
func (s source) order() string { return strings.ReplaceAll(s.keys, ",", " DESC,") + " DESC" }
func (s source) page(src string, after, live bool) string {
	pred := "(" + s.keys + ")<=" + s.tuple("$1")
	if after {
		pred += " AND (" + s.keys + ")>" + s.tuple("$3")
	}
	if live {
		pred = "(" + s.keys + ")=" + s.tuple("$1")
	}
	// Keep joins outside the ordered page. Lock source before touching the
	// exception row, matching the producer's lock order.
	return "WITH page AS MATERIALIZED (SELECT " + s.key() + " AS pk,x.* FROM marketlens_import." + src +
		" x WHERE " + pred + " ORDER BY " + s.keys + " LIMIT $2 FOR UPDATE) SELECT p.pk,p.identity_id," + s.projection +
		" FROM page p " + s.joins + " ORDER BY p." + strings.ReplaceAll(s.keys, ",", ",p.")
}
