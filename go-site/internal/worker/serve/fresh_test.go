package serve_test

import (
	"context"
	"testing"

	"wowcensus.io/go-site/internal/testkit"
	"wowcensus.io/go-site/internal/worker/serve"
)

func TestRefreshFreshRecentInspects(t *testing.T) {
	d := testkit.New(t)
	d.Exec(t, `INSERT INTO marketlens_import.character_inspects
		(source_game, guid, captured_at, raw_name, name, class_file, schema_version, match_status, collector, nodes_json, raw_json)
		VALUES
		('forever', 'g-new', 1775000000, 'Newchar', 'Newchar', 'WARRIOR', 1, 'matched', 'test', '[]', '{}'),
		('forever', 'g-old', 1775000000 - 20 * 86400, 'Oldchar', 'Oldchar', 'WARRIOR', 1, 'matched', 'test', '[]', '{}')`)
	for _, j := range serve.Jobs() {
		if j.Name == "serve_page_fresh" {
			if _, err := j.Run(context.Background(), d.Pool); err != nil {
				t.Fatal(err)
			}
		}
	}
	var n int64
	if err := d.Pool.QueryRow(context.Background(), `SELECT recent_inspects FROM wc.serve_source_fresh
		WHERE edition = 'forever'`).Scan(&n); err != nil || n != 1 {
		t.Fatalf("recent_inspects %d (%v)", n, err)
	}
}
