package maint

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"wowcensus.io/go-site/internal/testkit"
)

const tables = `
CREATE TABLE IF NOT EXISTS marketlens_import.history (game text, id bigint, ts bigint, mv bigint, PRIMARY KEY (game, id, ts));
CREATE TABLE IF NOT EXISTS marketlens_import.character_pull_receipts (id bigserial PRIMARY KEY, received_at timestamptz NOT NULL);
CREATE TABLE IF NOT EXISTS marketlens_import.characters (game text, source_game text, character_key text, last_seen bigint,
  PRIMARY KEY (game, source_game, character_key));
SELECT wc.install_legacy_feed();
`

func count(t *testing.T, d *testkit.DB, sql string) int {
	t.Helper()
	var n int
	if err := d.Pool.QueryRow(context.Background(), sql).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// Same rules as live's procedures: the last 7 days keep everything; older rows
// in the window keep the newest per item per month; observations and receipts
// older than 30 days go, and old observations emit nothing.
func TestRetention(t *testing.T) {
	d := testkit.New(t)
	d.Exec(t, tables)
	ctx := context.Background()
	now := time.Now().Unix()
	day := now / 86400
	// Two items, one scan a day for 20 days, half a day off the 7-day cutoff so
	// the expected count and the job never straddle it.
	d.Exec(t, `INSERT INTO marketlens_import.local_auction_snapshots (source_game, game, item_id, captured_at, source_sha256)
		SELECT 'classic', 'realm:us:classic:A', i, $1 - k * 86400 - 43200, 'x' FROM generate_series(1, 2) i, generate_series(0, 19) k`, now)
	d.Exec(t, `INSERT INTO marketlens_import.history (game, id, ts, mv)
		SELECT 'realm:us:classic:A', i, $1 - k, 1 FROM generate_series(1, 2) i, generate_series(0, 19) k`, day)
	d.Exec(t, `INSERT INTO marketlens_import.character_observations (game, source_game, character_key, day, sightings, first_seen, last_seen)
		SELECT 'realm:us:classic:A', 'classic', 'k' || i, $1 - k, 1, 0, 0 FROM generate_series(1, 3) i, generate_series(0, 40) k`, day)
	d.Exec(t, `INSERT INTO marketlens_import.character_pull_receipts (received_at)
		SELECT now() - make_interval(days => k) FROM generate_series(0, 40) k`)
	d.Exec(t, `DELETE FROM wc.feed_pending`)

	wantSnap := count(t, d, `SELECT count(*) FROM marketlens_import.local_auction_snapshots WHERE captured_at >= extract(epoch FROM now() - interval '7 days')::bigint`) +
		count(t, d, `SELECT count(DISTINCT (item_id, date_trunc('month', to_timestamp(captured_at) AT TIME ZONE 'UTC')))
		  FROM marketlens_import.local_auction_snapshots WHERE captured_at < extract(epoch FROM now() - interval '7 days')::bigint`)
	wantHist := count(t, d, `SELECT count(*) FROM marketlens_import.history WHERE ts >= extract(epoch FROM now())::bigint / 86400 - 7`) +
		count(t, d, `SELECT count(DISTINCT (id, date_trunc('month', date '1970-01-01' + ts::int)))
		  FROM marketlens_import.history WHERE ts < extract(epoch FROM now())::bigint / 86400 - 7`)

	if _, err := auctionRetention(ctx, d.Pool); err != nil {
		t.Fatal(err)
	}
	if _, err := dataRetention(ctx, d.Pool); err != nil {
		t.Fatal(err)
	}
	if n := count(t, d, `SELECT count(*) FROM marketlens_import.local_auction_snapshots`); n != wantSnap {
		t.Fatalf("snapshots = %d, want %d", n, wantSnap)
	}
	if n := count(t, d, `SELECT count(*) FROM marketlens_import.history`); n != wantHist {
		t.Fatalf("history = %d, want %d", n, wantHist)
	}
	if n := count(t, d, `SELECT count(*) FROM marketlens_import.character_observations`); n != 3*31 {
		t.Fatalf("observations = %d, want %d", n, 3*31)
	}
	if n := count(t, d, `SELECT count(*) FROM marketlens_import.character_pull_receipts`); n != 30 {
		t.Fatalf("receipts = %d, want 30", n)
	}
	if n := count(t, d, `SELECT count(*) FROM wc.feed_pending`); n != 0 {
		t.Fatalf("retention emitted %d feed items", n)
	}
	// A normal delete still emits.
	d.Exec(t, `DELETE FROM marketlens_import.character_observations WHERE character_key = 'k1'`)
	if n := count(t, d, `SELECT count(*) FROM wc.feed_pending`); n == 0 {
		t.Fatal("ordinary delete emitted nothing")
	}
}

func TestDiskGuard(t *testing.T) {
	d := testkit.New(t)
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "pgsql_tmp999999.0"), make([]byte, 10), 0o600)
	var logs []string
	g := &DiskGuard{Pool: d.Pool, Path: dir, TempDir: dir, Warn: 5 << 30, Cancel: 2 << 30,
		Logf: func(f string, a ...any) { logs = append(logs, f) }}
	g.Free = func(string) (uint64, error) { return 10 << 30, nil }
	if pid, err := g.Check(context.Background()); err != nil || pid != 0 || len(logs) != 0 {
		t.Fatalf("plenty free: pid %d err %v logs %v", pid, err, logs)
	}
	g.Free = func(string) (uint64, error) { return 1 << 30, nil }
	if pid, err := g.Check(context.Background()); err != nil || pid != 0 {
		t.Fatalf("small temp user: pid %d err %v", pid, err)
	}
	if len(logs) != 2 || !strings.Contains(logs[1], "nothing cancelled") {
		t.Fatalf("logs %v", logs)
	}
}

// A bloated wc index is rebuilt; a compact one is left alone.
func TestReindex(t *testing.T) {
	d := testkit.New(t)
	ctx := context.Background()
	minReindexBytes = 1 << 20
	defer func() { minReindexBytes = 64 << 20 }()
	// Fill, then delete 95%: the btree keeps its pages after VACUUM, so the
	// index is many times what a rebuild of the remaining rows needs.
	d.Exec(t, `CREATE TABLE wc.reindex_probe (k bigint PRIMARY KEY, n bigint NOT NULL);
		CREATE INDEX reindex_probe_n ON wc.reindex_probe (n);
		INSERT INTO wc.reindex_probe SELECT i, i FROM generate_series(1, 600000) i;
		DELETE FROM wc.reindex_probe WHERE k % 20 <> 0`)
	d.Exec(t, `VACUUM ANALYZE wc.reindex_probe`)
	size := func() int {
		return count(t, d, `SELECT (pg_relation_size('wc.reindex_probe_n') >> 20)::int`)
	}
	before := size()
	n, err := reindex(ctx, d.Pool)
	if err != nil {
		t.Fatal(err)
	}
	if after := size(); n == 0 || after*2 > before {
		t.Fatalf("rebuilt %d indexes, reindex_probe_n %d MiB -> %d MiB", n, before, after)
	}
	if n2, err := reindex(ctx, d.Pool); err != nil || n2 != 0 {
		t.Fatalf("second pass rebuilt %d (%v)", n2, err)
	}
}
