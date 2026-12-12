package store

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"wowcensus.io/go-site/internal/testkit"
)

func TestItemNameDictionary(t *testing.T) {
	d := testkit.New(t)
	ctx := context.Background()
	ins := func(game string, id, at int64, name, crafter, category string) {
		t.Helper()
		var cr, cat any
		if crafter != "" {
			cr = crafter
		}
		if category != "" {
			cat = category
		}
		d.Exec(t, `INSERT INTO marketlens_import.local_auction_snapshots
			(source_game, game, item_id, captured_at, name, category, item_source, crafter, source_sha256)
			VALUES ('retail', $1, $2, $3, $4, $5, 'scan', $6, $7)`,
			game, id, at, name, cat, cr, fmt.Sprintf("sha-%s-%d-%d", game, id, at))
	}
	ins("b-game", 7, 5000, "Newer From Later Game", "", "")
	ins("a-game", 7, 1000, "Earlier Game Wins", "Smith", "Sword")
	ins("a-game", 7, 1500, "Earlier Game Newest", "", "Sword")
	ins("a-game", 8, 1000, "item:8", "", "")
	ins("a-game", 9, 1000, "", "", "")
	ins("m-game", 10, 1000, "Mace", "", "")
	ins("m-game", 10, 1100, "Mace", "", "")
	ins("z-game", 11, 9000, "Zed", "", "")
	ins("a-game", 11, 1000, "Aye", "", "")

	st, err := Open(ctx, d.URL, d.URL)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(st.Close)

	got, err := st.SavedItemNames(ctx, "retail")
	if err != nil {
		t.Fatal(err)
	}
	wantSnap, err := st.savedItemNamesFromSnapshots(ctx, "retail")
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != len(wantSnap) {
		t.Fatalf("dictionary %d names, snapshots %d: dict %v snap %v", len(got), len(wantSnap), got, wantSnap)
	}
	for id, name := range wantSnap {
		if got[id] != name {
			t.Errorf("item %d dictionary %q snapshot precedence %q", id, got[id], name)
		}
	}
	if got[7] != "Earlier Game Newest" || got[8] != "" || got[9] != "" || got[11] != "Aye" {
		t.Fatalf("precedence %+v", got)
	}
	if _, ok := got[8]; ok {
		t.Fatal("placeholder item:8 was stored")
	}
	name, err := st.LatestScanName(ctx, "retail", 7)
	if err != nil || name != "Earlier Game Newest" {
		t.Fatalf("latest %q %v", name, err)
	}
	if name, err = st.LatestScanName(ctx, "retail", 8); err != nil || name != "" {
		t.Fatalf("unknown name %q %v", name, err)
	}
	id, crafter, ok, err := st.RecipeTaught(ctx, "retail", "Earlier Game Newest")
	if err != nil || !ok || id != 7 || crafter != "" {
		t.Fatalf("recipe %d %q ok=%v %v", id, crafter, ok, err)
	}

	var at int64
	if err := d.Pool.QueryRow(ctx, `SELECT captured_at FROM wc_serve.item_name WHERE item_id=10`).Scan(&at); err != nil || at != 1000 {
		t.Fatalf("unchanged name churned captured_at to %d (%v)", at, err)
	}
	ins("m-game", 10, 1000+21600, "Mace", "", "")
	if err := d.Pool.QueryRow(ctx, `SELECT captured_at FROM wc_serve.item_name WHERE item_id=10`).Scan(&at); err != nil || at != 1000+21600 {
		t.Fatalf("6h refresh captured_at %d (%v)", at, err)
	}

	d.Exec(t, `DELETE FROM marketlens_import.local_auction_snapshots WHERE item_id=11`)
	if name, err = st.LatestScanName(ctx, "retail", 11); err != nil || name != "Aye" {
		t.Fatalf("retention dropped name %q %v", name, err)
	}

	plan := explain(t, d, `EXPLAIN SELECT item_id, name FROM wc_serve.item_name WHERE source_game='retail' AND locale='en_US'`)
	if strings.Contains(plan, "Sort") || strings.Contains(plan, "local_auction_snapshots") {
		t.Fatalf("name read is not an indexed dictionary lookup:\n%s", plan)
	}

	d.Exec(t, `DELETE FROM wc_serve.item_name`)
	d.Exec(t, `UPDATE wc.item_name_bootstrap SET next_page=0, end_page=NULL, done_at=NULL`)
	for {
		var n int
		if err := d.Pool.QueryRow(ctx, `SELECT wc.item_name_bootstrap_step(1)`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		if n == 0 {
			break
		}
	}
	again, err := st.SavedItemNames(ctx, "retail")
	if err != nil {
		t.Fatal(err)
	}
	if again[7] != "Earlier Game Newest" || again[11] != "" || again[10] != "Mace" {
		t.Fatalf("bootstrap %+v", again)
	}
	var done bool
	if err := d.Pool.QueryRow(ctx, `SELECT done_at IS NOT NULL FROM wc.item_name_bootstrap WHERE id=1`).Scan(&done); err != nil || !done {
		t.Fatalf("bootstrap not finished (%v)", err)
	}
	var second int
	if err := d.Pool.QueryRow(ctx, `SELECT wc.item_name_bootstrap_step(8)`).Scan(&second); err != nil || second != 0 {
		t.Fatalf("finished bootstrap did more work: %d %v", second, err)
	}
}
