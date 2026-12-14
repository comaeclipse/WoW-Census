package feed_test

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"wowcensus.io/go-site/internal/testkit"
	"wowcensus.io/go-site/internal/worker/feed"
)

// A toy census: characters per realm, maintained incrementally from the feed
// with the state-based contract (current state minus applied contribution).
const fixture = `
CREATE TABLE ch (id text PRIMARY KEY, realm text NOT NULL);
CREATE TABLE realm_count (realm text PRIMARY KEY, n bigint NOT NULL);
CREATE TABLE applied (id text PRIMARY KEY, realm text);
CREATE TABLE realm_count_b (realm text PRIMARY KEY, n bigint NOT NULL);
CREATE TABLE applied_b (id text PRIMARY KEY, realm text);
INSERT INTO wc.feed_consumer (name, owner, kinds) VALUES ('census', 'claude', '{character}'), ('other', 'grok', '{character}') ON CONFLICT (name) DO NOTHING;
`

func setup(t *testing.T) *testkit.DB {
	d := testkit.New(t)
	d.Exec(t, fixture)
	return d
}

func TestProgressIncludesCommittedReemittedWork(t *testing.T) {
	d := setup(t)
	ctx := context.Background()
	write(t, d, "paged", "Realm")
	c := consumer(d, "census", "progress")
	page := 0
	apply := func(ctx context.Context, tx pgx.Tx, items []feed.Item) error {
		page++
		if page < 3 {
			return feed.Emit(ctx, tx, "character", "test", []string{"paged"})
		}
		return nil
	}
	for step := 1; step <= 3; step++ {
		p, err := c.ProcessBatch(ctx, 1, apply)
		wantCompleted := 0
		if step == 3 {
			wantCompleted = 1
		}
		if err != nil || p.Applied != 1 || p.Completed != wantCompleted {
			t.Fatal(step, p, err)
		}
	}
	p, err := c.ProcessBatch(ctx, 1, apply)
	if err != nil || p.Applied != 0 || p.Completed != 0 || page != 3 {
		t.Fatal("completed work not idle", p, page, err)
	}
}

func write(t *testing.T, d *testkit.DB, id, realm string) {
	t.Helper()
	ctx := context.Background()
	err := pgx.BeginFunc(ctx, d.Pool, func(tx pgx.Tx) error {
		var err error
		if realm == "" {
			_, err = tx.Exec(ctx, `DELETE FROM ch WHERE id = $1`, id)
		} else {
			_, err = tx.Exec(ctx, `INSERT INTO ch VALUES ($1, $2) ON CONFLICT (id) DO UPDATE SET realm = excluded.realm
				WHERE ch.realm IS DISTINCT FROM excluded.realm`, id, realm)
		}
		if err != nil {
			return err
		}
		return feed.Emit(ctx, tx, "character", "test", []string{id})
	})
	if err != nil {
		t.Fatal(err)
	}
}

func applier(counts, applied string, fail func() error) feed.Apply {
	return func(ctx context.Context, tx pgx.Tx, items []feed.Item) error {
		delta := map[string]int{}
		for _, it := range items {
			if _, err := tx.Exec(ctx, fmt.Sprintf(`INSERT INTO %s (id) VALUES ($1) ON CONFLICT DO NOTHING`, applied), it.Key); err != nil {
				return err
			}
			var old *string
			if err := tx.QueryRow(ctx, fmt.Sprintf(`SELECT realm FROM %s WHERE id = $1 FOR UPDATE`, applied), it.Key).Scan(&old); err != nil {
				return err
			}
			var cur *string
			err := tx.QueryRow(ctx, `SELECT realm FROM ch WHERE id = $1`, it.Key).Scan(&cur)
			if err != nil && !errors.Is(err, pgx.ErrNoRows) {
				return err
			}
			if old != nil {
				delta[*old]--
			}
			if cur != nil {
				delta[*cur]++
			}
			if _, err := tx.Exec(ctx, fmt.Sprintf(`UPDATE %s SET realm = $2 WHERE id = $1`, applied), it.Key, cur); err != nil {
				return err
			}
			if fail != nil {
				if err := fail(); err != nil {
					return err
				}
			}
		}
		// Aggregate rows are always updated in key order (no deadlocks).
		realms := make([]string, 0, len(delta))
		for r, n := range delta {
			if n != 0 {
				realms = append(realms, r)
			}
		}
		sort.Strings(realms)
		for _, r := range realms {
			if _, err := tx.Exec(ctx, fmt.Sprintf(`INSERT INTO %s VALUES ($1, $2) ON CONFLICT (realm) DO UPDATE SET n = %[1]s.n + excluded.n`, counts), r, delta[r]); err != nil {
				return err
			}
		}
		return nil
	}
}

