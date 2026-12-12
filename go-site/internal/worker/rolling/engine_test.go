package rolling

import (
	"context"
	"fmt"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"wowcensus.io/go-site/internal/testkit"
	"wowcensus.io/go-site/internal/worker/feed"
)

// Fixtures deliberately model current source rows, not an append-only cache.
// Replacing/deleting a row must retract the previously applied contribution.
func fixtureEngine(t *testing.T) (*testkit.DB, *Engine, *int) {
	t.Helper()
	db := testkit.New(t)
	db.Exec(t, `CREATE TABLE rolling_fixture(edition text, identity bigint, kind text, key text, day integer)`)
	today := 20800
	e := &Engine{Now: func() time.Time { return time.Unix(int64(today)*86400, 0) }}
	e.Read = func(ctx context.Context, tx pgx.Tx, keys []Key, _ int) (map[Key][]Evidence, error) {
		ed, ids := []string{}, []int64{}
		for _, k := range keys {
			ed = append(ed, k.Edition)
			ids = append(ids, k.Identity)
		}
		rows, err := tx.Query(ctx, `SELECT f.edition,f.identity,f.kind,f.key,f.day FROM rolling_fixture f JOIN unnest($1::text[],$2::bigint[]) k(edition,identity) USING(edition,identity)`, ed, ids)
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		out := map[Key][]Evidence{}
		for rows.Next() {
			var k Key
			var s Scope
			var day int
			if err := rows.Scan(&k.Edition, &k.Identity, &s.Kind, &s.Key, &day); err != nil {
				return nil, err
			}
			s.Edition = k.Edition
			out[k] = append(out[k], Evidence{Scope: s, First: day, Days: []int{day}})
		}
		return out, rows.Err()
	}
	return db, e, &today
}

func applyFixture(ctx context.Context, db *testkit.DB, e *Engine, ids ...int64) error {
	return pgx.BeginFunc(ctx, db.Pool, func(tx pgx.Tx) error {
		items := make([]feed.Item, len(ids))
		for i, id := range ids {
			items[i] = feed.Item{Kind: "character", Edition: "retail", Key: strconv.FormatInt(id, 10)}
		}
		return e.Apply(ctx, tx, items)
	})
}

func assertCounts(t *testing.T, db *testkit.DB, kind, key string, want Counts) {
	t.Helper()
	var got Counts
	err := db.Pool.QueryRow(context.Background(), `SELECT n7,p7,n30,p30,n60,nall,pall FROM wc.rolling_totals WHERE edition='retail' AND kind=$1 AND key=$2`, kind, key).Scan(&got[0], &got[1], &got[2], &got[3], &got[4], &got[5], &got[6])
	if err != nil || got != want {
		t.Fatalf("%s/%s: got %v, want %v (%v)", kind, key, got, want, err)
	}
}

