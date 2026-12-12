package serve_test

import (
	"context"
	"testing"

	"wowcensus.io/go-site/internal/testkit"
	"wowcensus.io/go-site/internal/worker/serve"
)

func TestItemNameBootstrapJobStops(t *testing.T) {
	d := testkit.New(t)
	ctx := context.Background()
	d.Exec(t, `INSERT INTO marketlens_import.local_auction_snapshots
		(source_game, game, item_id, captured_at, name, source_sha256)
		VALUES ('retail', 'a', 1, 10, 'Sword', 'sha')`)
	d.Exec(t, `DELETE FROM wc_serve.item_name`)
	d.Exec(t, `UPDATE wc.item_name_bootstrap SET next_page=0, end_page=NULL, done_at=NULL`)
	var ran bool
	var first, second int64
	for _, j := range serve.Jobs() {
		if j.Name != "serve_item_names" {
			continue
		}
		ran = true
		var err error
		first, err = j.Run(ctx, d.Pool)
		if err != nil {
			t.Fatal(err)
		}
		second, err = j.Run(ctx, d.Pool)
		if err != nil {
			t.Fatal(err)
		}
	}
	if !ran {
		t.Fatal("serve_item_names is not registered")
	}
	if second != 0 {
		t.Fatalf("finished job did work: %d", second)
	}
	var name string
	var done bool
	if err := d.Pool.QueryRow(ctx, `SELECT name FROM wc_serve.item_name WHERE source_game='retail' AND locale='en_US' AND item_id=1`).Scan(&name); err != nil || name != "Sword" {
		t.Fatalf("bootstrapped name %q %v (pages %d)", name, err, first)
	}
	if err := d.Pool.QueryRow(ctx, `SELECT done_at IS NOT NULL FROM wc.item_name_bootstrap WHERE id=1`).Scan(&done); err != nil || !done {
		t.Fatal(err)
	}
	var enabled bool
	if err := d.Pool.QueryRow(ctx, `SELECT enabled FROM wc.job WHERE name='serve_item_names'`).Scan(&enabled); err != nil || enabled {
		t.Fatalf("job must stay disabled until deployment enables it (%v enabled=%v)", err, enabled)
	}
}
