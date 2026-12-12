package rolling

import (
	"context"
	"errors"
	"testing"
	"time"

	"wowcensus.io/go-site/internal/testkit"
	"wowcensus.io/go-site/internal/worker/feed"
	"wowcensus.io/go-site/internal/worker/sched"
)

func TestShadowAdmission(t *testing.T) {
	db, e, _ := fixtureEngine(t)
	ctx := sched.WithBudget(context.Background(), &sched.Budget{Pool: db.Pool})
	db.Exec(t, `UPDATE wc.feed_consumer SET enabled=true WHERE name='rolling_activity';
 INSERT INTO wc.character_identity(edition,region) VALUES('retail','us')`)
	release, err := sched.HoldBootstrap(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	if n, err := e.runBootstrap(ctx, db.Pool); n != 0 || !errors.Is(err, sched.ErrDeferred) {
		t.Fatal(n, err)
	}
	release()
	db.Exec(t, `INSERT INTO wc.census_collection_cursor(edition,game) VALUES('retail','test')`)
	if n, err := e.runBootstrap(ctx, db.Pool); n != 0 || !errors.Is(err, sched.ErrDeferred) {
		t.Fatal(n, err)
	}
	db.Exec(t, `DELETE FROM wc.census_collection_cursor`)
	if n, err := e.runBootstrap(ctx, db.Pool); n != 1 || err != nil {
		t.Fatal(n, err)
	}
	var enabled bool
	if err := db.Pool.QueryRow(ctx, `SELECT enabled FROM wc.job WHERE name='rolling_bootstrap'`).Scan(&enabled); err != nil || enabled {
		t.Fatal("completed bootstrap still scheduled", enabled, err)
	}
}

func TestCaptureRetractions(t *testing.T) {
	db := testkit.New(t)
	ctx := context.Background()
	c := feed.Consumer{Pool: db.Pool, Name: Consumer, Owner: "test", Lease: time.Minute}
	_, shadow := Shadow()
	drain := func() {
		t.Helper()
		if n, err := c.Process(ctx, 128, shadow.Apply); err != nil || n == 0 {
			t.Fatal(n, err)
		}
	}
	db.Exec(t, `INSERT INTO wc.character_identity(edition,region) SELECT 'retail','us' FROM generate_series(1,3);
 INSERT INTO marketlens_import.datasets(game,source_game) VALUES('g','retail');
 INSERT INTO wc.legacy_identity VALUES('retail','g','a',1);
 UPDATE wc.feed_consumer SET enabled=true WHERE name='rolling_activity';
 INSERT INTO marketlens_import.character_observations(game,source_game,character_key,day,first_seen,last_seen)
 VALUES('g','retail','a',(now() at time zone 'UTC')::date-date '1970-01-01',1,1)`)
	owner := func(id int) {
		t.Helper()
		drain()
		var got []int64
		if err := db.Pool.QueryRow(ctx, `SELECT coalesce(array_agg(identity),'{}') FROM wc.rolling_member`).Scan(&got); err != nil {
			t.Fatal(err)
		}
		if id == 0 && len(got) != 0 || id != 0 && (len(got) != 1 || got[0] != int64(id)) {
			t.Fatalf("want %d, got %v", id, got)
		}
	}
	owner(1)
	db.Exec(t, `INSERT INTO marketlens_import.ingest_character_identity(game,source_game,character_key,identity_id) VALUES('g','retail','a',2)`)
	owner(2)
	db.Exec(t, `UPDATE wc.character_identity SET merged_into=3 WHERE id=2`)
	owner(3)
	db.Exec(t, `UPDATE wc.character_identity SET merged_into=NULL WHERE id=2`)
	owner(2)
	db.Exec(t, `DELETE FROM marketlens_import.ingest_character_identity`)
	owner(1)
	db.Exec(t, `DELETE FROM marketlens_import.character_observations`)
	owner(0)
	var invalidations int
	if err := db.Pool.QueryRow(ctx, `SELECT count(*) FROM wc.page_invalidation WHERE key='skin:home'`).Scan(&invalidations); err != nil || invalidations != 0 {
		t.Fatal("shadow changed live caches", invalidations, err)
	}
}

func TestCaptureStatementProjections(t *testing.T) {
	db := testkit.New(t)
	db.Exec(t, `UPDATE wc.feed_consumer SET enabled=true WHERE name='rolling_activity';
 DO $$ DECLARE r record; BEGIN
 FOR r IN SELECT tgrelid::regclass tbl FROM pg_trigger WHERE tgname='rolling_del' LOOP
 EXECUTE format('DELETE FROM %s WHERE false',r.tbl);
 END LOOP; END $$`)
}

func TestSellerHistoryCapture(t *testing.T) {
	db := testkit.New(t)
	ctx := context.Background()
	db.Exec(t, `INSERT INTO wc.character_identity(edition,region) VALUES('retail','us');
	 INSERT INTO marketlens_import.ingest_seller_observations
	 (source_game,game,owner,observed_at,document,source_sha256,identity_id)
	 VALUES('retail','g','seller',1,'{}','fixture',1);
	 UPDATE wc.feed_consumer SET enabled=true WHERE name='rolling_activity';
	 SET ROLE wc_ingest;
	 INSERT INTO marketlens_import.ingest_seller_history
	 VALUES('retail','g','seller',1,extract(epoch FROM now())::bigint);
	 RESET ROLE`)
	c := feed.Consumer{Pool: db.Pool, Name: Consumer, Owner: "seller", Lease: time.Minute}
	_, shadow := Shadow()
	drain := func(want Counts) {
		t.Helper()
		if n, err := c.Process(ctx, 128, shadow.Apply); err != nil || n != 1 {
			t.Fatal(n, err)
		}
		assertCounts(t, db, "edition", "retail", want)
	}
	drain(Counts{1, 0, 1, 0, 1, 1, 0})
	db.Exec(t, `SET ROLE wc_ingest; DELETE FROM marketlens_import.ingest_seller_history; RESET ROLE`)
	drain(Counts{})
}
