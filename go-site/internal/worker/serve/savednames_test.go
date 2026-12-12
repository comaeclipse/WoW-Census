package serve_test

import (
	"context"
	"fmt"
	"math/rand"
	"os"
	"strings"
	"testing"

	"wowcensus.io/go-site/internal/testkit"
	"wowcensus.io/go-site/internal/worker/serve"
)

// The answer SavedItemNames used to compute on every request.
const savedNamesFull = `SELECT DISTINCT ON (source_game, item_id) source_game, item_id, name
  FROM marketlens_import.local_auction_snapshots
 WHERE name != '' AND name NOT ILIKE 'item:%'
 ORDER BY source_game, item_id, game COLLATE "C", captured_at DESC`

func runSavedNames(t *testing.T, d *testkit.DB) int64 {
	t.Helper()
	for _, j := range serve.Jobs() {
		if j.Name == "serve_saved_names" {
			n, err := j.Run(context.Background(), d.Pool)
			if err != nil {
				t.Fatal(err)
			}
			return n
		}
	}
	t.Fatal("serve_saved_names not registered")
	return 0
}

func compareSavedNames(t *testing.T, d *testkit.DB, round string) {
	t.Helper()
	tx, err := d.Pool.Begin(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(context.Background())
	want := dump(t, tx, savedNamesFull)
	got := dump(t, tx, `SELECT source_game, item_id, name FROM wc_serve.saved_item_name`)
	if len(want) == 0 && round == "bootstrap" {
		t.Fatal("bootstrap: no source rows")
	}
	if strings.Join(want, "\n") != strings.Join(got, "\n") {
		t.Fatalf("%s: serving rows differ\nwant %d %v\ngot  %d %v", round, len(want), head(want), len(got), head(got))
	}
}

func head(s []string) []string {
	if len(s) > 12 {
		return s[:12]
	}
	return s
}

var (
	savedGames = []string{"realm:us:Zeta", "realm:us:alpha", "realm:eu:Ärger", "realm:eu:Bravo", "Forever-Alliance", "forever-horde"}
	savedNames = []string{"Copper Ore", "copper ore", "Linen Cloth", "item:2589", "ITEM:7", "", "Ébène", "Zz", "NULL"}
)

func insertSaved(ctx context.Context, d *testkit.DB, r *rand.Rand, rows int) error {
	var vals []string
	for i := 0; i < rows; i++ {
		sg := []string{"retail", "classic"}[r.Intn(2)]
		name := "NULL"
		if n := r.Intn(len(savedNames)); savedNames[n] != "NULL" {
			name = "'" + savedNames[n] + "'"
		}
		vals = append(vals, fmt.Sprintf("('%s', '%s', %d, %d, %s, 'x')", sg,
			savedGames[r.Intn(len(savedGames))], 1+r.Intn(40), 1000+r.Intn(500), name))
	}
	_, err := d.Pool.Exec(ctx, `INSERT INTO marketlens_import.local_auction_snapshots (source_game, game, item_id, captured_at, name, source_sha256)
		VALUES `+strings.Join(vals, ",")+` ON CONFLICT DO NOTHING`)
	return err
}

func TestSavedNamesIncremental(t *testing.T) {
	for seed := int64(3020); seed < 3026; seed++ {
		t.Run(fmt.Sprint(seed), func(t *testing.T) { savedNamesRandom(t, seed) })
	}
}

func savedNamesRandom(t *testing.T, seed int64) {
	d := testkit.New(t)
	ctx := context.Background()
	r := rand.New(rand.NewSource(seed))

	// Rows that predate the triggers: only the bootstrap can see them.
	d.Exec(t, `ALTER TABLE marketlens_import.local_auction_snapshots DISABLE TRIGGER USER`)
	for i := 0; i < 20; i++ {
		if err := insertSaved(ctx, d, r, 50); err != nil {
			t.Fatal(err)
		}
	}
	d.Exec(t, `ALTER TABLE marketlens_import.local_auction_snapshots ENABLE ALWAYS TRIGGER saved_name_ins,
		ENABLE ALWAYS TRIGGER saved_name_del, ENABLE ALWAYS TRIGGER saved_name_upd, ENABLE ALWAYS TRIGGER saved_name_trunc`)
	for !bootstrapped(t, d) {
		runSavedNames(t, d)
	}
	compareSavedNames(t, d, "bootstrap")

	for round := 0; round < 60; round++ {
		for k := 0; k < 1+r.Intn(4); k++ {
			var err error
			switch r.Intn(6) {
			case 0, 1, 2:
				// Ingest writes one row per statement; csv imports may write several.
				err = insertSaved(ctx, d, r, 1+r.Intn(3))
			case 3:
				_, err = d.Pool.Exec(ctx, `DELETE FROM marketlens_import.local_auction_snapshots
					WHERE item_id = $1 AND captured_at > $2`, 1+r.Intn(40), 1000+r.Intn(500))
			case 4:
				_, err = d.Pool.Exec(ctx, `UPDATE marketlens_import.local_auction_snapshots SET name = nullif($3, 'NULL')
					WHERE item_id = $1 AND captured_at < $2`, 1+r.Intn(40), 1000+r.Intn(500), savedNames[r.Intn(len(savedNames))])
			case 5:
				// Retention removes the winner itself.
				_, err = d.Pool.Exec(ctx, `DELETE FROM marketlens_import.local_auction_snapshots a
					USING wc_serve.saved_item_name s
					WHERE s.item_id = $1 AND (a.source_game, a.item_id, a.game, a.captured_at) = (s.source_game, s.item_id, s.game, s.captured_at)`, 1+r.Intn(40))
			}
			if err != nil {
				t.Fatal(err)
			}
		}
		if r.Intn(3) > 0 {
			runSavedNames(t, d)
			compareSavedNames(t, d, fmt.Sprint("round ", round))
		}
	}
	runSavedNames(t, d)
	compareSavedNames(t, d, "final")

	// TRUNCATE empties the serving rows and restarts the bootstrap.
	d.Exec(t, `TRUNCATE marketlens_import.local_auction_snapshots`)
	if err := insertSaved(ctx, d, r, 30); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 5 && !bootstrapped(t, d); i++ {
		runSavedNames(t, d)
	}
	compareSavedNames(t, d, "after truncate")
	var logged int
	if err := d.Pool.QueryRow(ctx, `SELECT count(*) FROM wc.saved_name_change`).Scan(&logged); err != nil || logged != 0 {
		t.Fatalf("change log not drained: %d %v", logged, err)
	}
}

// Deleting rows the winner already beats must not log anything.
func TestSavedNamesRetentionLogsNothing(t *testing.T) {
	d := testkit.New(t)
	d.Exec(t, `INSERT INTO marketlens_import.local_auction_snapshots (source_game, game, item_id, captured_at, name, source_sha256)
		SELECT 'retail', 'realm:us:A', 7, c, 'Copper Ore', 'x' FROM generate_series(1, 100) c`)
	runSavedNames(t, d)
	d.Exec(t, `DELETE FROM marketlens_import.local_auction_snapshots WHERE captured_at < 100`)
	var logged int
	if err := d.Pool.QueryRow(context.Background(), `SELECT count(*) FROM wc.saved_name_change`).Scan(&logged); err != nil || logged != 0 {
		t.Fatalf("retention logged %d rows (%v)", logged, err)
	}
	compareSavedNames(t, d, "retention")
}

func bootstrapped(t *testing.T, d *testkit.DB) bool {
	t.Helper()
	var done bool
	if err := d.Pool.QueryRow(context.Background(), `SELECT done_at IS NOT NULL FROM wc.saved_name_state`).Scan(&done); err != nil {
		t.Fatal(err)
	}
	return done
}

// The bootstrap reads the heap in TID-range chunks; one page at a time must
// give the same answer.
func TestSavedNamesBootstrapChunks(t *testing.T) {
	d := testkit.New(t)
	ctx := context.Background()
	r := rand.New(rand.NewSource(7))
	d.Exec(t, `ALTER TABLE marketlens_import.local_auction_snapshots DISABLE TRIGGER USER`)
	for i := 0; i < 10; i++ {
		if err := insertSaved(ctx, d, r, 100); err != nil {
			t.Fatal(err)
		}
	}
	d.Exec(t, `ALTER TABLE marketlens_import.local_auction_snapshots ENABLE ALWAYS TRIGGER saved_name_ins,
		ENABLE ALWAYS TRIGGER saved_name_del, ENABLE ALWAYS TRIGGER saved_name_upd, ENABLE ALWAYS TRIGGER saved_name_trunc`)
	steps := 0
	for {
		var n int
		if err := d.Pool.QueryRow(ctx, `SELECT wc.saved_name_bootstrap(1)`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		if n == 0 {
			break
		}
		steps++
		if steps == 2 {
			// Writes during the bootstrap are logged and folded.
			if err := insertSaved(ctx, d, r, 20); err != nil {
				t.Fatal(err)
			}
			d.Exec(t, `DELETE FROM marketlens_import.local_auction_snapshots WHERE item_id % 7 = 0`)
		}
	}
	if steps < 3 {
		t.Fatalf("bootstrap took %d steps; want several pages", steps)
	}
	runSavedNames(t, d)
	compareSavedNames(t, d, "bootstrap")
}

// deploy/rollback-saved-names.sql removes every 3020 object, and 3020 applies
// again afterwards.
func TestSavedNamesRollbackSQL(t *testing.T) {
	d := testkit.New(t)
	ctx := context.Background()
	r := rand.New(rand.NewSource(9))
	if err := insertSaved(ctx, d, r, 50); err != nil {
		t.Fatal(err)
	}
	runSavedNames(t, d)
	rollback, err := os.ReadFile("../../../deploy/rollback-saved-names.sql")
	if err != nil {
		t.Fatal(err)
	}
	d.Exec(t, "BEGIN;\n"+string(rollback)+"\nCOMMIT;")
	var left int
	if err := d.Pool.QueryRow(ctx, `SELECT
		(SELECT count(*) FROM pg_proc WHERE proname LIKE 'saved_name%') +
		(SELECT count(*) FROM pg_class WHERE relname LIKE 'saved_name%' OR relname LIKE 'saved_item_name%') +
		(SELECT count(*) FROM pg_trigger WHERE tgname LIKE 'saved_name%') +
		(SELECT count(*) FROM wc.job WHERE name = 'serve_saved_names') +
		(SELECT count(*) FROM wc.schema_migrations WHERE version = 3020)`).Scan(&left); err != nil || left != 0 {
		t.Fatalf("rollback left %d objects (%v)", left, err)
	}
	if err := insertSaved(ctx, d, r, 5); err != nil {
		t.Fatal(err)
	}
	mig, err := os.ReadFile("../../../db/migrations/3020_saved_item_names.sql")
	if err != nil {
		t.Fatal(err)
	}
	d.Exec(t, "BEGIN;\n"+string(mig)+"\nCOMMIT;")
	for !bootstrapped(t, d) {
		runSavedNames(t, d)
	}
	compareSavedNames(t, d, "reapplied")
}
