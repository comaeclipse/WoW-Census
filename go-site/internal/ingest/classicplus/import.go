// Package classicplus retains ClassicPlus day-precision evidence separately from /who.
package classicplus

import (
	"context"
	"fmt"
	"github.com/jackc/pgx/v5"
	"sort"
	"strconv"
	"strings"
	"time"
	"wowcensus.io/go-site/internal/ingest"
	"wowcensus.io/go-site/internal/ingest/savedlua"

	"wowcensus.io/go-site/internal/ingest/source"
	"wowcensus.io/go-site/internal/ingest/staging"
	"wowcensus.io/go-site/internal/worker/feed"
	"wowcensus.io/go-site/internal/worker/identity"
)

const Kind = "classicplus_v1"

type row struct {
	Name, Race, Class, Guild, Day, Surname string
	Level, ID, Seen                        int64
}
type bucket struct {
	Region, Realm, Ruleset, Faction string
	RealmID                         int64
	Rows                            []row
	First, Last                     string
	Times                           int
}

func t(v any) savedlua.Table { return savedlua.T(v) }
func s(v any) string         { return savedlua.S(v) }
func n(v any) int64          { return savedlua.N(v) }
func keys(m savedlua.Table) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}
func Decode(payload []byte) (savedlua.Table, []bucket, error) {
	g, err := savedlua.Parse(payload)
	if err != nil {
		return nil, nil, err
	}
	db := t(g["ClassicPlus_Database"])
	info := t(db["Info"])
	packed := t(db["Packed"])
	realms := t(packed["realms"])
	defs := t(db["Realms"])
	saved := n(info["SavedAt"])
	if s(info["LogVer"]) != "2.13.0" || s(info["DataFormat"]) != "0.8" || n(packed["format"]) != 1 || saved <= 0 || len(realms) == 0 {
		return nil, nil, fmt.Errorf("unsupported ClassicPlus format")
	}
	savedDay := time.Unix(saved, 0).UTC().Format("2006-01-02")
	named, aliases := []string{}, map[string][]string{}
	for _, key := range keys(realms) {
		if strings.HasSuffix(key, "_") {
			continue
		}
		named = append(named, key)
	}
	for _, key := range keys(realms) {
		if !strings.HasSuffix(key, "_") {
			continue
		}
		rid, e := strconv.ParseInt(strings.TrimSuffix(key, "_"), 10, 64)
		if e != nil {
			return nil, nil, e
		}
		matches := []string{}
		for _, name := range named {
			if strings.HasPrefix(name, key) && n(t(defs[name])["id"]) == rid {
				matches = append(matches, name)
			}
		}
		if len(matches) != 1 || n(t(defs[key])["id"]) != rid || s(t(defs[key])["region"]) != s(t(defs[matches[0]])["region"]) {
			return nil, nil, fmt.Errorf("nameless realm has no unique region-matched alias")
		}
		aliases[matches[0]] = append(aliases[matches[0]], key)
	}
	out := []bucket{}
	for _, key := range named {
		def := t(defs[key])
		idPart, name, ok := strings.Cut(key, "_")
		id, e := strconv.ParseInt(idPart, 10, 64)
		regionParts := strings.Split(s(def["region"]), "/")
		if !ok || e != nil || id != n(def["id"]) || name != s(def["name"]) || len(regionParts) < 2 {
			return nil, nil, fmt.Errorf("inconsistent ClassicPlus realm")
		}
		region := regionParts[1]
		if (region != "us" && region != "eu" && region != "kr") || strings.ToLower(s(info["LoginServer"])) != region {
			return nil, nil, fmt.Errorf("ClassicPlus region provenance conflict")
		}
		sources := append([]string{key}, aliases[key]...)
		factions := map[string]bool{}
		for _, source := range sources {
			for faction := range t(realms[source]) {
				if faction != "Alliance" && faction != "Horde" {
					return nil, nil, fmt.Errorf("unexpected ClassicPlus faction")
				}
				factions[faction] = true
			}
		}
		fs := []string{}
		for f := range factions {
			fs = append(fs, f)
		}
		sort.Strings(fs)
		for _, faction := range fs {
			b := bucket{Region: region, Realm: name, Ruleset: s(def["ruleset"]), RealmID: id, Faction: faction, Times: len(t(t(t(db["TimesPlus"])[key])[faction]))}
			byName := map[string]row{}
			for _, sourceKey := range sources {
				seen := map[string]bool{}
				races := t(t(realms[sourceKey])[faction])
				for _, race := range keys(races) {
					classes := t(races[race])
					for _, class := range keys(classes) {
						for _, group := range keys(t(classes[class])) {
							for _, record := range strings.Split(s(t(classes[class])[group]), ";") {
								if record == "" {
									continue
								}
								f := strings.Split(record, ",")
								if len(f) != 7 || f[0] == "" || !strings.HasPrefix(f[1], "n") || !strings.HasPrefix(f[2], "s") || !strings.HasPrefix(f[3], "s") || !strings.HasPrefix(f[4], "n") || !strings.HasPrefix(f[5], "n") || !strings.HasPrefix(f[6], "s") {
									return nil, nil, fmt.Errorf("malformed ClassicPlus record")
								}
								level, e := strconv.ParseInt(f[1][1:], 10, 64)
								if e != nil || level < 1 || level > 60 {
									return nil, nil, fmt.Errorf("invalid ClassicPlus level")
								}
								id, e := strconv.ParseInt(f[4][1:], 10, 64)
								if e != nil || id < 0 {
									return nil, nil, fmt.Errorf("invalid ClassicPlus id")
								}
								count, e := strconv.ParseInt(f[5][1:], 10, 64)
								if e != nil || count < 1 {
									return nil, nil, fmt.Errorf("invalid ClassicPlus sightings")
								}
								day := f[3][1:]
								if _, e = time.Parse("2006-01-02", day); e != nil || day > savedDay {
									return nil, nil, fmt.Errorf("invalid ClassicPlus day")
								}
								fold := strings.ToLower(f[0])
								if seen[fold] {
									return nil, nil, fmt.Errorf("duplicate ClassicPlus name")
								}
								seen[fold] = true
								r := row{f[0], race, class, f[2][1:], day, f[6][1:], level, id, count}
								old, exists := byName[fold]
								if !exists || r.Day > old.Day || (r.Day == old.Day && (r.Seen > old.Seen || r.Seen == old.Seen && r.Level > old.Level)) {
									byName[fold] = r
								}
							}
						}
					}
				}
			}
			if len(byName) == 0 {
				return nil, nil, fmt.Errorf("empty ClassicPlus faction")
			}
			names := []string{}
			for k := range byName {
				names = append(names, k)
			}
			sort.Strings(names)
			for _, k := range names {
				r := byName[k]
				b.Rows = append(b.Rows, r)
				if b.First == "" || r.Day < b.First {
					b.First = r.Day
				}
				if r.Day > b.Last {
					b.Last = r.Day
				}
			}
			out = append(out, b)
		}
	}
	if len(out) == 0 {
		return nil, nil, fmt.Errorf("empty ClassicPlus save")
	}
	return info, out, nil
}
func Prepare(_ context.Context, in staging.Submission) ([]ingest.Apply, error) {
	if in.Edition != "forever" {
		return nil, fmt.Errorf("ClassicPlus edition must be Forever")
	}
	info, buckets, err := Decode(in.Payload)
	if err != nil {
		return nil, err
	}
	fileHash := staging.Hash(in.Payload)
	realms := map[int64]bool{}
	for _, b := range buckets {
		realms[b.RealmID] = true
	}
	var plans []ingest.Apply
	for _, b := range buckets {
		digest := fileHash
		path := "external/classicplus/" + in.Filename
		if len(buckets) > 1 {
			suffix := b.Faction
			if len(realms) > 1 {
				suffix = b.Region + ":" + strconv.FormatInt(b.RealmID, 10) + ":" + suffix
			}
			digest = staging.Hash([]byte(fileHash + ":" + suffix))
			path += "#" + suffix
		}
		plans = append(plans, func(ctx context.Context, tx pgx.Tx) (int64, error) {
			for _, h := range []string{fileHash, digest} {
				if _, err := tx.Exec(ctx, `INSERT INTO marketlens_import.local_source_files(sha256,relative_path,source_modified_utc,bytes) VALUES($1,$2,$3,$4) ON CONFLICT DO NOTHING`, h, path, time.Unix(n(info["SavedAt"]), 0).UTC().Format(time.RFC3339), len(in.Payload)); err != nil {
					return 0, err
				}
			}
			_, err := tx.Exec(ctx, `INSERT INTO marketlens_import.external_classicplus_sources(sha256,version,data_format,saved_at,locale,region,realm_id,realm_name,ruleset,faction,character_rows,first_day,last_day,scan_passes,scan_times,archive_path) VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12::text::date,$13::text::date,$14,$15,$16) ON CONFLICT DO NOTHING`, digest, s(info["LogVer"]), s(info["DataFormat"]), time.Unix(n(info["SavedAt"]), 0), s(info["ClientLocale"]), b.Region, b.RealmID, b.Realm, b.Ruleset, b.Faction, len(b.Rows), b.First, b.Last, len(t(t(info["Scanner"])["Passes"])), b.Times, in.Filename)
			return 0, err
		})
		for start := 0; start < len(b.Rows); start += 100 {
			end := min(start+100, len(b.Rows))
			batch := b.Rows[start:end]
			plans = append(plans, func(ctx context.Context, tx pgx.Tx) (int64, error) {
				inputs := make([]identity.Character, len(batch))
				for i, r := range batch {
					name := r.Name
					if !strings.Contains(name, " ") && r.Surname != "" {
						name += " " + r.Surname
					}
					inputs[i] = identity.Character{Edition: "forever", Region: b.Region, Name: name}
				}
				ids, err := identity.ResolveCharacters(ctx, tx, inputs)
				if err != nil {
					return 0, err
				}
				var changed int64
				var activity source.Activity
				keys := []string{}
				for i, r := range batch {
					tag, err := tx.Exec(ctx, `INSERT INTO marketlens_import.external_classicplus_characters(source_sha256,name,race_raw,class_raw,level,guild,last_seen_day,source_character_id,seen_count,surname,identity_id) VALUES($1,$2,$3,$4,$5,$6,$7::text::date,$8,$9,$10,$11) ON CONFLICT DO NOTHING`, digest, r.Name, r.Race, r.Class, r.Level, r.Guild, r.Day, r.ID, r.Seen, r.Surname, ids[i])
					if err != nil {
						return 0, err
					}
					if tag.RowsAffected() > 0 {
						day, _ := time.Parse("2006-01-02", r.Day)
						activity.Add(ids[i], day.Unix())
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
	}
	return plans, nil
}
