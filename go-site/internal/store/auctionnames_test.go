package store

import (
	"context"
	"testing"

	"wowcensus.io/go-site/internal/testkit"
)

// The site's name lookups give the same answers from the dictionary as from
// the snapshot scans, and switch to it only once the edition's backfill is done.
func TestAuctionNameReadersUseDictionary(t *testing.T) {
	d := testkit.New(t)
	ctx := context.Background()
	d.Exec(t, `SET search_path TO wc_serve, wc, marketlens_import, public`)
	d.Exec(t, `INSERT INTO marketlens_import.local_auction_snapshots(source_game,game,item_id,captured_at,name,crafter,quantity,source_sha256) VALUES
	 ('retail','realm:us:retail:A',10,100,'Old Pattern',NULL,1,'x'),
	 ('retail','realm:us:retail:A',10,200,'Pattern: Linen Bag','Tailoring',1,'x'),
	 ('retail','realm:us:retail:B',10,300,'item:10',NULL,1,'x'),
	 ('retail','realm:us:retail:A',11,150,'Linen Bag',NULL,1,'x')`)
	d.Exec(t, `SELECT wc.saved_name_fold(100)`)
	s := &Store{db: d.Pool, site: d.Pool}
	check := func(stage string) {
		id, crafter, ok, err := s.RecipeTaught(ctx, "retail", "Pattern: Linen Bag")
		if err != nil || !ok || id != 10 || crafter != "Tailoring" {
			t.Fatalf("%s RecipeTaught: %d %q %v %v", stage, id, crafter, ok, err)
		}
		if _, _, ok, err = s.RecipeTaught(ctx, "retail", "No Such Item"); err != nil || ok {
			t.Fatalf("%s RecipeTaught miss: %v %v", stage, ok, err)
		}
		n, err := s.LatestScanName(ctx, "retail", 10)
		if err != nil || n != "Pattern: Linen Bag" {
			t.Fatalf("%s LatestScanName: %q %v", stage, n, err)
		}
		names, err := s.SavedItemNames(ctx, "retail")
		if err != nil || len(names) != 2 || names[10] != "Pattern: Linen Bag" || names[11] != "Linen Bag" {
			t.Fatalf("%s SavedItemNames: %v %v", stage, names, err)
		}
	}
	check("legacy")
	if s.namesReady(ctx, "retail") {
		t.Fatal("dictionary used before its backfill finished")
	}
	for {
		var last *int64
		if err := d.Pool.QueryRow(ctx, `SELECT marketlens_import.auction_item_names_backfill_step('retail',1)`).Scan(&last); err != nil {
			t.Fatal(err)
		}
		if last == nil {
			break
		}
	}
	if !s.namesReady(ctx, "retail") {
		t.Fatal("dictionary not ready after backfill")
	}
	// Prove the dictionary path is read: the snapshots no longer hold the name.
	d.Exec(t, `ALTER TABLE marketlens_import.local_auction_snapshots RENAME TO local_auction_snapshots_hidden`)
	check("dictionary")
}
