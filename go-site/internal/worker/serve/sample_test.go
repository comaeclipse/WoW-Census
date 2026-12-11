package serve_test

import (
	"context"
	"errors"
	"sort"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"wowcensus.io/go-site/internal/testkit"
	"wowcensus.io/go-site/internal/worker/feed"
	"wowcensus.io/go-site/internal/worker/serve"
)

const fixture = `
CREATE TABLE armory_src (
    edition text NOT NULL,
    key text NOT NULL,
    seen_at timestamptz,
    PRIMARY KEY (edition, key)
);
INSERT INTO wc.feed_consumer (name, owner, kinds)
VALUES ('serve_armory_sample', 'grok', '{armory_profile}')
ON CONFLICT (name) DO UPDATE SET enabled = true, kinds = excluded.kinds;
`

func setup(t *testing.T, limit int) (*testkit.DB, *serve.Membership, *feed.Consumer) {
	t.Helper()
	d := testkit.New(t)
	d.Exec(t, fixture)
	m := &serve.Membership{Sample: serve.ArmorySample, Kind: serve.ArmoryKind, Limit: limit, Source: sampleSource}
	c := &feed.Consumer{Pool: d.Pool, Name: serve.ArmoryConsumer, Owner: "test", Lease: time.Minute}
	return d, m, c
}

func sampleSource(ctx context.Context, tx pgx.Tx, edition, key string) (serve.Login, error) {
	var seen *time.Time
	err := tx.QueryRow(ctx, `SELECT seen_at FROM armory_src WHERE edition = $1 AND key = $2`, edition, key).Scan(&seen)
	if errors.Is(err, pgx.ErrNoRows) {
		return serve.Login{Gone: true}, nil
	}
	return serve.Login{At: seen}, err
}

func ts(sec int) time.Time {
	return time.Unix(int64(sec), 0).UTC()
}

func write(t *testing.T, d *testkit.DB, edition, key string, seen *time.Time) {
	t.Helper()
	ctx := context.Background()
	err := pgx.BeginFunc(ctx, d.Pool, func(tx pgx.Tx) error {
		var err error
		if seen == nil {
			_, err = tx.Exec(ctx, `DELETE FROM armory_src WHERE edition = $1 AND key = $2`, edition, key)
		} else {
			_, err = tx.Exec(ctx, `INSERT INTO armory_src (edition, key, seen_at) VALUES ($1, $2, $3)
				ON CONFLICT (edition, key) DO UPDATE SET seen_at = excluded.seen_at
				WHERE armory_src.seen_at IS DISTINCT FROM excluded.seen_at`, edition, key, *seen)
		}
		if err != nil {
			return err
		}
		return feed.Emit(ctx, tx, serve.ArmoryKind, edition, []string{key})
	})
	if err != nil {
		t.Fatal(err)
	}
}

func process(t *testing.T, c *feed.Consumer, m *serve.Membership) {
	t.Helper()
	n, err := c.Process(context.Background(), 50, m.Apply)
	if err != nil {
		t.Fatal(err)
	}
	if n == 0 {
		t.Fatal("processed nothing")
	}
}

