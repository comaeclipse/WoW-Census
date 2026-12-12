// Package auctionator stores install-scoped daily price observations.
package auctionator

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
)

const Kind = "auctionator_prices_v1"

func keys(m savedlua.Table) []string {
	a := make([]string, 0, len(m))
	for k := range m {
		a = append(a, k)
	}
	sort.Strings(a)
	return a
}

type point struct {
	bucket, economy, faction, itemKey string
	id, low, high                     int64
	day                               time.Time
	available                         any
}

func number(v any) (int64, bool) {
	switch n := v.(type) {
	case int64:
		return n, true
	case float64:
		return int64(n), true
	}
	return 0, false
}
func Prepare(_ context.Context, in staging.Submission) ([]ingest.Apply, error) {
	if in.Region != "us" && in.Region != "eu" && in.Region != "kr" && in.Region != "tw" {
		return nil, ingest.Permanent("auctionator requires explicit region provenance")
	}
	if in.AccountID == "" {
		return nil, ingest.Permanent("auctionator requires source account identity")
	}
	if in.Edition != "forever" && in.Edition != "classic_era" {
		return nil, ingest.Permanent("unsupported Auctionator edition")
	}
	globals, err := savedlua.Parse(in.Payload)
	if err != nil {
		return nil, err
	}
	prices, ok := globals["AuctionatorPrices"].(savedlua.Table)
	if !ok {
		return nil, fmt.Errorf("auctionatorPrices required")
	}
	install := staging.Hash([]byte("auctionator-install:" + in.AccountID))[:24]
	digest := staging.Hash(in.Payload)
	var points []point
	bucketNames := keys(prices)
	itemDays := 0
	for _, bucket := range bucketNames {
		entries, ok := prices[bucket].(savedlua.Table)
		if !ok {
			continue
		}
		at := strings.LastIndex(bucket, " ")
		if at < 1 {
			return nil, fmt.Errorf("unsupported Auctionator bucket")
		}
		economy, faction := bucket[:at], bucket[at+1:]
		if faction != "Alliance" && faction != "Horde" && faction != "Neutral" {
			return nil, fmt.Errorf("unsupported Auctionator faction")
		}
		if in.Edition == "forever" {
			if _, ok := map[string]string{"PvE": "Normal", "Normal": "Normal", "PvP": "PvP", "RP": "Roleplay", "RPPvP": "Roleplay PvP", "Hardcore": "Hardcore"}[economy]; !ok {
				return nil, fmt.Errorf("unsupported Auctionator ruleset")
			}
		}
		for _, itemKey := range keys(entries) {
			rec := savedlua.T(entries[itemKey])
			parts := strings.Split(itemKey, ":")
			raw := itemKey
			if len(parts) > 1 {
				if parts[0] != "gr" {
					continue
				}
				raw = parts[1]
			}
			id, e := strconv.ParseInt(raw, 10, 32)
			if e != nil {
				continue
			}
			highs, lows, avail := savedlua.T(rec["h"]), savedlua.T(rec["l"]), savedlua.T(rec["a"])
			for _, d := range keys(highs) {
				day, e := strconv.ParseInt(d, 10, 32)
				high, ok := number(highs[d])
				if e != nil || day < 0 || day > 100000 || !ok || high <= 0 {
					continue
				}
				low, ok := number(lows[d])
				if !ok || low <= 0 || low > high {
					low = high
				}
				var qty any
				if v, ok := number(avail[d]); ok {
					qty = v
				}
				points = append(points, point{bucket, economy, faction, itemKey, id, low, high, time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC).AddDate(0, 0, int(day)), qty})
				itemDays++
			}
		}
	}
	if len(points) > 500000 {
		return nil, fmt.Errorf("auctionator observation budget exceeded")
	}
	sort.Slice(points, func(i, j int) bool {
		a, b := points[i], points[j]
		if a.bucket != b.bucket {
			return a.bucket < b.bucket
		}
		if a.itemKey != b.itemKey {
			return a.itemKey < b.itemKey
		}
		return a.day.Before(b.day)
	})
	var plans []ingest.Apply
	// Source metadata must exist before chronological guards probe prior hashes.
	plans = append(plans, func(ctx context.Context, tx pgx.Tx) (int64, error) {
		var uploaded any
		if !in.UploadedAt.IsZero() {
			uploaded = in.UploadedAt
		}
		receipt := in.ID
		if in.Receipt != nil {
			receipt = in.Receipt.ID
		}
		_, err := tx.Exec(ctx, `INSERT INTO marketlens_import.auctionator_price_sources(sha256,receipt_id,install,edition,region,region_basis,buckets,item_days,rows_written,uploaded_at) VALUES($1,$2,$3,$4,$5,'--region',$6,$7,$8,$9) ON CONFLICT DO NOTHING`, digest, receipt, install, in.Edition, in.Region, bucketNames, itemDays, len(points), uploaded)
		return 0, err
	})
	for start := 0; start < len(points); start += 100 {
		end := min(start+100, len(points))
		batch := points[start:end]
		plans = append(plans, func(ctx context.Context, tx pgx.Tx) (int64, error) {
			var changed int64
			emit := []string{}
			for _, p := range batch {
				economy := p.economy
				if in.Edition == "classic_era" {
					var realm string
					err := tx.QueryRow(ctx, `SELECT realm_name FROM marketlens_import.census_collection_realms WHERE source_game='classic' AND region=$1 AND wc.realm_key(realm_name)=wc.realm_key($2) ORDER BY game LIMIT 1`, in.Region, economy).Scan(&realm)
					if err != nil {
						return 0, fmt.Errorf("auctionator realm provenance is not catalogued")
					}
					economy = realm
				}
				if !in.UploadedAt.IsZero() {
					var stale bool
					if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM marketlens_import.auctionator_price_days d JOIN marketlens_import.auctionator_price_sources s ON s.sha256=d.source_sha256 WHERE d.edition=$1 AND d.region=$2 AND d.economy=$3 AND d.faction=$4 AND d.item_key=$5 AND d.day=$6 AND d.install=$7 AND s.uploaded_at>$8)`, in.Edition, in.Region, economy, p.faction, p.itemKey, p.day, install, in.UploadedAt).Scan(&stale); err != nil {
						return 0, err
					}
					if stale {
						continue
					}
				}
				n, err := source.Upsert(ctx, tx, "auctionator_price_days", []string{"edition", "region", "economy", "faction", "item_key", "day", "install"}, map[string]any{"edition": in.Edition, "region": in.Region, "economy": economy, "faction": p.faction, "item_key": p.itemKey, "item_id": p.id, "day": p.day, "low_unit": p.low, "high_unit": p.high, "available": p.available, "install": install, "source_sha256": digest}, "")
				if err != nil {
					return 0, err
				}
				changed += n
				if n > 0 {
					emit = append(emit, "auctionator:"+in.Region+":"+economy+"-"+p.faction+":"+strconv.FormatInt(p.id, 10))
				}
			}
			sg := "forever"
			if in.Edition == "classic_era" {
				sg = "classic"
			}
			return changed, feed.Emit(ctx, tx, "auction_item", sg, emit)
		})
	}
	return plans, nil
}
