package rolling

import (
	"context"
	"testing"
)

func TestBootstrapBoundsHighWaterAndRestart(t *testing.T) {
	db, e, today := fixtureEngine(t)
	ctx := context.Background()
	if _, err := e.Bootstrap(ctx, db.Pool, 100); err == nil {
		t.Fatal("bootstrap without change capture")
	}
	db.Exec(t, `UPDATE wc.feed_consumer SET enabled=true WHERE name='rolling_activity';
	 INSERT INTO wc.character_identity(edition,region) SELECT 'retail','us' FROM generate_series(1,250)`)
	db.Exec(t, `INSERT INTO rolling_fixture SELECT 'retail',id,'edition','retail',$1 FROM wc.character_identity`, *today)
	if n, err := e.Bootstrap(ctx, db.Pool, 100); err != nil || n != 100 {
		t.Fatal(n, err)
	}
	assertCounts(t, db, "edition", "retail", Counts{100, 0, 100, 0, 100, 100, 0})
	// A later identity is excluded from the frozen bootstrap and belongs to the
	// feed. A newly constructed engine resumes the durable cursor after restart.
	db.Exec(t, `INSERT INTO wc.character_identity(edition,region) VALUES('retail','us')`)
	restarted := *e
	if n, err := restarted.Bootstrap(ctx, db.Pool, 100); err != nil || n != 100 {
		t.Fatal(n, err)
	}
	if n, err := restarted.Bootstrap(ctx, db.Pool, 100); err != nil || n != 50 {
		t.Fatal(n, err)
	}
	assertCounts(t, db, "edition", "retail", Counts{250, 0, 250, 0, 250, 250, 0})
	var done, published bool
	var through int64
	if err := db.Pool.QueryRow(ctx, `SELECT done,published,through_identity FROM wc.rolling_bootstrap`).Scan(&done, &published, &through); err != nil || !done || published || through != 250 {
		t.Fatal(done, published, through, err)
	}
	if n, err := restarted.Bootstrap(ctx, db.Pool, 100); err != nil || n != 0 {
		t.Fatal(n, err)
	}
}