func TestEngineExactScopesCorrectionsAndQuietExpiration(t *testing.T) {
	db, e, today := fixtureEngine(t)
	ctx := context.Background()
	// Identity 1 belongs to overlapping collections: edition remains exactly 2.
	db.Exec(t, `INSERT INTO rolling_fixture VALUES
	 ('retail',1,'edition','retail',$1),('retail',1,'edition','retail',$2),
	 ('retail',1,'collection','a',$1),('retail',1,'collection','b',$1),
	 ('retail',1,'realm','us:one',$1),('retail',2,'edition','retail',$3)`, *today, *today-7, *today-30)
	if err := applyFixture(ctx, db, e, 1, 2, 1); err != nil {
		t.Fatal(err)
	}
	assertCounts(t, db, "edition", "retail", Counts{1, 1, 1, 1, 2, 2, 1})
	assertCounts(t, db, "collection", "a", Counts{1, 0, 1, 0, 1, 1, 0})
	// A repeated delivery must generate no member/counter/cohort/invalidation writes.
	db.Exec(t, `CREATE TABLE rolling_write_audit(n integer); CREATE FUNCTION rolling_audit() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN INSERT INTO rolling_write_audit VALUES(1); RETURN NULL; END $$;
	 CREATE TRIGGER audit_m AFTER INSERT OR UPDATE OR DELETE ON wc.rolling_member FOR EACH ROW EXECUTE FUNCTION rolling_audit();
	 CREATE TRIGGER audit_c AFTER INSERT OR UPDATE OR DELETE ON wc.rolling_count FOR EACH ROW EXECUTE FUNCTION rolling_audit();
	 CREATE TRIGGER audit_h AFTER INSERT OR UPDATE OR DELETE ON wc.rolling_cohort FOR EACH ROW EXECUTE FUNCTION rolling_audit()`)
	if err := applyFixture(ctx, db, e, 2, 1); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := db.Pool.QueryRow(ctx, `SELECT count(*) FROM rolling_write_audit`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("duplicate writes=%d err=%v", n, err)
	}
	// Realm transfer/collection alias correction retracts old scoped membership.
	db.Exec(t, `UPDATE rolling_fixture SET key='us:two' WHERE kind='realm'; DELETE FROM rolling_fixture WHERE kind='collection' AND key='b'`)
	db.Exec(t, `UPDATE rolling_fixture SET day=$1 WHERE identity=2`, *today-59)
	if err := applyFixture(ctx, db, e, 1, 2); err != nil {
		t.Fatal(err)
	}
	assertCounts(t, db, "realm", "us:one", Counts{})
	assertCounts(t, db, "realm", "us:two", Counts{1, 0, 1, 0, 1, 1, 0})
	assertCounts(t, db, "collection", "b", Counts{})
	// Expiry must use only stored activity state, even when sources are unavailable.
	e.Read = func(context.Context, pgx.Tx, []Key, int) (map[Key][]Evidence, error) {
		return nil, fmt.Errorf("expiration reread source")
	}
	*today += 7
	for {
		n, err := e.Expire(ctx, db.Pool, 2)
		if err != nil {
			t.Fatal(err)
		}
		if n == 0 {
			break
		}
	}
	assertCounts(t, db, "edition", "retail", Counts{0, 1, 1, 0, 1, 2, 1})
	*today += 60
	for {
		n, err := e.Expire(ctx, db.Pool, 2)
		if err != nil {
			t.Fatal(err)
		}
		if n == 0 {
			break
		}
	}
	assertCounts(t, db, "edition", "retail", Counts{0, 0, 0, 0, 0, 2, 2})
	if err := db.Pool.QueryRow(ctx, `SELECT count(*) FROM wc.rolling_cohort WHERE span='day'`).Scan(&n); err != nil || n != 0 {
		t.Fatal("expired chart bins retained", n, err)
	}
	// Replaying historical facts after bins were pruned must not subtract from
	// deleted bins or recreate out-of-window bins.
	e.Read = func(ctx context.Context, tx pgx.Tx, keys []Key, _ int) (map[Key][]Evidence, error) {
		return map[Key][]Evidence{}, nil
	}
	if err := applyFixture(ctx, db, e, 1, 2); err != nil {
		t.Fatal(err)
	}
	assertCounts(t, db, "edition", "retail", Counts{})
}

func TestEngineConcurrentReplayAndRollback(t *testing.T) {
	db, e, today := fixtureEngine(t)
	ctx := context.Background()
	db.Exec(t, `INSERT INTO rolling_fixture SELECT 'retail',i,'edition','retail',$1 FROM generate_series(1,256) i`, *today)
	// Concurrent/reordered deliveries overlap both identities and counter shards.
	var wg sync.WaitGroup
	errs := make(chan error, 8)
	for worker := 0; worker < 8; worker++ {
		wg.Add(1)
		go func(worker int) {
			defer wg.Done()
			ids := []int64{}
			for i := int64(1); i <= 256; i++ {
				if (int(i)+worker)%2 == 0 {
					ids = append(ids, i)
				}
			}
			errs <- applyFixture(ctx, db, e, ids...)
		}(worker)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	assertCounts(t, db, "edition", "retail", Counts{256, 0, 256, 0, 256, 256, 0})
	// A crash after applying but before commit must preserve the original totals.
	db.Exec(t, `DELETE FROM rolling_fixture WHERE identity=1`)
	tx, err := db.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err = e.Apply(ctx, tx, []feed.Item{{Kind: "character", Edition: "retail", Key: "1"}}); err != nil {
		_ = tx.Rollback(ctx)
		t.Fatal(err)
	}
	if err = tx.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	assertCounts(t, db, "edition", "retail", Counts{256, 0, 256, 0, 256, 256, 0})
	if err = applyFixture(ctx, db, e, 1); err != nil {
		t.Fatal(err)
	}
	assertCounts(t, db, "edition", "retail", Counts{255, 0, 255, 0, 255, 255, 0})
}
