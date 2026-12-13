package binding

import (
	"context"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"
	"wowcensus.io/go-site/internal/worker/sched"
)

// A bounded read-only key page precedes any source locks. This is important
// for large already-bound prefixes and sparse activity. Never SKIP LOCKED
// past a cursor: a lock timeout rolls the page and its checkpoint back.
var activity = map[string]string{
	"character_inspects":              "date '1970-01-01'+(captured_at/86400)::int",
	"character_armory_profiles":       "(last_login_at AT TIME ZONE 'UTC')::date",
	"forever_armory_profiles":         "(last_login_at AT TIME ZONE 'UTC')::date",
	"external_verified_characters":    "(last_login_at AT TIME ZONE 'UTC')::date",
	"external_tw_characters":          "(greatest(first_seen,last_seen) AT TIME ZONE 'UTC')::date",
	"external_classicplus_characters": "last_seen_day",
	"external_who_sightings":          "(SELECT (b.last_observed_at AT TIME ZONE 'UTC')::date FROM marketlens_import.external_who_batches b WHERE (b.scope_id,b.batch_id)=(x.scope_id,x.batch_id))",
}

func scopeFilter(src string) string {
	if src == "character_armory_profiles" || src == "character_inspects" {
		return "source_game=$1"
	}
	return "$1::text='forever'"
}

// Substitute column references, never source values. LATERAL keeps the
// identity probes indexed while the update, quarantine and audit operate
// on whole sets. Single-key change capture retains the scalar reference.
func batchSQL(src string, after bool) string {
	s := sources[src]
	cand := strings.NewReplacer("$12", "f.pk", "$11", "$4::text", "$10", "$5::boolean",
		"$1", "$1::text", "$2", "f.nm", "$3", "f.rg", "$4", "f.rl", "$5", "f.cls", "$6", "f.race",
		"$7", "f.game", "$8", "f.raw", "$9", "f.stamp").Replace(candidates)
	// PG16 can walk the whole edition prefix on every page if the
	// equality-constrained leading column also occurs in the row bounds.
	// Keep full keys in checkpoints and in all point lookups.
	keys, offset := s.keys, 0
	if strings.HasPrefix(keys, "source_game,") {
		keys, offset = strings.TrimPrefix(keys, "source_game,"), 1
	}
	cursor := ""
	if after {
		cursor = " AND (" + keys + ")>" + s.tupleFrom("$6", offset)
	}
	return `WITH rawkeys AS MATERIALIZED (
 SELECT ` + s.key() + ` pk, identity_id IS NULL AND (` + activity[src] + `) BETWEEN l.asof-59 AND l.asof eligible,
 row_number() OVER(ORDER BY ` + s.keys + `) seq
 FROM marketlens_import.` + src + ` x CROSS JOIN (SELECT asof FROM wc.binding_slice WHERE src=$4 AND edition=$1) l
 WHERE ` + scopeFilter(src) + ` AND (` + keys + `)<=` + s.tupleFrom("$2", offset) + cursor + `
 ORDER BY ` + s.keys + ` LIMIT 1024
 ), picked AS MATERIALIZED (
 SELECT pk,seq FROM rawkeys r WHERE eligible AND NOT EXISTS(
 SELECT FROM wc.binding_review q WHERE q.src=$4 AND q.k=r.pk)
 ORDER BY seq LIMIT $3
 ), page AS MATERIALIZED (
 SELECT k.pk,x.* FROM picked k CROSS JOIN LATERAL (
 SELECT * FROM marketlens_import.` + src + ` x WHERE (` + s.keys + `)=` + s.tuple("k.pk") + `
 AND identity_id IS NULL LIMIT 1 FOR UPDATE) x
 ), facts(pk,region,name,realm,class,rc,stamp,g,rkey,strong) AS MATERIALIZED (
 SELECT p.pk,` + s.projection + ` FROM page p ` + s.joins + `
 ), normalized AS MATERIALIZED (
 SELECT pk,btrim(coalesce(region,'')) rg,btrim(name) nm,btrim(coalesce(realm,'')) rl,
 btrim(coalesce(class,'')) cls,btrim(coalesce(rc,'')) race,stamp,btrim(coalesce(g,'')) game,
 btrim(coalesce(rkey,'')) raw,strong FROM facts
 ), evidence AS MATERIALIZED (
 SELECT f.*, CASE WHEN rg='' THEN 'missing_region'
 WHEN strong IS NOT NULL THEN NULL WHEN rl='' OR cls='' OR coalesce(stamp,0)<=0 THEN 'missing_evidence'
 WHEN $4='character_inspects' AND (game='' OR raw='') THEN 'missing_key' END issue
 FROM normalized f
 ), resolved AS MATERIALIZED (
 SELECT f.pk,f.strong,coalesce(f.strong,m.owner) id,
 CASE WHEN f.issue IS NOT NULL THEN f.issue WHEN m.n>=33 OR m.owners>1 THEN 'ambiguous'
 WHEN f.strong IS NULL AND m.owner IS NULL THEN 'no_dated_match' END issue,f.rg
 FROM evidence f LEFT JOIN LATERAL (SELECT * FROM (` + cand + `) probe(n,owners,owner)
 WHERE f.issue IS NULL AND f.strong IS NULL OFFSET 0) m ON true
 ), decisions AS MATERIALIZED (
 SELECT r.pk,i.id,r.strong,coalesce(r.issue,CASE WHEN i.id IS NULL OR EXISTS(
 SELECT FROM wc.identity_event e WHERE e.entity='character' AND (e.id IN (r.id,i.id) OR e.other IN (r.id,i.id))
 AND e.kind IN ('name_moved','possible_duplicate')) THEN 'ambiguous' END) reason
 FROM resolved r LEFT JOIN wc.character_identity i ON i.id=wc.character_survivor(r.id)
 AND i.edition=$1 AND i.region=r.rg AND i.merged_into IS NULL
 AND ($4<>'character_armory_profiles' OR i.armory_id IS NULL OR i.armory_id::text=r.pk[3])
 ), changed AS (
 UPDATE marketlens_import.` + src + ` x SET identity_id=d.id FROM decisions d
 WHERE d.reason IS NULL AND x.identity_id IS NULL AND (` + s.keys + `)=` + s.tuple("d.pk") + `
 RETURNING d.pk,d.id,d.strong
 ), audit AS (
 INSERT INTO wc.binding_applied(src,k,identity_id,evidence)
 SELECT $4,pk,id,CASE WHEN strong IS NULL THEN 'dated_census' ELSE 'source_id' END FROM changed
 ON CONFLICT(src,k) DO UPDATE SET identity_id=excluded.identity_id,evidence=excluded.evidence,applied_at=excluded.applied_at
 ), quarantine AS (
 INSERT INTO wc.binding_review(src,k,edition,reason)
 SELECT $4,pk,$1,reason FROM decisions WHERE reason IS NOT NULL ON CONFLICT DO NOTHING
 )
 SELECT CASE WHEN (SELECT count(*) FROM picked)=$3 THEN (SELECT pk FROM picked ORDER BY seq DESC LIMIT 1)
 ELSE (SELECT pk FROM rawkeys ORDER BY seq DESC LIMIT 1) END,
 (SELECT count(*) FROM rawkeys)<1024 AND (SELECT count(*) FROM picked)<$3,
 count(*),(SELECT count(*) FROM changed),count(*) FILTER(WHERE reason='ambiguous'),
 count(*) FILTER(WHERE reason IS NOT NULL AND reason<>'ambiguous') FROM decisions`
}

