package companion

import (
	"context"
	_ "embed"
	"encoding/json"
	"fmt"
	"github.com/jackc/pgx/v5"
	"math"
	"sort"
	"strconv"
	"strings"
	"wowcensus.io/go-site/internal/ingest"
	"wowcensus.io/go-site/internal/ingest/source"
	"wowcensus.io/go-site/internal/ingest/staging"
	"wowcensus.io/go-site/internal/worker/feed"
	"wowcensus.io/go-site/internal/worker/identity"
)

//go:embed item-sources.json
var itemSourcesJSON []byte
var itemSources = func() map[string]struct{ Source, Profession string } {
	var m map[string]struct{ Source, Profession string }
	_ = json.Unmarshal(itemSourcesJSON, &m)
	return m
}()

func marketField(name string) bool {
	switch name {
	case "items", "itemsPacked", "sellers", "lastScan", "lastSellerSample", "lastSellerScanID", "lastSellerScanStats", "sellerSamplePartial", "sellerSampleRows", "auctionsAvailable", "ownersAvailable", "priceDistributionAvailable", "lastScanRows", "lastScanID", "rowScans":
		return true
	}
	return false
}
func unpackItems(raw table) (table, error) {
	items := table{}
	for k, v := range t(raw["items"]) {
		items[k] = v
	}
	packed := s(raw["itemsPacked"])
	if packed == "" {
		return items, nil
	}
	if !strings.HasPrefix(packed, "ML1\n") {
		return nil, fmt.Errorf("unknown packed market format")
	}
	fields := []string{"t", "q", "a", "s", "l", "m", "w", "tc"}
	for _, line := range strings.Split(packed[4:], "\n") {
		f := strings.Split(line, "\t")
		if len(f) < 7 {
			continue
		}
		if _, ok := items[f[0]]; ok {
			continue
		}
		nums := strings.Split(f[6], ",")
		snaps := table{}
		for i := 0; i+8 <= len(nums); i += 8 {
			row := table{}
			for j, k := range fields {
				x, err := strconv.ParseInt(nums[i+j], 10, 64)
				if err != nil && nums[i+j] != "" {
					return nil, fmt.Errorf("invalid packed price")
				}
				row[k] = x
			}
			snaps[strconv.Itoa(i/8+1)] = row
		}
		items[f[0]] = table{"name": f[1], "class": table{"market": f[3], "source": f[4], "crafter": f[5]}, "snaps": snaps}
	}
	return items, nil
}
func prepareMarket(in staging.Submission, buckets []Bucket) ([]ingest.Apply, error) {
	var plan []ingest.Apply
	for _, bucket := range buckets {
		b := bucket
		items, err := unpackItems(b.Raw)
		if err != nil {
			return nil, err
		}
		game := b.Game
		if b.Source == "retail" {
			for _, suffix := range []string{"-Alliance", "-Horde", "-Neutral"} {
				game = strings.TrimSuffix(game, suffix)
			}
		}
		type point struct {
			id     int64
			name   string
			meta   []any
			values []any
		}
		var points []point
		var latest int64
		for _, key := range keys(items) {
			id, err := strconv.ParseInt(key, 10, 64)
			if err != nil || id <= 0 {
				return nil, fmt.Errorf("invalid market item id")
			}
			rec := t(items[key])
			name := strings.TrimSpace(s(rec["name"]))
			if name == "" {
				name = "item:" + key
			}
			cls := t(rec["class"])
			src, crafter := s(cls["source"]), s(cls["crafter"])
			if m, ok := itemSources[key]; ok {
				if m.Source != "" {
					src = m.Source
				}
				if m.Profession != "" {
					crafter = m.Profession
				}
			}
			snaps := t(rec["snaps"])
			chosen := sequence(snaps)
			filtered := []string{}
			for _, k := range chosen {
				if n(t(snaps[k])["t"]) != n(b.Raw["lastSellerSample"]) {
					filtered = append(filtered, k)
				}
			}
			if len(filtered) > 0 {
				chosen = filtered
			}
			for _, k := range chosen {
				p := t(snaps[k])
				at := n(p["t"])
				if at <= 0 {
					continue
				}
				if at > latest {
					latest = at
				}
				values := []any{at}
				for _, col := range []string{"q", "a", "s", "l", "m", "w", "tc"} {
					values = append(values, n(p[col]))
				}
				points = append(points, point{id, name, []any{nilIfEmpty(s(cls["market"])), nilIfEmpty(src), nilIfEmpty(crafter)}, values})
			}
		}
		sort.SliceStable(points, func(i, j int) bool {
			if points[i].id != points[j].id {
				return points[i].id < points[j].id
			}
			return n(points[i].values[0]) < n(points[j].values[0])
		})
		for start := 0; start < len(points); start += 100 {
			end := min(start+100, len(points))
			batch := points[start:end]
			plan = append(plan, func(ctx context.Context, tx pgx.Tx) (int64, error) {
				var changed int64
				keys := []string{}
				for _, p := range batch {
					args := []any{b.Source, game, p.id, p.values[0], p.name, p.meta[0], p.meta[1], p.meta[2]}
					args = append(args, p.values[1:]...)
					args = append(args, staging.Hash(in.Payload))
					tag, err := tx.Exec(ctx, `INSERT INTO marketlens_import.local_auction_snapshots(source_game,game,item_id,captured_at,name,category,item_source,crafter,quantity,auctions,sellers,lowest,median,weighted_average,top_seller_concentration,source_sha256) VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16) ON CONFLICT DO NOTHING`, args...)
					if err != nil {
						return 0, err
					}
					if tag.RowsAffected() > 0 {
						unit := n(p.values[5])
						if unit == 0 {
							unit = n(p.values[6])
						}
						if unit < 0 || n(p.values[1]) < 0 || (unit > 0 && n(p.values[1]) > math.MaxInt64/unit) {
							return 0, fmt.Errorf("market price exceeds bigint")
						}
						if err := source.History(ctx, tx, game, p.id, n(p.values[0]), n(p.values[1])*unit, unit, n(p.values[1])); err != nil {
							return 0, err
						}
						changed++
						keys = append(keys, game+":"+strconv.FormatInt(p.id, 10))
					}
				}
				return changed, feed.Emit(ctx, tx, "auction_item", b.Source, keys)
			})
		}
		if len(points) > 0 {
			plan = append(plan, func(ctx context.Context, tx pgx.Tx) (int64, error) {
				op := operation{table: "datasets", cols: []string{"game", "source_game", "updated_at"}, values: []any{game, b.Source, iso(latest)}, conflict: []string{"game"}, merge: map[string]string{"updated_at": "GREATEST(datasets.updated_at,excluded.updated_at)", "source_game": "CASE WHEN datasets.updated_at IS NULL OR excluded.updated_at>datasets.updated_at THEN excluded.source_game ELSE datasets.source_game END"}}
				n, err := upsert(ctx, tx, op)
				if err != nil {
					return 0, err
				}
				if n > 0 {
					if err = feed.Emit(ctx, tx, "collection", b.Source, []string{game}); err != nil {
						return 0, err
					}
				}
				tag, err := tx.Exec(ctx, `INSERT INTO marketlens_import.ingest_auction_documents(source_game,game,captured_at,region,house_id,source_sha256,documents) VALUES($1,$2,$3,$4,0,$5,'{}') ON CONFLICT DO NOTHING`, b.Source, game, latest, s(b.Identity["region"]), staging.Hash(in.Payload))
				if err != nil {
					return 0, err
				}
				if tag.RowsAffected() > 0 {
					err = feed.Emit(ctx, tx, "auction_house", b.Source, []string{game})
				}
				return n, err
			})
		}
		scans, err := prepareRowScans(in, b)
		if err != nil {
			return nil, err
		}
		plan = append(plan, scans...)
		// Preserve individual owner observations; totals remain serving-owned.
		for _, owner := range keys(t(b.Raw["sellers"])) {
			rec := t(t(b.Raw["sellers"])[owner])
			if id := s(b.Raw["lastSellerScanID"]); id != "" && s(rec["lastSellerScanID"]) != id {
				continue
			}
			if observed := s(rec["name"]); observed != "" {
				owner = observed
			}
			row := jsonText(rec)
			captured := n(rec["lastSeen"])
			if captured == 0 {
				captured = n(rec["ls"])
			}
			if captured == 0 {
				continue
			}
			first := n(rec["firstSeen"])
			if first == 0 {
				first = n(rec["fs"])
			}
			stamps := []int64{first, captured}
			history := t(rec["h"])
			if len(history) == 0 {
				history = t(rec["history"])
			}
			if len(history) == 0 {
				history = t(rec["hist"])
			}
			if len(history) > 10000 {
				return nil, fmt.Errorf("seller history budget exceeded")
			}
			for _, k := range sequence(history) {
				point := t(history[k])
				stamp := n(point["1"])
				if stamp == 0 {
					stamp = n(point["t"])
				}
				if stamp > 0 {
					stamps = append(stamps, stamp)
				}
			}
			name, realm := owner, s(b.Identity["realmName"])
			if at := strings.IndexByte(owner, '-'); at >= 0 {
				name, realm = owner[:at], owner[at+1:]
			}
			if b.Source == "forever" || b.Source == "classic-beta" {
				realm = ""
			}
			if name == "" {
				return nil, fmt.Errorf("seller name is empty")
			}
			plan = append(plan, func(ctx context.Context, tx pgx.Tx) (int64, error) {
				ids, err := identity.ResolveCharacters(ctx, tx, []identity.Character{{Edition: b.Source, Region: s(b.Identity["region"]), Realm: realm, Name: name}})
				if err != nil {
					return 0, err
				}
				tag, err := tx.Exec(ctx, `INSERT INTO marketlens_import.ingest_seller_observations(source_game,game,owner,observed_at,document,source_sha256,identity_id,first_seen,last_seen) VALUES($1,$2,$3,$4,$5,$6,$7,$8,$4) ON CONFLICT DO NOTHING`, b.Source, game, owner, captured, row, staging.Hash(in.Payload), ids[0], first)
				if err != nil {
					return 0, err
				}
				if tag.RowsAffected() > 0 {
					if err := storeSeller(ctx, tx, b, game, owner, rec, first, captured); err != nil {
						return 0, err
					}
					_, err = tx.Exec(ctx, `INSERT INTO marketlens_import.ingest_seller_history(source_game,game,owner,observed_at,stamp) SELECT $1,$2,$3,$4,stamp FROM unnest($5::bigint[]) stamp WHERE stamp>0 ON CONFLICT DO NOTHING`, b.Source, game, owner, captured, stamps)
					if err != nil {
						return 0, err
					}
					var activity source.Activity
					for _, stamp := range stamps {
						activity.Add(ids[0], stamp)
					}
					if err = activity.Record(ctx, tx, b.Source, true); err != nil {
						return 0, err
					}
					err = feed.Emit(ctx, tx, "auction_house", b.Source, []string{game})
				}
				return tag.RowsAffected(), err
			})
		}
	}
	return plan, nil
}
func nilIfEmpty(s string) any {
	if s == "" {
		return nil
	}
	return s
}
