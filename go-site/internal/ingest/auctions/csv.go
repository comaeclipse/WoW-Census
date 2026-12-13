package auctions

import (
	"context"
	"encoding/csv"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"io"
	"math"
	"sort"
	"strconv"
	"strings"
	"time"
	_ "time/tzdata"
	"wowcensus.io/go-site/internal/ingest"
	"wowcensus.io/go-site/internal/ingest/source"
	"wowcensus.io/go-site/internal/ingest/staging"
	"wowcensus.io/go-site/internal/worker/feed"
)

const CSVKind = "forever_auction_csv_v1"

type csvPart struct {
	name                 string
	q, n, low, med, mean int64
}

var csvColumns = []string{"snapshot_time_central", "house_id", "item_id", "item_name", "listing_type", "listings", "total_quantity", "min_unit_buyout_gold", "median_unit_buyout_gold", "mean_unit_buyout_gold"}

func PrepareCSV(_ context.Context, in staging.Submission) ([]ingest.Apply, error) {
	if in.Edition != "forever" || (in.Region != "us" && in.Region != "eu" && in.Region != "tw" && in.Region != "kr") {
		return nil, fmt.Errorf("forever CSV requires explicit region")
	}
	reader := csv.NewReader(strings.NewReader(string(in.Payload)))
	header, e := reader.Read()
	if e != nil || strings.Join(header, "\t") != strings.Join(csvColumns, "\t") {
		return nil, fmt.Errorf("unexpected auction CSV columns")
	}
	houses := map[int64]map[int64][]csvPart{}
	when := ""
	zone, e := time.LoadLocation("America/Chicago")
	if e != nil {
		return nil, e
	}
	for {
		r, e := reader.Read()
		if e == io.EOF {
			break
		}
		if e != nil {
			return nil, e
		}
		if when == "" {
			when = r[0]
		}
		if when != r[0] {
			return nil, fmt.Errorf("auction CSV contains multiple timestamps")
		}
		ints := make([]int64, 4)
		for i, col := range []int{1, 2, 5, 6} {
			n, e := strconv.ParseInt(r[col], 10, 64)
			if e != nil {
				return nil, e
			}
			ints[i] = n
		}
		house, item, count, qty := ints[0], ints[1], ints[2], ints[3]
		if item <= 0 || qty <= 0 {
			continue
		}
		prices := make([]int64, 3)
		for i, col := range []int{7, 8, 9} {
			if r[col] == "" {
				continue
			}
			x, e := strconv.ParseFloat(r[col], 64)
			if e != nil || math.IsNaN(x) || math.IsInf(x, 0) || math.Abs(x) > float64(math.MaxInt64/10000) {
				return nil, fmt.Errorf("invalid auction CSV price")
			}
			prices[i] = int64(math.RoundToEven(x * 10000))
		}
		if houses[house] == nil {
			houses[house] = map[int64][]csvPart{}
		}
		houses[house][item] = append(houses[house][item], csvPart{strings.TrimSpace(r[3]), qty, count, prices[0], prices[1], prices[2]})
	}
	at, e := time.ParseInLocation("2006-01-02 15:04", when, zone)
	if e != nil {
		return nil, e
	}
	stamp := at.Unix()
	digest := staging.Hash(in.Payload)
	plans := []ingest.Apply{func(ctx context.Context, tx pgx.Tx) (int64, error) {
		_, e := tx.Exec(ctx, `INSERT INTO marketlens_import.local_source_files(sha256,relative_path,source_modified_utc,bytes) VALUES($1,$2,$3,$4) ON CONFLICT DO NOTHING`, digest, "forever-ah-csv/"+in.Filename, in.UploadedAt.UTC().Format(time.RFC3339Nano), len(in.Payload))
		return 0, e
	}}
	houseIDs := []int64{}
	for h := range houses {
		houseIDs = append(houseIDs, h)
	}
	sort.Slice(houseIDs, func(i, j int) bool { return houseIDs[i] < houseIDs[j] })
	for _, house := range houseIDs {
		itemIDs := []int64{}
		for id := range houses[house] {
			itemIDs = append(itemIDs, id)
		}
		sort.Slice(itemIDs, func(i, j int) bool { return itemIDs[i] < itemIDs[j] })
		for start := 0; start < len(itemIDs); start += 100 {
			batch := itemIDs[start:min(start+100, len(itemIDs))]
			plans = append(plans, func(ctx context.Context, tx pgx.Tx) (int64, error) {
				var faction string
				if e := tx.QueryRow(ctx, `SELECT faction FROM marketlens_import.forever_auction_houses WHERE house_id=$1`, house).Scan(&faction); e != nil {
					return 0, e
				}
				sg, game := "forever-unmapped", fmt.Sprintf("house:%s:%d-%s", in.Region, house, faction)
				var market string
				e := tx.QueryRow(ctx, `SELECT market FROM marketlens_import.forever_auction_house_markets WHERE region=$1 AND house_id=$2`, in.Region, house).Scan(&market)
				if e != nil && e != pgx.ErrNoRows {
					return 0, e
				}
				if e == nil {
					sg, game = "forever", "realm:"+market
					var valid bool
					if e = tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM marketlens_import.datasets WHERE game=$1 AND source_game='forever')`, game).Scan(&valid); e != nil || !valid {
						return 0, fmt.Errorf("verified house requires existing market")
					}
				}
				var changed int64
				keys := []string{}
				for _, id := range batch {
					parts := houses[house][id]
					var qty, count, total int64
					low := parts[0].low
					name := ""
					prices := []price{}
					for _, r := range parts {
						var e error
						qty, e = add(qty, r.q)
						if e != nil {
							return 0, e
						}
						count, e = add(count, r.n)
						if e != nil {
							return 0, e
						}
						v, e := multiply(r.q, r.mean)
						if e != nil {
							return 0, e
						}
						total, e = add(total, v)
						if e != nil {
							return 0, e
						}
						if r.low < low {
							low = r.low
						}
						if name == "" {
							name = r.name
						}
						prices = append(prices, price{r.med, r.q})
					}
					med, mean := median(prices), int64(math.RoundToEven(float64(total)/float64(qty)))
					var oldName, category, itemSource, crafter *string
					var published bool
					var gate bool
					if e := tx.QueryRow(ctx, `SELECT to_regprocedure('wc.item_name_published()') IS NOT NULL`).Scan(&gate); e != nil {
						return 0, e
					}
					if gate {
						if e := tx.QueryRow(ctx, `SELECT wc.item_name_published()`).Scan(&published); e != nil {
							return 0, e
						}
					}
					var e error
					if published {
						if _, e = tx.Exec(ctx, `SAVEPOINT item_name_lookup`); e != nil {
							return 0, e
						}
						e = tx.QueryRow(ctx, `SELECT name, category, item_source, crafter FROM wc_serve.item_name
							WHERE source_game='forever' AND locale='en_US' AND item_id=$1`, id).Scan(&oldName, &category, &itemSource, &crafter)
						if e != nil && e != pgx.ErrNoRows {
							var pe *pgconn.PgError
							if !errors.As(e, &pe) || (pe.Code != "42P01" && pe.Code != "42703") {
								return 0, e
							}
							if _, e = tx.Exec(ctx, `ROLLBACK TO SAVEPOINT item_name_lookup`); e != nil {
								return 0, e
							}
							e = tx.QueryRow(ctx, `SELECT name,category,item_source,crafter FROM marketlens_import.local_auction_snapshots WHERE source_game='forever' AND item_id=$1 ORDER BY captured_at DESC LIMIT 1`, id).Scan(&oldName, &category, &itemSource, &crafter)
						}
						if _, rel := tx.Exec(ctx, `RELEASE SAVEPOINT item_name_lookup`); rel != nil {
							return 0, rel
						}
					} else {
						e = tx.QueryRow(ctx, `SELECT name,category,item_source,crafter FROM marketlens_import.local_auction_snapshots WHERE source_game='forever' AND item_id=$1 ORDER BY captured_at DESC LIMIT 1`, id).Scan(&oldName, &category, &itemSource, &crafter)
					}
					if e != nil && e != pgx.ErrNoRows {
						return 0, e
					}
					if name == "" && oldName != nil {
						name = *oldName
					}
					if name == "" {
						name = "item:" + strconv.FormatInt(id, 10)
					}
					tag, e := tx.Exec(ctx, `INSERT INTO marketlens_import.local_auction_snapshots(source_game,game,item_id,captured_at,name,category,item_source,crafter,quantity,auctions,sellers,lowest,median,weighted_average,top_seller_concentration,source_sha256) VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,0,$11,$12,$13,0,$14) ON CONFLICT DO NOTHING`, sg, game, id, stamp, name, category, itemSource, crafter, qty, count, low, med, mean, digest)
					if e != nil {
						return 0, e
					}
					if tag.RowsAffected() > 0 {
						changed++
						keys = append(keys, game+":"+strconv.FormatInt(id, 10))
						if sg == "forever" {
							unit := med
							if unit == 0 {
								unit = mean
							}
							value, e := multiply(unit, qty)
							if e != nil {
								return 0, e
							}
							if e = source.History(ctx, tx, game, id, stamp, value, unit, qty); e != nil {
								return 0, e
							}
						}
					}
				}
				if e := feed.Emit(ctx, tx, "auction_item", sg, keys); e != nil {
					return 0, e
				}
				return changed, nil
			})
		}
		plans = append(plans, func(ctx context.Context, tx pgx.Tx) (int64, error) {
			var faction string
			if e := tx.QueryRow(ctx, `SELECT faction FROM marketlens_import.forever_auction_houses WHERE house_id=$1`, house).Scan(&faction); e != nil {
				return 0, e
			}
			sg, game := "forever-unmapped", fmt.Sprintf("house:%s:%d-%s", in.Region, house, faction)
			var market string
			e := tx.QueryRow(ctx, `SELECT market FROM marketlens_import.forever_auction_house_markets WHERE region=$1 AND house_id=$2`, in.Region, house).Scan(&market)
			if e != nil && e != pgx.ErrNoRows {
				return 0, e
			}
			if e == nil {
				sg, game = "forever", "realm:"+market
				tag, e := tx.Exec(ctx, `UPDATE marketlens_import.datasets SET updated_at=$2 WHERE game=$1 AND (updated_at IS NULL OR updated_at<$2)`, game, at.UTC().Format(time.RFC3339))
				if e != nil {
					return 0, e
				}
				if tag.RowsAffected() > 0 {
					if e = feed.Emit(ctx, tx, "collection", sg, []string{game}); e != nil {
						return 0, e
					}
				}
			}
			details, _ := json.Marshal(map[string]any{"game": game, "items": len(itemIDs)})
			tag, e := tx.Exec(ctx, `INSERT INTO marketlens_import.local_imports(source_sha256,kind,bucket,source_game,imported_at_utc,details_json) VALUES($1,'market',$2,$3,$4,$5) ON CONFLICT DO NOTHING`, digest, fmt.Sprintf("csv:%s:house-%d", in.Region, house), sg, time.Now().UTC().Format(time.RFC3339Nano), string(details))
			if e != nil {
				return 0, e
			}
			if tag.RowsAffected() > 0 {
				e = feed.Emit(ctx, tx, "auction_house", sg, []string{game})
			}
			return tag.RowsAffected(), e
		})
	}
	return plans, nil
}
