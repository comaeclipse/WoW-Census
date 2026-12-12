package rolling

import (
	"context"
	"fmt"
	"github.com/jackc/pgx/v5"
	"sync"
	"testing"
	"time"
	"wowcensus.io/go-site/internal/worker/feed"
)

func TestConcurrentSourceCommitRemainsPendingUntilApplied(t *testing.T) {
	db, e, today := fixtureEngine(t)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	db.Exec(t, `UPDATE wc.feed_consumer SET enabled=true WHERE name='rolling_activity'`)
	db.Exec(t, `INSERT INTO rolling_fixture VALUES('retail',1,'edition','retail',$1)`, *today-40)
	db.Exec(t, `SELECT wc.feed_emit('character','retail','{1}')`)
	read, release := make(chan struct{}), make(chan struct{})
	original := e.Read
	var once sync.Once
	e.Read = func(ctx context.Context, tx pgx.Tx, keys []Key, today int) (map[Key][]Evidence, error) {
		facts, err := original(ctx, tx, keys, today)
		once.Do(func() {
			close(read)
			select {
			case <-release:
			case <-ctx.Done():
			}
		})
		return facts, err
	}
	consumer := feed.Consumer{Pool: db.Pool, Name: Consumer, Owner: "rolling-fixture", Lease: time.Minute}
	finished := make(chan error, 1)
	go func() { _, err := consumer.Process(ctx, 100, e.Apply); finished <- err }()
	select {
	case <-read:
	case <-ctx.Done():
		t.Fatal("source read did not start")
	}
	// The importer can commit while the aggregation transaction is processing.
	err := pgx.BeginFunc(ctx, db.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `UPDATE rolling_fixture SET day=$1`, *today); err != nil {
			return err
		}
		return feed.Emit(ctx, tx, "character", "retail", []string{"1"})
	})
	close(release)
	if err != nil {
		t.Fatal("source commit blocked/failed", err)
	}
	if err = <-finished; err != nil {
		t.Fatal(err)
	}
	assertCounts(t, db, "edition", "retail", Counts{0, 0, 0, 1, 1, 1, 1})
	var pending int
	if err = db.Pool.QueryRow(ctx, `SELECT count(*) FROM wc.feed_pending WHERE consumer=$1`, Consumer).Scan(&pending); err != nil || pending != 1 {
		t.Fatal("concurrent event lost", pending, err)
	}
	if n, err := consumer.Process(ctx, 100, e.Apply); err != nil || n != 1 {
		t.Fatal(n, err)
	}
	assertCounts(t, db, "edition", "retail", Counts{1, 0, 1, 0, 1, 1, 0})
	if err = db.Pool.QueryRow(ctx, `SELECT count(*) FROM wc.feed_pending WHERE consumer=$1`, Consumer).Scan(&pending); err != nil || pending != 0 {
		t.Fatal(pending, err)
	}
	// A consumer failure after all counter work, before ack, rolls back the work
	// and retains the change. Simulate lease recovery, then apply once.
	db.Exec(t, `DELETE FROM rolling_fixture; SELECT wc.feed_emit('character','retail','{1}')`)
	if _, err = consumer.Process(ctx, 100, func(ctx context.Context, tx pgx.Tx, items []feed.Item) error {
		if err := e.Apply(ctx, tx, items); err != nil {
			return err
		}
		return fmt.Errorf("simulated crash before ack")
	}); err == nil {
		t.Fatal("expected failure")
	}
	assertCounts(t, db, "edition", "retail", Counts{1, 0, 1, 0, 1, 1, 0})
	db.Exec(t, `UPDATE wc.feed_pending SET lease_until=now()-interval '1 second' WHERE consumer='rolling_activity'`)
	if n, err := consumer.Process(ctx, 100, e.Apply); err != nil || n != 1 {
		t.Fatal(n, err)
	}
	assertCounts(t, db, "edition", "retail", Counts{})
}
