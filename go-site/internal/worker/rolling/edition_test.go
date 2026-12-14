package rolling

import (
	"context"
	"testing"
	"time"

	"wowcensus.io/go-site/internal/worker/feed"
)

func TestScopedBootstrapSparseResumeAndGlobalTail(t *testing.T) {
	db, e, today := fixtureEngine(t)
	ctx := context.Background()
	*today = Day(time.Now())
	db.Exec(t, `
 UPDATE wc.job SET enabled=true WHERE name='rolling_bootstrap';
 INSERT INTO wc.rolling_edition_bootstrap(edition) VALUES('classic');
 INSERT INTO wc.character_identity(edition,region) SELECT 'retail','us' FROM generate_series(1,4096);
 INSERT INTO wc.character_identity(edition,region) VALUES ('classic','us'),('classic','us');
 UPDATE wc.feed_consumer SET enabled=true WHERE name='rolling_activity'`)
	db.Exec(t, `INSERT INTO rolling_fixture SELECT edition,id,'edition',edition,$1 FROM wc.character_identity`, *today)
	step := func(want int64) {
		t.Helper()
		restarted := *e
		if n, err := restarted.Bootstrap(ctx, db.Pool, 1); err != nil || n != want {
			t.Fatal(n, err)
		}
	}
	// Exercise fallback first, then resume through the edition index.
	db.Exec(t, "DROP INDEX wc.rolling_edition_seek")
	step(0)
	db.Exec(t, "CREATE INDEX rolling_edition_seek ON wc.character_identity(edition,id)")
	db.Exec(t, `INSERT INTO wc.character_identity(edition,region) VALUES ('classic','us')`)
	step(1)
	step(1)
	var ok bool
	err := db.Pool.QueryRow(ctx, `SELECT s.done AND s.after_identity=b.through_identity AND b.through_identity=4098
  AND NOT b.done AND b.after_identity=0 AND NOT j.enabled AND NOT b.published
  AND (SELECT count(*) FROM wc.rolling_member)=2
 FROM wc.rolling_bootstrap b,wc.rolling_edition_bootstrap s,wc.job j WHERE j.name='rolling_bootstrap'`).Scan(&ok)
	if err != nil || !ok {
		t.Fatal(ok, err)
	}
	db.Exec(t, `UPDATE wc.job SET enabled=true WHERE name='rolling_expire';
	 INSERT INTO wc.rolling_release VALUES('classic',(now() AT TIME ZONE 'UTC')::date-date '1970-01-01',
	  4098,repeat('b',64),true,true,true,false)`)
	err = db.Pool.QueryRow(ctx, `SELECT EXISTS(SELECT FROM wc.rolling_ready WHERE edition='classic')`).Scan(&ok)
	if err != nil || ok {
		t.Fatal("concurrent insert must block readiness", ok, err)
	}
	consumer := feed.Consumer{Pool: db.Pool, Name: Consumer, Owner: "scoped-fixture", Lease: time.Minute}
	if n, err := consumer.Process(ctx, 128, e.Apply); err != nil || n != 1 {
		t.Fatal(n, err)
	}
	for _, through := range []int{4098, 4097} {
		db.Exec(t, "UPDATE wc.rolling_release SET through_identity=$1", through)
		err = db.Pool.QueryRow(ctx, `SELECT EXISTS(SELECT FROM wc.rolling_ready WHERE edition='classic')`).Scan(&ok)
		if err != nil || ok != (through == 4098) {
			t.Fatal(through, ok, err)
		}
	}
	// A later explicitly admitted global tail skips already applied keys.
	db.Exec(t, `UPDATE wc.job SET enabled=true WHERE name='rolling_bootstrap';
 UPDATE wc.rolling_bootstrap SET after_identity=4095;
 DELETE FROM rolling_fixture WHERE edition='classic'`)
	if n, err := e.Bootstrap(ctx, db.Pool, 8); err != nil || n != 3 {
		t.Fatal(n, err)
	}
	err = db.Pool.QueryRow(ctx, `SELECT (n7,p7,n30,p30,n60,nall,pall)=(2,0,2,0,2,2,0)
	 FROM wc.rolling_totals WHERE edition='classic' AND kind='edition' AND key='classic'`).Scan(&ok)
	if err != nil || !ok {
		t.Fatal(ok, err)
	}
	assertCounts(t, db, "edition", "retail", Counts{1, 0, 1, 0, 1, 1, 0})
}
