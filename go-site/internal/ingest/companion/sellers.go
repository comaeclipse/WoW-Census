package companion

import (
	"context"
	"encoding/json"
	"fmt"
	"github.com/jackc/pgx/v5"
	"math"
	"regexp"
	"strings"
)

var sellerSlug = regexp.MustCompile(`[^a-z0-9]+`)

func storeSeller(ctx context.Context, tx pgx.Tx, b Bucket, game, owner string, rec table, first, last int64) error {
	listings := t(rec["listings"])
	if len(listings) == 0 {
		return nil
	}
	if len(listings) > 10000 {
		return fmt.Errorf("seller listing budget exceeded")
	}
	var qty, value, items int64
	for _, k := range keys(listings) {
		li := t(listings[k])
		q, price := n(li["q"]), n(li["l"])
		if q < 0 || price < 0 || (price > 0 && q > math.MaxInt64/price) || qty > math.MaxInt64-q || value > math.MaxInt64-q*price {
			return fmt.Errorf("seller values exceed bigint")
		}
		qty += q
		value += q * price
		items++
	}
	hist := []any{}
	for _, k := range sequence(t(rec["hist"])) {
		p := t(t(rec["hist"])[k])
		hist = append(hist, []int64{n(p["t"]), n(p["items"]), n(p["qty"]), n(p["value"])})
		if _, e := tx.Exec(ctx, `INSERT INTO marketlens_import.ingest_seller_history(source_game,game,owner,observed_at,stamp,items,quantity,value) VALUES($1,$2,$3,$4,$5,$6,$7,$8) ON CONFLICT DO NOTHING`, b.Source, game, owner, last, n(p["t"]), n(p["items"]), n(p["qty"]), n(p["value"])); e != nil {
			return e
		}
	}
	raw, _ := json.Marshal(hist)
	slug := strings.Trim(sellerSlug.ReplaceAllString(strings.ToLower(owner), "-"), "-")
	_, e := tx.Exec(ctx, `INSERT INTO marketlens_import.sellers AS s(game,owner,slug,first_seen,last_seen,seen_count,items,qty,value,hist) VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10)
 ON CONFLICT(game,owner) DO UPDATE SET first_seen=LEAST(s.first_seen,excluded.first_seen),last_seen=GREATEST(s.last_seen,excluded.last_seen),seen_count=GREATEST(s.seen_count,excluded.seen_count),items=CASE WHEN excluded.last_seen>s.last_seen THEN excluded.items ELSE s.items END,qty=CASE WHEN excluded.last_seen>s.last_seen THEN excluded.qty ELSE s.qty END,value=CASE WHEN excluded.last_seen>s.last_seen THEN excluded.value ELSE s.value END,hist=CASE WHEN excluded.last_seen>s.last_seen THEN excluded.hist ELSE s.hist END
 WHERE excluded.first_seen<s.first_seen OR excluded.last_seen>s.last_seen OR excluded.seen_count>s.seen_count`, game, owner, slug, first, last, n(rec["seenCount"]), items, qty, value, string(raw))
	if e != nil {
		return e
	}
	for _, k := range keys(listings) {
		li := t(listings[k])
		item := n(k)
		if item <= 0 {
			continue
		}
		_, e = tx.Exec(ctx, `INSERT INTO marketlens_import.seller_listings AS s(game,owner,id,q,l,last_seen) VALUES($1,$2,$3,$4,$5,$6) ON CONFLICT(game,owner,id) DO UPDATE SET q=excluded.q,l=excluded.l,last_seen=excluded.last_seen WHERE excluded.last_seen>COALESCE(s.last_seen,0)`, game, owner, item, n(li["q"]), n(li["l"]), last)
		if e != nil {
			return e
		}
	}
	stats := t(b.Raw["lastSellerScanStats"])
	measure := func(v any) float64 {
		if f, ok := v.(float64); ok {
			return f
		}
		return float64(n(v))
	}
	metadata := struct {
		Partial       bool    `json:"partial"`
		Rows          int64   `json:"rows"`
		Pages         int64   `json:"pages"`
		ScannedPages  int64   `json:"scannedPages"`
		SamplePages   int64   `json:"samplePages"`
		OwnerCoverage float64 `json:"ownerCoverage"`
		Elapsed       float64 `json:"elapsed"`
		Projected     float64 `json:"projectedFullSeconds"`
	}{stats["partial"] == true || b.Raw["sellerSamplePartial"] == true, n(or(stats["rows"], b.Raw["sellerSampleRows"])), n(stats["pages"]), n(stats["scannedPages"]), n(stats["samplePages"]), measure(stats["ownerCoverage"]), measure(stats["elapsed"]), measure(stats["projectedFullSeconds"])}
	meta, _ := json.Marshal(metadata)
	if _, e = tx.Exec(ctx, `INSERT INTO marketlens_import.ingest_seller_scan_metadata VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10) ON CONFLICT DO NOTHING`, game, last, metadata.Partial, metadata.Rows, metadata.Pages, metadata.ScannedPages, metadata.SamplePages, metadata.OwnerCoverage, metadata.Elapsed, metadata.Projected); e != nil {
		return e
	}
	_, e = tx.Exec(ctx, `INSERT INTO marketlens_import.datasets(game,source_game,seller_updated_at,seller_meta) VALUES($1,$2,$3,$4) ON CONFLICT(game) DO UPDATE SET source_game=excluded.source_game,seller_updated_at=excluded.seller_updated_at,seller_meta=excluded.seller_meta WHERE datasets.seller_updated_at IS NULL OR excluded.seller_updated_at>datasets.seller_updated_at`, game, b.Source, iso(last), string(meta))
	return e
}
