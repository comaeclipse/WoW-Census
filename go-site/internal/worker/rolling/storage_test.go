package rolling

import (
	"context"
	"errors"
	"os"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"wowcensus.io/go-site/internal/testkit"
)

func TestRollingLockBudgetRollsBackAndRetries(t *testing.T) {
	db, e, today := fixtureEngine(t)
	ctx := context.Background()
	db.Exec(t, `INSERT INTO rolling_fixture VALUES('retail',1,'edition','retail',$1)`, *today)
	blocker, err := db.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer blocker.Rollback(ctx)
	if _, err = blocker.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended('rolling:retail:1',0))`); err != nil {
		t.Fatal(err)
	}
	started := time.Now()
	err = applyFixture(ctx, db, e, 1)
	var pe *pgconn.PgError
	if !errors.As(err, &pe) || pe.Code != "55P03" {
		t.Fatal("expected bounded lock wait", err)
	}
	if time.Since(started) >= 4*time.Second {
		t.Fatal("lock contention exceeded transaction budget")
	}
	var n int
	if err = db.Pool.QueryRow(ctx, `SELECT count(*) FROM wc.rolling_member`).Scan(&n); err != nil || n != 0 {
		t.Fatal("failed transaction left state", n, err)
	}
	if err = blocker.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if err = applyFixture(ctx, db, e, 1); err != nil {
		t.Fatal(err)
	}
	assertCounts(t, db, "edition", "retail", Counts{1, 0, 1, 0, 1, 1, 0})
}

func TestMultipleChangedScopesWriteOneIdentityRow(t *testing.T) {
	db, e, today := fixtureEngine(t)
	ctx := context.Background()
	db.Exec(t, `INSERT INTO rolling_fixture VALUES
 ('retail',1,'edition','retail',$1),('retail',1,'region','us',$1),
 ('retail',1,'realm','us:one',$1),('retail',1,'collection','a',$1)`, *today-10)
	if err := applyFixture(ctx, db, e, 1); err != nil {
		t.Fatal(err)
	}
	db.Exec(t, `CREATE TABLE identity_write_audit(n int);
 CREATE FUNCTION identity_write_audit() RETURNS trigger LANGUAGE plpgsql AS $$BEGIN INSERT INTO identity_write_audit VALUES(1);RETURN NULL;END$$;
 CREATE TRIGGER audit_identity AFTER UPDATE ON wc.rolling_member FOR EACH ROW EXECUTE FUNCTION identity_write_audit()`)
	db.Exec(t, `UPDATE rolling_fixture SET day=$1`, *today)
	if err := applyFixture(ctx, db, e, 1); err != nil {
		t.Fatal(err)
	}
	var writes int
	if err := db.Pool.QueryRow(ctx, `SELECT count(*) FROM identity_write_audit`).Scan(&writes); err != nil || writes != 1 {
		t.Fatal("multiple scope changes rewrote root", writes, err)
	}
	for _, scope := range []Scope{{"retail", "edition", "retail"}, {"retail", "region", "us"}, {"retail", "realm", "us:one"}, {"retail", "collection", "a"}} {
		assertCounts(t, db, scope.Kind, scope.Key, Counts{1, 0, 1, 0, 1, 1, 0})
	}
}

// Opt-in storage experiment in a disposable database. This is not the R2
// pipeline acceptance workload and does not claim source/website throughput.
func TestCompactStorageFootprint200k(t *testing.T) {
	if os.Getenv("WC_ROLLING_STORAGE") != "1" {
		t.Skip("set WC_ROLLING_STORAGE=1 for isolated 200k-row storage experiment")
	}
	db := testkit.New(t)
	ctx := context.Background()
	const total = 200000
	var payloadBytes int64
	for start := 0; start < total; start += 256 {
		end := start + 256
		if end > total {
			end = total
		}
		i := start
		_, err := db.Pool.CopyFrom(ctx, pgx.Identifier{"wc", "rolling_member"}, []string{"edition", "identity", "payload", "next_day"}, pgx.CopyFromFunc(func() ([]any, error) {
			if i >= end {
				return nil, nil
			}
			i++
			states := map[int32]*State{}
			days := []int{}
			if i%5 == 0 {
				days = []int{20800, 20793, 20770, 20741}
			}
			common := Build(Evidence{First: 19000 + i%1000, Days: days}, 20800)
			for _, scope := range []int32{1, 2, int32(100 + i%1000), int32(2000 + i%1000)} {
				states[scope] = common
			}
			// Some observations differ between collections; grouping must preserve this.
			if i%7 == 0 {
				states[int32(2000+i%1000)] = Build(Evidence{First: 19001 + i%1000, Days: []int{20795}}, 20800)
			}
			payload, deadline, err := encodeStates(states)
			if err != nil {
				return nil, err
			}
			payloadBytes += int64(len(payload))
			return []any{"retail", int64(i), payload, deadline}, nil
		}))
		if err != nil {
			t.Fatal(err)
		}
	}
	var heap, index, totalBytes, count int64
	if err := db.Pool.QueryRow(ctx, `SELECT pg_relation_size('wc.rolling_member'),pg_indexes_size('wc.rolling_member'),pg_total_relation_size('wc.rolling_member'),(SELECT count(*) FROM wc.rolling_member)`).Scan(&heap, &index, &totalBytes, &count); err != nil {
		t.Fatal(err)
	}
	if count != total {
		t.Fatal("fixture lost identities", count)
	}
	t.Logf("identities=%d avg_payload_bytes=%.2f heap_bytes=%d index_bytes=%d total_bytes=%d bytes_per_identity=%.2f projected_8_7m_gib=%.3f", count, float64(payloadBytes)/total, heap, index, totalBytes, float64(totalBytes)/total, float64(totalBytes)*8700000/total/1073741824)
}
