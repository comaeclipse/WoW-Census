package jobs

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/jackc/pgx/v5"
	"strconv"
	"strings"
	"wowcensus.io/go-site/internal/ingest/auctions"
	"wowcensus.io/go-site/internal/ingest/source"
	"wowcensus.io/go-site/internal/ingest/staging"
)

type market struct {
	id      int64
	members []string
	path    string
}

func dataURL(region, namespace, path string) string {
	return "https://" + region + ".api.blizzard.com/data/wow/" + path + "?namespace=" + namespace + "-" + region + "&locale=en_US"
}
func (r *Runner) markets(ctx context.Context, sourceGame, region string, limit int) ([]market, error) {
	if sourceGame == "forever" {
		for ruleset := 1; ruleset <= 5; ruleset++ {
			resp, err := r.get(ctx, dataURL(region, "dynamic-forever", fmt.Sprintf("ruleset/%d/auctions/", ruleset)))
			if err != nil {
				return nil, err
			}
			if resp.Status == 403 || resp.Status == 404 {
				continue
			}
			if resp.Status != 200 {
				return nil, fmt.Errorf("auction catalog HTTP %d", resp.Status)
			}
			body, err := source.Object(resp.Body)
			if err != nil {
				return nil, err
			}
			houses := source.Array(body["auctions"])
			if len(houses) == 0 {
				continue
			}
			var out []market
			for _, v := range houses {
				id := source.Int(source.Map(v)["id"])
				var known bool
				if err = r.Worker.Pool.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM marketlens_import.forever_auction_houses WHERE house_id=$1)`, id).Scan(&known); err != nil {
					return nil, err
				}
				if known {
					out = append(out, market{id: id, path: fmt.Sprintf("ruleset/%d/auctions/%d", ruleset, id)})
				}
				if len(out) >= limit {
					break
				}
			}
			return out, nil
		}
		return nil, nil
	}
	ns := "dynamic"
	if sourceGame != "retail" {
		ns = "dynamic-classic"
	}
	var out []market
	if sourceGame == "retail" {
		out = append(out, market{0, []string{"Region-wide commodities"}, "auctions/commodities"})
		if len(out) >= limit {
			return out, nil
		}
	}
	resp, err := r.get(ctx, dataURL(region, ns, "connected-realm/index"))
	if err != nil {
		return nil, err
	}
	if resp.Status != 200 {
		return nil, fmt.Errorf("connected realm index HTTP %d", resp.Status)
	}
	body, err := source.Object(resp.Body)
	if err != nil {
		return nil, err
	}
	for _, value := range source.Array(body["connected_realms"]) {
		href := source.Text(source.Map(value)["href"])
		path, _, _ := strings.Cut(href, "?")
		parts := strings.Split(strings.TrimRight(path, "/"), "/")
		id, err := strconv.ParseInt(parts[len(parts)-1], 10, 64)
		if err != nil {
			return nil, fmt.Errorf("invalid connected realm id")
		}
		group, err := r.get(ctx, dataURL(region, ns, "connected-realm/"+strconv.FormatInt(id, 10)))
		if err != nil {
			return nil, err
		}
		if group.Status != 200 {
			return nil, fmt.Errorf("connected realm HTTP %d", group.Status)
		}
		doc, err := source.Object(group.Body)
		if err != nil {
			return nil, err
		}
		var names []string
		for _, v := range source.Array(doc["realms"]) {
			if name := source.Text(source.Map(v)["name"]); name != "" {
				names = append(names, name)
			}
		}
		if len(names) == 0 {
			return nil, fmt.Errorf("connected realm has no named members")
		}
		out = append(out, market{id, names, fmt.Sprintf("connected-realm/%d/auctions", id)})
		if len(out) >= limit {
			break
		}
	}
	return out, nil
}

func (r *Runner) Auctions(ctx context.Context, sources, regions []string, limit int) error {
	if limit < 1 || limit > 10000 {
		return fmt.Errorf("auction market limit must be 1..10000")
	}
	if err := r.wait(ctx); err != nil {
		return err
	}
	for _, src := range sources {
		if src != "retail" && src != "mop-classic" && src != "forever" {
			return fmt.Errorf("unsupported auction edition")
		}
		for _, region := range regions {
			switch region {
			case "us", "eu", "kr", "tw":
			default:
				return fmt.Errorf("unsupported auction region")
			}
			targets, err := r.markets(ctx, src, region, limit)
			if err != nil {
				return err
			}
			for _, m := range targets {
				cap := auctions.Capture{Source: src, Region: region, House: m.id, Members: m.members, Names: map[int64]string{}, Metadata: map[int64]auctions.Metadata{}}
				ns := "dynamic"
				if src == "mop-classic" {
					ns = "dynamic-classic"
				}
				paths := []string{m.path}
				if src == "forever" {
					ns = "dynamic-forever"
					paths = append(paths, m.path+"/commodities")
					var faction string
					if err = r.Worker.Pool.QueryRow(ctx, `SELECT faction FROM marketlens_import.forever_auction_houses WHERE house_id=$1`, m.id).Scan(&faction); err != nil {
						return err
					}
					var key string
					err = r.Worker.Pool.QueryRow(ctx, `SELECT market FROM marketlens_import.forever_auction_house_markets WHERE region=$1 AND house_id=$2`, region, m.id).Scan(&key)
					if err == nil {
						cap.Game = "realm:" + key
						cap.Mapped = true
					} else if errors.Is(err, pgx.ErrNoRows) {
						cap.Source = "forever-unmapped"
						cap.Game = fmt.Sprintf("house:%s:%d-%s", region, m.id, faction)
					} else {
						return err
					}
				} else {
					cap.Game = "realm:" + region + ":" + src + ":" + m.members[0]
				}
				skip := false
				for _, path := range paths {
					resp, err := r.get(ctx, dataURL(region, ns, path))
					if err != nil {
						return err
					}
					if resp.Status == 403 || resp.Status == 404 {
						skip = true
						break
					}
					if resp.Status != 200 {
						return fmt.Errorf("auction snapshot HTTP %d", resp.Status)
					}
					cap.Responses = append(cap.Responses, auctions.Response{Body: resp.Body, LastModified: resp.Header.Get("Last-Modified")})
				}
				if skip {
					continue
				}
				ids := map[int64]bool{}
				for _, response := range cap.Responses {
					doc, err := source.Object(response.Body)
					if err != nil {
						return err
					}
					for _, v := range source.Array(doc["auctions"]) {
						id := source.Int(source.Map(source.Map(v)["item"])["id"])
						if id > 0 {
							ids[id] = true
						}
					}
				}
				// Resolve names by incoming ids only; never rebuild a whole-database name
				// dictionary as the Python job did. Unknown names stay explicit item:<id>.
				itemIDs := make([]int64, 0, len(ids))
				for id := range ids {
					itemIDs = append(itemIDs, id)
				}
				for start := 0; start < len(itemIDs); start += 500 {
					end := min(start+500, len(itemIDs))
					rows, err := r.Worker.Pool.Query(ctx, `SELECT i.item_id,n.name
					 FROM unnest($2::bigint[]) i(item_id) CROSS JOIN LATERAL (
					  SELECT name FROM marketlens_import.local_auction_snapshots
					  WHERE source_game=$1 AND item_id=i.item_id AND name NOT LIKE 'item:%'
					  ORDER BY captured_at DESC LIMIT 1) n`, src, itemIDs[start:end])
					if err != nil {
						return err
					}
					for rows.Next() {
						var id int64
						var name string
						if err = rows.Scan(&id, &name); err != nil {
							rows.Close()
							return err
						}
						cap.Names[id] = name
					}
					err = rows.Err()
					rows.Close()
					if err != nil {
						return err
					}
				}
				var hasItems bool
				if err = r.Worker.Pool.QueryRow(ctx, `SELECT to_regclass('marketlens_import.items') IS NOT NULL`).Scan(&hasItems); err != nil {
					return err
				}
				if cap.Mapped && hasItems {
					for start := 0; start < len(itemIDs); start += 500 {
						end := min(start+500, len(itemIDs))
						rows, err := r.Worker.Pool.Query(ctx, `SELECT id,name,cat,src,crafter FROM marketlens_import.items WHERE game=$1 AND id=ANY($2)`, cap.Game, itemIDs[start:end])
						if err != nil {
							return err
						}
						for rows.Next() {
							var id int64
							var name string
							var meta auctions.Metadata
							if err = rows.Scan(&id, &name, &meta.Category, &meta.Source, &meta.Crafter); err != nil {
								rows.Close()
								return err
							}
							cap.Metadata[id] = meta
							if cap.Names[id] == "" {
								cap.Names[id] = name
							}
						}
						err = rows.Err()
						rows.Close()
						if err != nil {
							return err
						}
					}
				}
				b, err := json.Marshal(cap)
				if err != nil {
					return err
				}
				if len(b) > staging.MaxPayload {
					archive, err := staging.Open(r.Worker.Spool.Root + "/api-documents")
					if err != nil {
						return err
					}
					for i, response := range cap.Responses {
						hash := staging.Hash(response.Body)
						key, err := archive.Put(staging.Submission{Source: "Blizzard:" + src + ":" + region, ID: hash, Edition: src, Kind: "raw_api_document_v1", Payload: response.Body})
						if err != nil {
							return err
						}
						cap.Responses[i].ArchiveKey = key
						cap.Responses[i].SHA256 = hash
						cap.Responses[i].Body = nil
					}
					b, err = json.Marshal(cap)
					if err != nil {
						return err
					}
				}
				in := staging.Submission{Source: "daily-auctions", ID: cap.Source + ":" + cap.Region + ":" + strconv.FormatInt(cap.House, 10) + ":" + r.now().Format("20060102T150405.000000000Z"), Edition: cap.Source, Kind: auctions.Kind, Payload: b}
				key, err := r.Worker.Spool.Put(in)
				if err != nil {
					return err
				}
				if err = r.Worker.Process(ctx, key); err != nil {
					return err
				}
				if err = r.countReceipt(ctx, key); err != nil {
					return err
				}
			}
		}
	}
	return nil
}
