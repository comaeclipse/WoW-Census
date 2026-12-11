// Package tw imports the retained Taiwan character export without census reconciliation.
package tw

import (
	"context"
	"encoding/csv"
	"errors"
	"fmt"
	"github.com/jackc/pgx/v5"
	"io"
	"sort"
	"strconv"
	"strings"
	"time"
	"wowcensus.io/go-site/internal/ingest"
	"wowcensus.io/go-site/internal/ingest/source"
	"wowcensus.io/go-site/internal/ingest/staging"
	"wowcensus.io/go-site/internal/worker/feed"
	"wowcensus.io/go-site/internal/worker/identity"
)

const Kind = "tw_characters_csv_v1"

type row struct {
	slug, name                  string
	level, item, honor          *int
	race, class, faction, guild *string
	first, last                 *time.Time
}

func text(v string) *string {
	v = strings.TrimSpace(v)
	if v == "" {
		return nil
	}
	return &v
}
func integer(v string) (*int, error) {
	v = strings.TrimSpace(v)
	if v == "" {
		return nil, nil
	}
	n, e := strconv.ParseInt(v, 10, 32)
	x := int(n)
	return &x, e
}
func stamp(v string) *time.Time {
	v = strings.TrimSpace(v)
	for _, layout := range []string{"2006-01-02 15:04", "2006-01-02 15:04:05", time.RFC3339Nano, "2006-01-02T15:04:05"} {
		if t, e := time.Parse(layout, v); e == nil {
			t = time.Date(t.Year(), t.Month(), t.Day(), t.Hour(), t.Minute(), t.Second(), t.Nanosecond(), time.UTC)
			return &t
		}
	}
	return nil
}
func maximum(a, b *int) *int {
	if b != nil && (a == nil || *b > *a) {
		return b
	}
	return a
}
func decode(raw []byte) ([]row, error) {
	r := csv.NewReader(strings.NewReader(strings.TrimPrefix(string(raw), "\ufeff")))
	header, e := r.Read()
	if e != nil {
		return nil, e
	}
	cols := map[string]int{}
	for i, k := range header {
		if _, ok := cols[k]; ok {
			return nil, fmt.Errorf("duplicate CSV column")
		}
		cols[k] = i
	}
	for _, k := range []string{"slug", "name", "level", "race", "class", "faction", "guild", "itemLevel", "honorableKills", "first_seen", "last_seen"} {
		if _, ok := cols[k]; !ok {
			return nil, fmt.Errorf("missing CSV column %s", k)
		}
	}
	rows := map[string]row{}
	names := map[string]string{}
	for {
		fields, e := r.Read()
		if e == io.EOF {
			break
		}
		if e != nil {
			return nil, e
		}
		get := func(k string) string { return strings.TrimSpace(fields[cols[k]]) }
		v := row{slug: get("slug"), name: get("name"), race: text(get("race")), class: text(get("class")), faction: text(get("faction")), guild: text(get("guild")), first: stamp(get("first_seen")), last: stamp(get("last_seen"))}
		if v.slug == "" || v.name == "" {
			continue
		}
		if len(v.name) > 200 || len(v.slug) > 300 {
			return nil, fmt.Errorf("oversized Taiwan name")
		}
		for k, dest := range map[string]**int{"level": &v.level, "itemLevel": &v.item, "honorableKills": &v.honor} {
			n, e := integer(get(k))
			if e != nil {
				return nil, e
			}
			*dest = n
		}
		if old, ok := rows[v.slug]; ok {
			old.level = maximum(old.level, v.level)
			old.item = maximum(old.item, v.item)
			old.honor = maximum(old.honor, v.honor)
			if v.race != nil {
				old.race = v.race
			}
			if v.class != nil {
				old.class = v.class
			}
			if v.faction != nil {
				old.faction = v.faction
			}
			if v.guild != nil {
				old.guild = v.guild
			}
			if v.first != nil && (old.first == nil || v.first.Before(*old.first)) {
				old.first = v.first
			}
			if v.last != nil && (old.last == nil || v.last.After(*old.last)) {
				old.last = v.last
			}
			v = old
		}
		fold := strings.ToLower(v.name)
		if slug, ok := names[fold]; ok && slug != v.slug {
			return nil, fmt.Errorf("conflicting Taiwan name slugs")
		}
		names[fold] = v.slug
		rows[v.slug] = v
	}
	keys := []string{}
	for k := range rows {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	out := make([]row, 0, len(keys))
	for _, k := range keys {
		out = append(out, rows[k])
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("empty Taiwan CSV")
	}
	return out, nil
}
func Prepare(_ context.Context, in staging.Submission) ([]ingest.Apply, error) {
	if in.Edition != "forever" || in.Region != "tw" {
		return nil, fmt.Errorf("taiwan export requires Forever tw provenance")
	}
	rows, e := decode(in.Payload)
	if e != nil {
		return nil, e
	}
	digest := staging.Hash(in.Payload)
	plans := []ingest.Apply{func(ctx context.Context, tx pgx.Tx) (int64, error) {
		_, e := tx.Exec(ctx, `INSERT INTO marketlens_import.local_source_files(sha256,relative_path,source_modified_utc,bytes) VALUES($1,$2,$3,$4) ON CONFLICT DO NOTHING`, digest, "external/tw/"+in.Filename, in.UploadedAt.UTC().Format(time.RFC3339Nano), len(in.Payload))
		return 0, e
	}}
	for start := 0; start < len(rows); start += 100 {
		batch := rows[start:min(start+100, len(rows))]
		plans = append(plans, func(ctx context.Context, tx pgx.Tx) (int64, error) {
			inputs := make([]identity.Character, len(batch))
			for i, r := range batch {
				// The legacy upsert preserves the first name for a slug, even
				// when a later export changes its display name.
				name := r.name
				err := tx.QueryRow(ctx, `SELECT name FROM marketlens_import.external_tw_characters WHERE region='tw' AND slug=$1`, r.slug).Scan(&name)
				if err != nil && !errors.Is(err, pgx.ErrNoRows) {
					return 0, err
				}
				if errors.Is(err, pgx.ErrNoRows) {
					name = r.name
				}
				inputs[i] = identity.Character{Edition: "forever", Region: "tw", Name: name}
			}
			ids, e := identity.ResolveCharacters(ctx, tx, inputs)
			if e != nil {
				return 0, e
			}
			var changed int64
			var activity source.Activity
			keys := []string{}
			for i, r := range batch {
				tag, e := tx.Exec(ctx, `INSERT INTO marketlens_import.external_tw_characters AS t(region,slug,name,level,race,class,faction,guild,item_level,honorable_kills,first_seen,last_seen,source_sha256,identity_id)
 VALUES('tw',$1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13)
 ON CONFLICT(region,slug) DO UPDATE SET
 level=GREATEST(t.level,excluded.level),race=COALESCE(excluded.race,t.race),class=COALESCE(excluded.class,t.class),faction=COALESCE(excluded.faction,t.faction),guild=COALESCE(excluded.guild,t.guild),item_level=GREATEST(t.item_level,excluded.item_level),honorable_kills=GREATEST(t.honorable_kills,excluded.honorable_kills),first_seen=LEAST(t.first_seen,excluded.first_seen),last_seen=GREATEST(t.last_seen,excluded.last_seen),source_sha256=excluded.source_sha256,identity_id=excluded.identity_id,imported_at=now()
 WHERE (t.level,t.race,t.class,t.faction,t.guild,t.item_level,t.honorable_kills,t.first_seen,t.last_seen,t.source_sha256,t.identity_id)
 IS DISTINCT FROM (GREATEST(t.level,excluded.level),COALESCE(excluded.race,t.race),COALESCE(excluded.class,t.class),COALESCE(excluded.faction,t.faction),COALESCE(excluded.guild,t.guild),GREATEST(t.item_level,excluded.item_level),GREATEST(t.honorable_kills,excluded.honorable_kills),LEAST(t.first_seen,excluded.first_seen),GREATEST(t.last_seen,excluded.last_seen),excluded.source_sha256,excluded.identity_id)`, r.slug, r.name, r.level, r.race, r.class, r.faction, r.guild, r.item, r.honor, r.first, r.last, digest, ids[i])
				if e != nil {
					return 0, e
				}
				if e = ingest.EnqueueArmory(ctx, tx, "forever", "tw", "", r.name); e != nil {
					return 0, e
				}
				if tag.RowsAffected() > 0 {
					activity.Time(ids[i], r.first)
					activity.Time(ids[i], r.last)
					changed++
					keys = append(keys, strconv.FormatInt(ids[i], 10))
				}
			}
			if err := activity.Record(ctx, tx, "forever", true); err != nil {
				return 0, err
			}
			return changed, feed.Emit(ctx, tx, "character", "forever", keys)
		})
	}
	return plans, nil
}
