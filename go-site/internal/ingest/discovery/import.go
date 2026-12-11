// Package discovery stores API discovery evidence and bounded fetch queues.
package discovery

import (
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

const Kind = "discovery_v1"

type Character struct {
	Region      string `json:"region"`
	Realm       string `json:"realm"`
	RealmSlug   string `json:"realm_slug"`
	Name        string `json:"name"`
	CharacterID int64  `json:"character_id"`
	RaiderIOID  int64  `json:"raiderio_id"`
	Feed        string `json:"feed"`
	Evidence    string `json:"evidence"`
}
type Guild struct {
	Region, Realm, Slug, Name, Faction, Ruleset string
	Status                                      int
	Members                                     json.RawMessage
}
type Capture struct {
	Source, Provider, Season, Region string
	NextPage                         *int
	At                               time.Time
	Rows                             []Character
	Guild                            *Guild
}

func Prepare(_ context.Context, in staging.Submission) ([]ingest.Apply, error) {
	var c Capture
	d := json.NewDecoder(strings.NewReader(string(in.Payload)))
	d.DisallowUnknownFields()
	if err := d.Decode(&c); err != nil {
		return nil, err
	}
	if c.Source != in.Edition || c.At.IsZero() || (c.Provider != "blizzard" && c.Provider != "raiderio") || len(c.Rows) > 30000 {
		return nil, fmt.Errorf("invalid discovery capture")
	}
	if g := c.Guild; g != nil && g.Status == 200 && c.Source == "forever" && g.Ruleset == "" {
		return nil, fmt.Errorf("forever guild ruleset is required")
	}
	if c.Provider == "raiderio" && (c.Source != "retail" || c.Season == "") {
		return nil, fmt.Errorf("invalid Raider.IO scope")
	}
	unique := map[string]Character{}
	for _, v := range c.Rows {
		if (v.Region != "us" && v.Region != "eu" && v.Region != "kr" && v.Region != "tw") || v.Name == "" || len(v.Name) > 200 || (c.Source != "forever" && (v.Realm == "" || v.RealmSlug == "")) {
			return nil, fmt.Errorf("invalid discovered identity")
		}
		k := v.Region + "\x00" + strings.ToLower(v.Realm) + "\x00" + strings.ToLower(v.Name)
		old, ok := unique[k]
		if !ok || v.Feed > old.Feed || (v.Feed == old.Feed && v.Evidence < old.Evidence) {
			unique[k] = v
		}
	}
	keys := make([]string, 0, len(unique))
	for k := range unique {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	rows := []Character{}
	for _, k := range keys {
		rows = append(rows, unique[k])
	}
	plans := []ingest.Apply{}
	for start := 0; start < len(rows); start += 100 {
		end := start + 100
		if end > len(rows) {
			end = len(rows)
		}
		batch := rows[start:end]
		plans = append(plans, func(ctx context.Context, tx pgx.Tx) (int64, error) {
			var listed source.Activity
			var listingChanged int64
			listingInputs := make([]identity.Character, len(batch))
			for i, v := range batch {
				listingInputs[i] = identity.Character{Edition: c.Source, Region: v.Region, Realm: v.Realm, Name: v.Name, ArmoryID: v.CharacterID}
			}
			listingIDs, err := identity.ResolveCharacters(ctx, tx, listingInputs)
			if err != nil {
				return 0, err
			}
			for i, v := range batch {
				n, err := source.Upsert(ctx, tx, "ingest_character_listings", []string{"source_game", "provider", "region", "realm_key", "name_key", "scope"}, map[string]any{"source_game": c.Source, "provider": c.Provider, "region": v.Region, "realm_key": strings.ToLower(v.Realm), "name_key": strings.ToLower(v.Name), "scope": v.Feed + ":" + v.Evidence, "identity_id": listingIDs[i], "observed_at": c.At}, "excluded.observed_at>ingest_character_listings.observed_at")
				if err != nil {
					return 0, err
				}
				if n > 0 {
					listingChanged += n
					listed.Add(listingIDs[i], c.At.Unix())
					if err = feed.Emit(ctx, tx, "character", c.Source, []string{strconv.FormatInt(listingIDs[i], 10)}); err != nil {
						return 0, err
					}
				}
			}
			if err := listed.Record(ctx, tx, c.Source, false); err != nil {
				return 0, err
			}
			active := []Character{}
			for _, v := range batch {
				var known bool
				// Incoming keys probe source indexes and shared natural keys; never materialize inventory.
				err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM wc.character_name n JOIN marketlens_import.ingest_character_identity m ON m.identity_id=n.id WHERE n.edition=$1 AND n.region=$2 AND n.realm_key=wc.realm_key($3) AND n.name_key=wc.name_key($4)) OR EXISTS(SELECT 1 FROM marketlens_import.character_armory_profiles WHERE source_game=$1 AND region=$2 AND ((lower(name)=lower($4) AND realm_slug=$5) OR character_id=NULLIF($6,0))) OR EXISTS(SELECT 1 FROM marketlens_import.character_armory_misses WHERE source_game=$1 AND region=$2 AND lower(realm)=lower($3) AND lower(name)=lower($4))`, c.Source, v.Region, v.Realm, v.Name, v.RealmSlug, v.CharacterID).Scan(&known)
				if err != nil {
					return 0, err
				}
				if c.Source == "forever" && !known {
					err = tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM marketlens_import.forever_armory_profiles WHERE region=$1 AND lower(full_name)=lower($2)) OR EXISTS(SELECT 1 FROM marketlens_import.forever_armory_candidates WHERE region=$1 AND name=$2)`, v.Region, v.Name).Scan(&known)
					if err != nil {
						return 0, err
					}
				}
				if !known {
					active = append(active, v)
				}
			}
			byName := map[string]int64{}
			for i, v := range batch {
				byName[v.Region+"\n"+v.Realm+"\n"+v.Name] = listingIDs[i]
			}
			ids := make([]int64, len(active))
			for i, v := range active {
				ids[i] = byName[v.Region+"\n"+v.Realm+"\n"+v.Name]
			}
			changed := listingChanged
			for i, v := range active {
				tag, err := tx.Exec(ctx, `INSERT INTO marketlens_import.hourly_armory_queue(source,region,realm,name,realm_key,name_key) VALUES($1,$2,$3,$4,lower($3),lower($4)) ON CONFLICT DO NOTHING`, c.Source, v.Region, v.Realm, v.Name)
				if err != nil {
					return 0, err
				}
				if tag.RowsAffected() == 0 {
					continue
				}
				row := map[string]any{"region": v.Region, "realm_key": strings.ToLower(v.Realm), "name_key": strings.ToLower(v.Name), "identity_id": ids[i]}
				table := "blizzard_character_discoveries"
				ks := []string{"source", "region", "realm_key", "name_key"}
				if c.Provider == "raiderio" {
					table = "raiderio_character_discoveries"
					ks = ks[1:]
					row["raiderio_id"] = v.RaiderIOID
					row["season"] = c.Season
				} else {
					row["source"] = c.Source
					row["character_id"] = v.CharacterID
					row["feed"] = v.Feed
					row["evidence"] = v.Evidence
				}
				n, err := source.Upsert(ctx, tx, table, ks, row, "")
				if err != nil {
					return 0, err
				}
				changed += n
				if n > 0 {
					if err = feed.Emit(ctx, tx, "character", c.Source, []string{strconv.FormatInt(ids[i], 10)}); err != nil {
						return 0, err
					}
				}
			}
			return changed, nil
		})
	}
	memberPlans, err := prepareMembers(c)
	if err != nil {
		return nil, err
	}
	plans = append(plans, memberPlans...)
	// Cursor/check completion is final, so a crash cannot skip unstored rows.
	plans = append(plans, func(ctx context.Context, tx pgx.Tx) (int64, error) {
		var changed int64
		if g := c.Guild; g != nil {
			var gid int64
			if g.Status == 200 && g.Name != "" && len(g.Members) > 0 {
				ids, err := identity.ResolveGuilds(ctx, tx, []identity.Guild{{Edition: c.Source, Region: g.Region, Realm: g.Realm, Name: g.Name, Ruleset: g.Ruleset, Faction: g.Faction}})
				if err != nil {
					return 0, err
				}
				gid = ids[0]
				var realmKey string
				if err = tx.QueryRow(ctx, `SELECT wc.realm_key($1)`, g.Realm).Scan(&realmKey); err != nil {
					return 0, err
				}
				n, err := source.Upsert(ctx, tx, "blizzard_guild_rosters", []string{"source_game", "region", "realm_key", "name_key", "faction"}, map[string]any{"source_game": c.Source, "region": g.Region, "realm_key": realmKey, "name_key": strings.ToLower(g.Name), "faction": g.Faction, "members": string(g.Members), "identity_id": gid, "ruleset": g.Ruleset, "guild_name": g.Name, "realm_name": g.Realm, "guild_slug": g.Slug}, "")
				if err != nil {
					return 0, err
				}
				changed += n
				if n > 0 {
					if err = feed.Emit(ctx, tx, "guild", c.Source, []string{strconv.FormatInt(gid, 10)}); err != nil {
						return 0, err
					}
				}
			}
			if g.Status == 200 || g.Status == 403 || g.Status == 404 {
				_, err := source.Upsert(ctx, tx, "blizzard_discovery_guild_checks", []string{"source", "region", "realm", "slug"}, map[string]any{"source": c.Source, "region": g.Region, "realm": g.Realm, "slug": g.Slug, "status": g.Status, "checked_at": c.At}, "excluded.checked_at>blizzard_discovery_guild_checks.checked_at")
				if err != nil {
					return 0, err
				}
			}
			delay := time.Hour
			if g.Status == 200 || g.Status == 403 || g.Status == 404 {
				delay = 7 * 24 * time.Hour
			}
			if _, err := tx.Exec(ctx, `UPDATE marketlens_import.ingest_discovery_guild_queue SET due_at=$5 WHERE source=$1 AND region=$2 AND realm=$3 AND slug=$4 AND due_at<$5`, c.Source, g.Region, g.Realm, g.Slug, c.At.Add(delay)); err != nil {
				return 0, err
			}
		}
		if c.NextPage != nil {
			if *c.NextPage < 0 || *c.NextPage >= 50 {
				return 0, fmt.Errorf("invalid discovery page")
			}
			_, err := source.Upsert(ctx, tx, "raiderio_discovery_cursor", []string{"region"}, map[string]any{"region": c.Region, "season": c.Season, "next_page": *c.NextPage}, "")
			if err != nil {
				return 0, err
			}
		}
		return changed, nil
	})
	return plans, nil
}