func consumer(d *testkit.DB, name, owner string) *feed.Consumer {
	return &feed.Consumer{Pool: d.Pool, Name: name, Owner: owner, Lease: time.Minute}
}

func drain(t *testing.T, c *feed.Consumer, apply feed.Apply) {
	t.Helper()
	for i := 0; i < 100; i++ {
		n, err := c.Process(context.Background(), 50, apply)
		if err != nil {
			t.Fatal(err)
		}
		if n == 0 {
			return
		}
	}
	t.Fatal("feed did not drain")
}

// check compares the maintained counts with a full recount.
func check(t *testing.T, d *testkit.DB, counts string) {
	t.Helper()
	var diff int
	err := d.Pool.QueryRow(context.Background(), fmt.Sprintf(`SELECT count(*) FROM (
		(SELECT realm, n FROM %s WHERE n <> 0 EXCEPT SELECT realm, count(*) FROM ch GROUP BY realm)
		UNION ALL
		(SELECT realm, count(*) FROM ch GROUP BY realm EXCEPT SELECT realm, n FROM %s WHERE n <> 0)) x`, counts, counts)).Scan(&diff)
	if err != nil {
		t.Fatal(err)
	}
	if diff != 0 {
		t.Fatalf("%s differs from a full recount in %d rows", counts, diff)
	}
}

