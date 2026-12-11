package auctions

import (
	"context"
	"github.com/jackc/pgx/v5"
	"testing"
	"time"
	"wowcensus.io/go-site/internal/ingest/staging"
	"wowcensus.io/go-site/internal/testkit"
)

func TestCSVWeightedSourceParityAndDuplicate(t *testing.T) {
	d := testkit.New(t)
	ctx := context.Background()
	in := staging.Submission{Edition: "forever", Region: "us", Filename: "source.csv", UploadedAt: time.Now(), Payload: []byte("snapshot_time_central,house_id,item_id,item_name,listing_type,listings,total_quantity,min_unit_buyout_gold,median_unit_buyout_gold,mean_unit_buyout_gold\n2026-12-10 12:00,110,1,Test,item,2,2,1,2,2\n2026-12-10 12:00,110,1,Test,item,1,3,2,3,3\n")}
	plan, e := PrepareCSV(ctx, in)
	if e != nil {
		t.Fatal(e)
	}
	for i := 0; i < 2; i++ {
		for _, a := range plan {
			if e = pgx.BeginFunc(ctx, d.Pool, func(tx pgx.Tx) error { _, e := a(ctx, tx); return e }); e != nil {
				t.Fatal(e)
			}
		}
	}
	var qty, med, mean, rows int64
	if e = d.Pool.QueryRow(ctx, `SELECT quantity,median,weighted_average,(SELECT count(*) FROM marketlens_import.local_auction_snapshots) FROM marketlens_import.local_auction_snapshots WHERE source_game='forever-unmapped'`).Scan(&qty, &med, &mean, &rows); e != nil || qty != 5 || med != 30000 || mean != 26000 || rows != 1 {
		t.Fatal(qty, med, mean, rows, e)
	}
}
