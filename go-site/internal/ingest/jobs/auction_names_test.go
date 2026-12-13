package jobs

import (
	"context"
	"fmt"
	"math/rand/v2"
	"testing"

	"wowcensus.io/go-site/internal/testkit"
)

// legacyNames is the snapshot-scanning lookup the dictionary replaces.
func legacyNames(t *testing.T, d *testkit.DB) map[string]string {
	t.Helper()
	rows, err := d.Pool.Query(context.Background(), `SELECT DISTINCT ON (source_game,item_id) source_game,item_id,name,coalesce(crafter,'')
	 FROM marketlens_import.local_auction_snapshots WHERE name<>'' AND name !~ '^item:[0-9]+$'
	 ORDER BY source_game,item_id,captured_at DESC`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	out := map[string]string{}
	for rows.Next() {
		var src, name, crafter string
		var id int64
		if err = rows.Scan(&src, &id, &name, &crafter); err != nil {
			t.Fatal(err)
		}
		out[fmt.Sprintf("%s:%d", src, id)] = name + "|" + crafter
	}
	return out
}

func dictionaryNames(t *testing.T, d *testkit.DB) map[string]string {
	t.Helper()
	rows, err := d.Pool.Query(context.Background(), `SELECT source_game,item_id,name,coalesce(crafter,'') FROM marketlens_import.auction_item_names WHERE locale='en_US'`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	out := map[string]string{}
	for rows.Next() {
		var src, name, crafter string
		var id int64
		if err = rows.Scan(&src, &id, &name, &crafter); err != nil {
			t.Fatal(err)
		}
		out[fmt.Sprintf("%s:%d", src, id)] = name + "|" + crafter
	}
	return out
}

func randomSnapshots(t *testing.T, d *testkit.DB, seed uint64, rows int) {
	t.Helper()
	rng := rand.New(rand.NewPCG(seed, 7))
	sources := []string{"retail", "mop-classic", "forever"}
	names := []string{"Linen Cloth", "Peacebloom", "Arcane Dust", "Sungrass", "Mjölnir Shard", "", "item:12", "item:abc"}
	crafters := []any{nil, "Tailoring", "Alchemy"}
	batch := d.Pool
	for i := 0; i < rows; i++ {
		src := sources[rng.IntN(len(sources))]
		item := int64(1 + rng.IntN(60))
		// Distinct 6-hour slots keep the newest observation unambiguous; insert
		// order is random, so late snapshots arrive after newer ones.
		game := rng.IntN(4)
		at := int64(1_765_000_000+21600*rng.IntN(400)) + int64(game)
		name := names[rng.IntN(len(names))]
		if name == "item:12" {
			name = fmt.Sprintf("item:%d", item)
		}
		_, err := batch.Exec(context.Background(), `INSERT INTO marketlens_import.local_auction_snapshots(source_game,game,item_id,captured_at,name,crafter,quantity,source_sha256)
		 VALUES($1,$2,$3,$4,$5,$6,1,'x') ON CONFLICT DO NOTHING`, src, fmt.Sprintf("realm:us:%s:R%d", src, game), item, at, name, crafters[rng.IntN(len(crafters))])
		if err != nil {
			t.Fatal(err)
		}
	}
}

// The trigger-maintained dictionary equals the newest-snapshot scan on
// randomized, out-of-order data, and so does the bounded backfill over rows
// written while the trigger was off.
func TestAuctionItemNamesParity(t *testing.T) {
	d := testkit.New(t)
	ctx := context.Background()
	for round := uint64(1); round <= 6; round++ {
		d.Exec(t, `TRUNCATE marketlens_import.local_auction_snapshots, marketlens_import.auction_item_names, marketlens_import.auction_item_names_backfill`)
		backfill := round%2 == 0
		if backfill {
			d.Exec(t, `ALTER TABLE marketlens_import.local_auction_snapshots DISABLE TRIGGER auction_item_name_capture`)
		}
		randomSnapshots(t, d, round, 1500)
		if backfill {
			d.Exec(t, `ALTER TABLE marketlens_import.local_auction_snapshots ENABLE TRIGGER auction_item_name_capture`)
			if n := len(dictionaryNames(t, d)); n != 0 {
				t.Fatalf("dictionary filled with the trigger off: %d", n)
			}
			for _, src := range []string{"retail", "mop-classic", "forever"} {
				steps := 0
				for {
					var last *int64
					if err := d.Pool.QueryRow(ctx, `SELECT marketlens_import.auction_item_names_backfill_step($1,7)`, src).Scan(&last); err != nil {
						t.Fatal(err)
					}
					if last == nil {
						break
					}
					if steps++; steps > 100 {
						t.Fatal("backfill does not finish")
					}
				}
			}
		}
		want, got := legacyNames(t, d), dictionaryNames(t, d)
		if len(want) == 0 || len(got) != len(want) {
			t.Fatalf("round %d: %d dictionary names, legacy %d", round, len(got), len(want))
		}
		for k, v := range want {
			if got[k] != v {
				t.Fatalf("round %d (backfill=%v): %s dictionary %q, legacy %q", round, backfill, k, got[k], v)
			}
		}
	}
	// A repeat of the current name within 6 h writes nothing; 6 h later it
	// only advances observed_at.
	var src, name, xmin string
	var item, at int64
	if err := d.Pool.QueryRow(ctx, `SELECT source_game,item_id,name,observed_at,xmin::text FROM marketlens_import.auction_item_names LIMIT 1`).Scan(&src, &item, &name, &at, &xmin); err != nil {
		t.Fatal(err)
	}
	observe := func(when int64) (string, int64) {
		if _, err := d.Pool.Exec(ctx, `SELECT marketlens_import.auction_item_name_observe($1,$2,$3,(SELECT crafter FROM marketlens_import.auction_item_names WHERE source_game=$1 AND item_id=$2),NULL,$4)`, src, item, name, when); err != nil {
			t.Fatal(err)
		}
		var x string
		var o int64
		if err := d.Pool.QueryRow(ctx, `SELECT xmin::text,observed_at FROM marketlens_import.auction_item_names WHERE source_game=$1 AND item_id=$2`, src, item).Scan(&x, &o); err != nil {
			t.Fatal(err)
		}
		return x, o
	}
	if x, o := observe(at + 3600); x != xmin || o != at {
		t.Fatalf("repeat within 6 h rewrote the row (%s->%s, %d)", xmin, x, o)
	}
	if x, o := observe(at + 21600); x == xmin || o != at+21600 {
		t.Fatalf("repeat after 6 h did not advance (%s, %d)", x, o)
	}
}