func pending(t *testing.T, d *testkit.DB, consumer string) int {
	var n int
	if err := d.Pool.QueryRow(context.Background(), `SELECT count(*) FROM wc.feed_pending WHERE consumer = $1`, consumer).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestDuplicateEmitsAreOneRow(t *testing.T) {
	d := setup(t)
	for i := 0; i < 5; i++ {
		write(t, d, "a", "r1")
	}
	if n := pending(t, d, "census"); n != 1 {
		t.Fatalf("pending = %d, want 1", n)
	}
	drain(t, consumer(d, "census", "w1"), applier("realm_count", "applied", nil))
	check(t, d, "realm_count")
}

func TestChangeDuringProcessingIsNotLost(t *testing.T) {
	d := setup(t)
	write(t, d, "a", "r1")
	c := consumer(d, "census", "w1")
	apply := applier("realm_count", "applied", nil)
	// The change lands after the claim and after the worker read the state.
	mid := func(ctx context.Context, tx pgx.Tx, items []feed.Item) error {
		if err := apply(ctx, tx, items); err != nil {
			return err
		}
		write(t, d, "a", "r2")
		return nil
	}
	if _, err := c.Process(context.Background(), 10, mid); err != nil {
		t.Fatal(err)
	}
	if n := pending(t, d, "census"); n != 1 {
		t.Fatalf("pending after mid-processing change = %d, want 1", n)
	}
	drain(t, c, apply)
	check(t, d, "realm_count")
}

func TestCrashRollsBackAndRetryDoesNotDoubleCount(t *testing.T) {
	d := setup(t)
	for i := 0; i < 20; i++ {
		write(t, d, fmt.Sprint("c", i), "r1")
	}
	crashed := false
	crash := func() error {
		if !crashed {
			crashed = true
			return errors.New("simulated crash after partial apply")
		}
		return nil
	}
	c := consumer(d, "census", "w1")
	if _, err := c.Process(context.Background(), 50, applier("realm_count", "applied", crash)); err != nil {
		t.Fatal(err)
	}
	// The failed item is backed off; clear the backoff to retry now.
	d.Exec(t, `UPDATE wc.feed_pending SET lease_until = NULL`)
	drain(t, c, applier("realm_count", "applied", nil))
	check(t, d, "realm_count")
}

func TestExpiredLeaseOverlapDoesNotDoubleCount(t *testing.T) {
	d := setup(t)
	for i := 0; i < 50; i++ {
		write(t, d, fmt.Sprint("c", i), "r1")
	}
	a := &feed.Consumer{Pool: d.Pool, Name: "census", Owner: "wa", Lease: time.Millisecond}
	b := &feed.Consumer{Pool: d.Pool, Name: "census", Owner: "wb", Lease: time.Minute}
	itemsA, err := a.Claim(context.Background(), 50)
	if err != nil {
		t.Fatal(err)
	}
	time.Sleep(10 * time.Millisecond) // a's lease expires while it is still working
	drain(t, b, applier("realm_count", "applied", nil))
	// a finishes late: same state, so its difference is zero, and its ack is a no-op.
	err = pgx.BeginFunc(context.Background(), d.Pool, func(tx pgx.Tx) error {
		if err := applier("realm_count", "applied", nil)(context.Background(), tx, itemsA); err != nil {
			return err
		}
		_, err := a.Ack(context.Background(), tx, itemsA)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	check(t, d, "realm_count")
}

func TestDeleteTransferAndOutOfOrder(t *testing.T) {
	d := setup(t)
	c := consumer(d, "census", "w1")
	apply := applier("realm_count", "applied", nil)
	write(t, d, "a", "r1")
	write(t, d, "b", "r1")
	drain(t, c, apply)
	write(t, d, "a", "r2") // realm transfer
	write(t, d, "b", "")   // deletion
	write(t, d, "a", "r3") // a second change before the first is processed
	drain(t, c, apply)
	check(t, d, "realm_count")
	var n int
	if err := d.Pool.QueryRow(context.Background(), `SELECT coalesce(sum(n), 0) FROM realm_count`).Scan(&n); err != nil || n != 1 {
		t.Fatalf("total = %d (%v), want 1", n, err)
	}
}

func TestConsumersAcknowledgeIndependently(t *testing.T) {
	d := setup(t)
	for i := 0; i < 10; i++ {
		write(t, d, fmt.Sprint("c", i), "r1")
	}
	drain(t, consumer(d, "census", "w1"), applier("realm_count", "applied", nil))
	if n := pending(t, d, "other"); n != 10 {
		t.Fatalf("other consumer pending = %d, want 10", n)
	}
	drain(t, consumer(d, "other", "w2"), applier("realm_count_b", "applied_b", nil))
	check(t, d, "realm_count")
	check(t, d, "realm_count_b")
}

func TestConcurrentWritersAndWorkers(t *testing.T) {
	d := setup(t)
	apply := applier("realm_count", "applied", nil)
	var wg sync.WaitGroup
	for w := 0; w < 4; w++ {
		wg.Add(1)
		go func(w int) {
			defer wg.Done()
			for i := 0; i < 200; i++ {
				write(t, d, fmt.Sprint("c", (i*7+w)%60), fmt.Sprint("r", (i+w)%5))
			}
		}(w)
	}
	stop := make(chan struct{})
	var ww sync.WaitGroup
	for w := 0; w < 3; w++ {
		ww.Add(1)
		go func(w int) {
			defer ww.Done()
			c := consumer(d, "census", fmt.Sprint("w", w))
			// A concurrent emitter can keep a skipped ack leased (3022).
			// Exercise real expiry without sleeping for the production lease.
			c.Lease = 2 * time.Second
			for {
				select {
				case <-stop:
					return
				default:
				}
				if _, err := c.Process(context.Background(), 20, apply); err != nil {
					t.Error(err)
					return
				}
			}
		}(w)
	}
	wg.Wait()
	close(stop)
	ww.Wait()
	final := consumer(d, "census", "final")
	deadline := time.Now().Add(5 * time.Second)
	for pending(t, d, "census") != 0 {
		if time.Now().After(deadline) {
			t.Fatal("pending changes after lease expiry")
		}
		drain(t, final, apply)
		if pending(t, d, "census") != 0 {
			time.Sleep(50 * time.Millisecond)
		}
	}
	check(t, d, "realm_count")
}