func members(t *testing.T, d *testkit.DB, edition string) []string {
	t.Helper()
	rows, err := d.Pool.Query(context.Background(), `SELECT key FROM wc_serve.sample_seen
		WHERE sample = $1 AND edition = $2 AND in_sample ORDER BY key COLLATE "C"`, serve.ArmorySample, edition)
	if err != nil {
		t.Fatal(err)
	}
	out, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func takeInvalidations(t *testing.T, d *testkit.DB) []string {
	t.Helper()
	rows, err := d.Pool.Query(context.Background(), `SELECT key FROM wc.page_invalidation WHERE scope = $1 ORDER BY key`, serve.SampleScope+":"+serve.ArmorySample)
	if err != nil {
		t.Fatal(err)
	}
	out, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	d.Exec(t, `DELETE FROM wc.page_invalidation`)
	return out
}

func equalKeys(got, want []string) bool {
	if len(got) != len(want) {
		return false
	}
	g := append([]string(nil), got...)
	w := append([]string(nil), want...)
	sort.Strings(g)
	sort.Strings(w)
	for i := range g {
		if g[i] != w[i] {
			return false
		}
	}
	return true
}

func TestSampleEnterExit(t *testing.T) {
	d, m, c := setup(t, 3)
	ed := "retail"
	for _, row := range []struct {
		key string
		sec int
	}{{"a", 10}, {"b", 20}, {"c", 30}, {"d", 40}, {"e", 50}} {
		seen := ts(row.sec)
		write(t, d, ed, row.key, &seen)
	}
	process(t, c, m)
	if got, want := members(t, d, ed), []string{"c", "d", "e"}; !equalKeys(got, want) {
		t.Fatalf("initial members %v, want %v", got, want)
	}
	takeInvalidations(t, d)

	// Still outside the cutoff: no page purge.
	seen := ts(25)
	write(t, d, ed, "b", &seen)
	process(t, c, m)
	if got := members(t, d, ed); !equalKeys(got, []string{"c", "d", "e"}) {
		t.Fatalf("after outside update %v", got)
	}
	if got := takeInvalidations(t, d); len(got) != 0 {
		t.Fatalf("outside update invalidated %v", got)
	}

	// a enters, c falls below the new cutoff and leaves.
	seen = ts(60)
	write(t, d, ed, "a", &seen)
	process(t, c, m)
	if got, want := members(t, d, ed), []string{"a", "d", "e"}; !equalKeys(got, want) {
		t.Fatalf("after enter %v, want %v", got, want)
	}
	if got, want := takeInvalidations(t, d), []string{"edition/retail", "retail/a", "retail/c"}; !equalKeys(got, want) {
		t.Fatalf("enter invalidation %v, want %v", got, want)
	}

	// Deleting a member promotes the next character back in.
	write(t, d, ed, "e", nil)
	process(t, c, m)
	if got, want := members(t, d, ed), []string{"a", "c", "d"}; !equalKeys(got, want) {
		t.Fatalf("after delete %v, want %v", got, want)
	}
	if got, want := takeInvalidations(t, d), []string{"edition/retail", "retail/c", "retail/e"}; !equalKeys(got, want) {
		t.Fatalf("delete invalidation %v, want %v", got, want)
	}

	// A member whose timestamp moves, and who stays in, still purges the page.
	seen = ts(70)
	write(t, d, ed, "a", &seen)
	process(t, c, m)
	if got, want := takeInvalidations(t, d), []string{"edition/retail", "retail/a"}; !equalKeys(got, want) {
		t.Fatalf("refresh invalidation %v, want %v", got, want)
	}

	// The same key emitted again, with no new timestamp, changes nothing.
	if err := feed.Emit(context.Background(), d.Pool, serve.ArmoryKind, ed, []string{"a"}); err != nil {
		t.Fatal(err)
	}
	process(t, c, m)
	if got := takeInvalidations(t, d); len(got) != 0 {
		t.Fatalf("duplicate delivery invalidated %v", got)
	}
	if got := members(t, d, ed); !equalKeys(got, []string{"a", "c", "d"}) {
		t.Fatalf("duplicate delivery members %v", got)
	}
}

func TestSampleCutoffTies(t *testing.T) {
	d, m, c := setup(t, 2)
	ed := "classic"
	for _, key := range []string{"p", "q", "r"} {
		seen := ts(5)
		write(t, d, ed, key, &seen)
	}
	process(t, c, m)
	if got := members(t, d, ed); !equalKeys(got, []string{"p", "q", "r"}) {
		t.Fatalf("tie group %v, want all three in", got)
	}
	seen := ts(6)
	write(t, d, ed, "s", &seen)
	process(t, c, m)
	if got := members(t, d, ed); !equalKeys(got, []string{"p", "q", "r", "s"}) {
		t.Fatalf("after one newer %v, cutoff timestamp still includes the tie", got)
	}
	seen = ts(7)
	write(t, d, ed, "t", &seen)
	process(t, c, m)
	if got, want := members(t, d, ed), []string{"s", "t"}; !equalKeys(got, want) {
		t.Fatalf("after cutoff rose %v, want %v", got, want)
	}
}

func TestSampleNullLogin(t *testing.T) {
	d, m, c := setup(t, 3)
	ed := "classic"
	seen := ts(10)
	write(t, d, ed, "dated", &seen)
	writeNull(t, d, ed, "blank")
	process(t, c, m)
	if got, want := members(t, d, ed), []string{"blank", "dated"}; !equalKeys(got, want) {
		t.Fatalf("under the limit %v, want %v", got, want)
	}
	for _, key := range []string{"n2", "n3"} {
		seen = ts(20)
		write(t, d, ed, key, &seen)
	}
	process(t, c, m)
	if got, want := members(t, d, ed), []string{"dated", "n2", "n3"}; !equalKeys(got, want) {
		t.Fatalf("at the limit a null login is out: %v, want %v", got, want)
	}
}

func writeNull(t *testing.T, d *testkit.DB, edition, key string) {
	t.Helper()
	ctx := context.Background()
	err := pgx.BeginFunc(ctx, d.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `INSERT INTO armory_src (edition, key, seen_at) VALUES ($1, $2, NULL)
			ON CONFLICT (edition, key) DO UPDATE SET seen_at = NULL`, edition, key); err != nil {
			return err
		}
		return feed.Emit(ctx, tx, serve.ArmoryKind, edition, []string{key})
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestSampleUnderfull(t *testing.T) {
	d, m, c := setup(t, 3)
	seen := ts(10)
	write(t, d, "sod", "only", &seen)
	process(t, c, m)
	if got := members(t, d, "sod"); !equalKeys(got, []string{"only"}) {
		t.Fatalf("underfull %v", got)
	}
	var nth *time.Time
	var n int
	if err := d.Pool.QueryRow(context.Background(), `SELECT nth_at, members FROM wc_serve.sample_edge
		WHERE sample = $1 AND edition = 'sod'`, serve.ArmorySample).Scan(&nth, &n); err != nil {
		t.Fatal(err)
	}
	if nth != nil || n != 1 {
		t.Fatalf("edge nth %v members %d, want open edge and 1", nth, n)
	}
}

func TestSampleApplyRollsBack(t *testing.T) {
	d, m, _ := setup(t, 3)
	seen := ts(10)
	ctx := context.Background()
	err := pgx.BeginFunc(ctx, d.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `INSERT INTO armory_src VALUES ('retail', 'a', $1)`, seen); err != nil {
			return err
		}
		if err := m.Apply(ctx, tx, []feed.Item{{Kind: serve.ArmoryKind, Edition: "retail", Key: "a"}}); err != nil {
			return err
		}
		return errors.New("boom")
	})
	if err == nil || err.Error() != "boom" {
		t.Fatalf("transaction error %v", err)
	}
	var n int
	if err := d.Pool.QueryRow(ctx, `SELECT count(*) FROM wc_serve.sample_seen`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 0 {
		t.Fatalf("rolled-back apply left %d rows", n)
	}
}
