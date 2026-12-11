// Package foreverpulse imports isolated verified and reviewed /who evidence.
package foreverpulse

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"github.com/jackc/pgx/v5"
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

const VerifiedKind = "foreverpulse_verified_v1"
const WhoKind = "foreverpulse_who_v1"

func epoch(v any) (*time.Time, error) {
	if v == nil {
		return nil, nil
	}
	var n int64
	switch v := v.(type) {
	case json.Number:
		i, e := v.Int64()
		if e != nil {
			return nil, e
		}
		n = i
	case string:
		i, e := strconv.ParseInt(v, 10, 64)
		if e != nil {
			return nil, e
		}
		n = i
	default:
		return nil, fmt.Errorf("invalid external timestamp")
	}
	var t time.Time
	if n > 100000000000 {
		t = time.UnixMilli(n).UTC()
	} else {
		t = time.Unix(n, 0).UTC()
	}
	return &t, nil
}

type verified struct {
	row map[string]any
	at  time.Time
}

func PrepareVerified(_ context.Context, in staging.Submission) ([]ingest.Apply, error) {
	if in.Edition != "forever" {
		return nil, fmt.Errorf("verified edition must be Forever")
	}
	digest := staging.Hash(in.Payload)
	rows := []verified{}
	seen := map[string]bool{}
	scan := bufio.NewScanner(bytes.NewReader(in.Payload))
	scan.Buffer(make([]byte, 64<<10), 1<<20)
	var first, last time.Time
	for scan.Scan() {
		if len(bytes.TrimSpace(scan.Bytes())) == 0 {
			continue
		}
		r, err := source.Object(scan.Bytes())
		if err != nil {
			return nil, err
		}
		for _, k := range []string{"name", "region", "ruleset", "faction", "race", "class", "level", "guild", "guild_id", "blizzard_character_id", "last_login_utc", "realm_id_observed", "forever_pulse_id", "verified_at_utc"} {
			if _, ok := r[k]; !ok {
				return nil, fmt.Errorf("missing verified field %s", k)
			}
		}
		region := map[string]string{"US": "us", "EU": "eu", "KR": "kr"}[source.Text(r["region"])]
		name := strings.Join(strings.Fields(source.Text(r["name"])), " ")
		level := source.Int(r["level"])
		ruleset, faction, race, class := source.Text(r["ruleset"]), source.Text(r["faction"]), source.Text(r["race"]), source.Text(r["class"])
		if region == "" || name == "" || level < 1 || level > 90 || !member(ruleset, []string{"Normal", "PvP", "Roleplay", "Roleplay PvP"}) || !member(faction, []string{"Alliance", "Horde"}) || !member(class, []string{"Warrior", "Paladin", "Hunter", "Rogue", "Priest", "Shaman", "Mage", "Warlock", "Druid"}) || (!member(race, []string{"Human", "Dwarf", "Night Elf", "Gnome", "Orc", "Undead", "Tauren", "Troll"}) && !strings.HasSuffix(race, "Skyborne")) {
			return nil, fmt.Errorf("invalid verified identity attributes")
		}
		if (r["guild"] == nil) != (r["guild_id"] == nil) || (r["guild"] != nil && (strings.TrimSpace(source.Text(r["guild"])) == "" || source.Int(r["guild_id"]) == 0)) {
			return nil, fmt.Errorf("inconsistent verified guild")
		}
		key := region + ":" + strings.ToLower(name)
		if seen[key] {
			return nil, fmt.Errorf("duplicate verified name")
		}
		seen[key] = true
		at, err := epoch(r["verified_at_utc"])
		if err != nil || at == nil {
			return nil, fmt.Errorf("missing verified timestamp")
		}
		login, err := epoch(r["last_login_utc"])
		if err != nil {
			return nil, err
		}
		if first.IsZero() || at.Before(first) {
			first = *at
		}
		if at.After(last) {
			last = *at
		}
		row := map[string]any{"region": region, "name": name, "ruleset": ruleset, "faction": faction, "race": race, "class": class, "level": level, "guild": r["guild"], "guild_id": r["guild_id"], "blizzard_character_id": r["blizzard_character_id"], "last_login_at": login, "realm_id_observed": r["realm_id_observed"], "forever_pulse_id": r["forever_pulse_id"], "verified_at": *at, "source_sha256": digest}
		rows = append(rows, verified{row, *at})
	}
	if err := scan.Err(); err != nil {
		return nil, err
	}
	if len(rows) == 0 || len(rows) > 500000 {
		return nil, fmt.Errorf("verified source row budget")
	}
	sort.Slice(rows, func(i, j int) bool {
		return source.Text(rows[i].row["region"])+source.Text(rows[i].row["name"]) < source.Text(rows[j].row["region"])+source.Text(rows[j].row["name"])
	})
	plans := []ingest.Apply{func(ctx context.Context, tx pgx.Tx) (int64, error) {
		_, err := tx.Exec(ctx, `INSERT INTO marketlens_import.external_verified_sources(sha256,source,method,row_count,verified_from,verified_to) VALUES($1,'forever-pulse.com character directory','blizzard profile-forever name+race+class+faction match; ruleset = observed realm type',$2,$3,$4) ON CONFLICT DO NOTHING`, digest, len(rows), first, last)
		return 0, err
	}}
	for start := 0; start < len(rows); start += 100 {
		end := min(start+100, len(rows))
		batch := rows[start:end]
		plans = append(plans, func(ctx context.Context, tx pgx.Tx) (int64, error) {
			inputs := make([]identity.Character, len(batch))
			for i, r := range batch {
				inputs[i] = identity.Character{Edition: "forever", Region: source.Text(r.row["region"]), Name: source.Text(r.row["name"])}
			}
			ids, err := identity.ResolveCharacters(ctx, tx, inputs)
			if err != nil {
				return 0, err
			}
			var changed int64
			var activity, listed source.Activity
			keys := []string{}
			for i, r := range batch {
				var oldID int64
				var oldAt time.Time
				err = tx.QueryRow(ctx, `SELECT blizzard_character_id,verified_at FROM marketlens_import.external_verified_characters WHERE region=$1 AND name=$2 FOR UPDATE`, r.row["region"], r.row["name"]).Scan(&oldID, &oldAt)
				if err != nil && err != pgx.ErrNoRows {
					return 0, err
				}
				if err == nil {
					if !r.at.After(oldAt) {
						continue
					}
					if oldID != source.Int(r.row["blizzard_character_id"]) && !in.ReplaceReusedNames {
						return 0, fmt.Errorf("verified name reuse requires explicit replacement context")
					}
				}
				r.row["identity_id"] = ids[i]
				n, err := source.Upsert(ctx, tx, "external_verified_characters", []string{"region", "name"}, r.row, "excluded.verified_at>external_verified_characters.verified_at")
				if err != nil {
					return 0, err
				}
				changed += n
				if n > 0 {
					if login, ok := r.row["last_login_at"].(*time.Time); ok {
						activity.Time(ids[i], login)
					}
					listed.Add(ids[i], r.at.Unix())
					keys = append(keys, strconv.FormatInt(ids[i], 10))
				}
			}
			if err := activity.Record(ctx, tx, "forever", true); err != nil {
				return 0, err
			}
			if err := listed.Record(ctx, tx, "forever", false); err != nil {
				return 0, err
			}
			return changed, feed.Emit(ctx, tx, "character", "forever", keys)
		})
	}
	plans = append(plans, func(ctx context.Context, tx pgx.Tx) (int64, error) {
		_, err := tx.Exec(ctx, `INSERT INTO marketlens_import.local_source_files(sha256,relative_path,source_modified_utc,bytes) VALUES($1,$2,$3,$4) ON CONFLICT DO NOTHING`, digest, "external/foreverpulse-verified-"+digest[:12]+"/"+in.Filename, last.Format(time.RFC3339), len(in.Payload))
		return 0, err
	})
	return plans, nil
}
func member(s string, values []string) bool {
	for _, v := range values {
		if s == v {
			return true
		}
	}
	return false
}