func historyPage(ctx context.Context, tx pgx.Tx, limit int) (Result, error) {
	var r Result
	// One Armory binding fans out to multiple serving consumers. Pause
	// historical writes before the generic two-minute feed guard trips.
	// Changed keys have already been given first refusal by Step.
	var lag bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT FROM wc.feed_pending
	 WHERE consumer NOT IN ('census_collections','rolling_activity') LIMIT 1 OFFSET 511)`).Scan(&lag); err != nil {
		return r, err
	}
	if lag {
		return r, fmt.Errorf("%w: foreground queue at least 512", sched.ErrDeferred)
	}
	var ed string
	var pos, high []string
	err := tx.QueryRow(ctx, `SELECT src,edition,pos,high_key FROM wc.binding_slice s
 WHERE enabled AND NOT done AND need60>0 AND NOT EXISTS(
 SELECT FROM wc.census_collection_cursor c WHERE c.edition=s.edition)
 AND (src<>'forever_armory_profiles' OR NOT EXISTS(SELECT FROM wc.binding_slice v
 WHERE v.src='external_verified_characters' AND v.edition=s.edition AND v.enabled AND v.need60>0 AND NOT v.done))
 ORDER BY (need7>0) DESC,(need30>0) DESC,
 touched NULLS FIRST,src,edition LIMIT 1 FOR UPDATE`).Scan(&r.Source, &ed, &pos, &high)
	if err == pgx.ErrNoRows {
		var blocked bool
		if err = tx.QueryRow(ctx, "SELECT EXISTS(SELECT FROM wc.binding_slice WHERE enabled AND NOT done AND need60>0)").Scan(&blocked); err != nil {
			return r, err
		}
		if blocked {
			return r, fmt.Errorf("%w: remaining editions reconciling", sched.ErrDeferred)
		}
		return r, nil
	}
	if err != nil {
		return r, err
	}
	src := r.Source
	r.Lane = "recent/" + ed
	s, ok := sources[src]
	if !ok {
		return r, fmt.Errorf("unknown source %q", src)
	}
	if high == nil {
		err = tx.QueryRow(ctx, "SELECT "+s.key()+" FROM marketlens_import."+src+" WHERE "+scopeFilter(src)+" ORDER BY "+s.order()+" LIMIT 1", ed).Scan(&high)
		if err != nil && err != pgx.ErrNoRows {
			return r, err
		}
	}
	done := high == nil
	if !done {
		args := []any{ed, high, limit, src, src == "external_classicplus_characters" || src == "external_who_sightings"}
		if pos != nil {
			args = append(args, pos)
		}
		var next []string
		err = tx.QueryRow(ctx, batchSQL(src, pos != nil), args...).Scan(&next, &done, &r.Examined, &r.Bound, &r.Ambiguous, &r.Unresolved)
		if err != nil {
			return r, fmt.Errorf("batch %s: %w", r.Lane, err)
		}
		if next != nil {
			pos = next
		}
		if r.Examined != r.Bound+r.Ambiguous+r.Unresolved {
			return r, fmt.Errorf("binding write mismatch")
		}
	}
	_, err = tx.Exec(ctx, `UPDATE wc.binding_slice SET pos=$3,high_key=$4,done=$5,examined=examined+$6,
 bound=bound+$7,ambiguous=ambiguous+$8,unresolved=unresolved+$9,touched=clock_timestamp()
 WHERE src=$1 AND edition=$2`, src, ed, pos, high, done, r.Examined, r.Bound, r.Ambiguous, r.Unresolved)
	return r, err
}
