package binding

import (
	"context"
	"strings"

	"github.com/jackc/pgx/v5"
)

type record struct {
	key                              []string
	bound                            *int64
	region, name, realm, class, race *string
	stamp                            *int64
	game, raw                        *string
	strong                           *int64
}

func str(s *string) string {
	if s == nil {
		return ""
	}
	return strings.TrimSpace(*s)
}
func edition(src string, k []string) string {
	if src == "character_inspects" || src == "character_armory_profiles" {
		return k[0]
	}
	return "forever"
}

// No writes to character_name: replaying a historical profile must never
// claim a current name. Require a retained, dated census observation on
// the same realm with matching class and race, or an explicit raw key.
// Limit the name probe before filtering; saturation means ambiguous.
const candidates = `WITH RECURSIVE matches AS MATERIALIZED (
 SELECT c.game,c.source_game,c.character_key,c.realm,c.class,c.class_file,c.race,c.first_seen,c.last_seen
 FROM marketlens_import.characters c
 WHERE c.source_game=$1 AND lower(c.name)=lower($2) AND ($7='' OR (c.game,c.character_key)=($7,$8))
 ORDER BY c.last_seen DESC LIMIT 33
), aliases AS (
 SELECT DISTINCT game,game target,ARRAY[game] path FROM matches
 UNION ALL SELECT a.game,b.alias,a.path||b.alias FROM aliases a
 JOIN wc.collection_alias b ON b.old_game=a.target WHERE b.alias<>a.target AND NOT b.alias=ANY(a.path) AND cardinality(a.path)<16
), terminal AS (
 SELECT a.* FROM aliases a WHERE NOT EXISTS(SELECT FROM wc.collection_alias b WHERE b.old_game=a.target AND b.alias<>a.target)
), owners AS (
 SELECT DISTINCT wc.character_survivor(coalesce(n.identity_id,l.id)) id
 FROM matches c JOIN terminal a USING(game)
 LEFT JOIN marketlens_import.ingest_character_identity n USING(game,source_game,character_key)
 LEFT JOIN wc.legacy_identity l USING(game,source_game,character_key)
 LEFT JOIN marketlens_import.census_collection_realms r ON r.game=a.target AND r.source_game=c.source_game
 WHERE ((r.region=$3 AND wc.realm_key(r.realm_name)=wc.realm_key($4))
 OR (r.game IS NULL AND $7<>'' AND $6<>'' AND a.game=a.target)
 OR (r.game IS NULL AND $11='character_armory_profiles' AND $1<>'forever'
     AND a.target IN ('realm:'||$3||':'||$1||':'||c.realm||'-Alliance',
                      'realm:'||$3||':'||$1||':'||c.realm||'-Horde')))
 AND ($11<>'external_who_sightings' OR EXISTS(
   SELECT FROM marketlens_import.external_who_sightings w
   JOIN marketlens_import.external_who_sources s ON s.sha256=w.source_sha256
   WHERE (w.scope_id,w.batch_id,w.name)=(($12::text[])[1],($12::text[])[2],($12::text[])[3])
    AND s.realm_id=r.realm_id AND s.region=r.region AND right(c.game,length(s.faction)+1)='-'||s.faction))
 AND wc.realm_key(c.realm)=wc.realm_key($4) AND wc.realm_key($4)<>''
 AND (lower(c.class_file)=lower($5) OR lower(c.class)=lower($5))
 AND ($6='' OR lower(c.race)=lower($6))
 AND coalesce(n.identity_id,l.id) IS NOT NULL
 AND (($7<>'' AND c.game=$7 AND c.character_key=$8 AND $9 BETWEEN c.first_seen AND c.last_seen)
 OR ($7='' AND $6<>'' AND (c.first_seen=$9 OR c.last_seen=$9 OR EXISTS(
 SELECT FROM marketlens_import.character_observations o WHERE (o.game,o.source_game,o.character_key,o.day)=
 (c.game,c.source_game,c.character_key,($9::bigint/86400)::int) AND ($10 OR o.first_seen=$9 OR o.last_seen=$9))))))
 SELECT (SELECT count(*) FROM matches),count(*),min(id) FROM owners`

func resolve(ctx context.Context, tx pgx.Tx, src string, r record) (int64, string, error) {
	ed, region := edition(src, r.key), str(r.region)
	if region == "" {
		return 0, "missing_region", nil
	}
	id := r.strong
	if id == nil {
		if str(r.realm) == "" || str(r.class) == "" || r.stamp == nil || *r.stamp <= 0 {
			return 0, "missing_evidence", nil
		}
		if src == "character_inspects" && (str(r.game) == "" || str(r.raw) == "") {
			return 0, "missing_key", nil
		}
		var n, owners int
		dayProof := src == "external_classicplus_characters" || src == "external_who_sightings"
		err := tx.QueryRow(ctx, candidates, ed, str(r.name), region, str(r.realm), str(r.class), str(r.race), str(r.game), str(r.raw), *r.stamp, dayProof, src, r.key).Scan(&n, &owners, &id)
		if err != nil {
			return 0, "", err
		}
		if n >= 33 || owners > 1 {
			return 0, "ambiguous", nil
		}
		if id == nil {
			return 0, "no_dated_match", nil
		}
	}
	var root int64
	var conflict bool
	err := tx.QueryRow(ctx, `SELECT i.id,EXISTS(SELECT FROM wc.identity_event e WHERE e.entity='character'
 AND (e.id IN ($1,i.id) OR e.other IN ($1,i.id)) AND e.kind IN ('name_moved','possible_duplicate'))
 FROM wc.character_identity i WHERE i.id=wc.character_survivor($1) AND i.edition=$2 AND i.region=$3 AND i.merged_into IS NULL
 AND ($4='' OR i.armory_id IS NULL OR i.armory_id::text=$4)`, *id, ed, region, armoryKey(src, r.key)).Scan(&root, &conflict)
	if err == pgx.ErrNoRows || conflict {
		return 0, "ambiguous", nil
	}
	return root, "", err
}

func armoryKey(src string, k []string) string {
	if src == "character_armory_profiles" {
		return k[2]
	}
	return ""
}
