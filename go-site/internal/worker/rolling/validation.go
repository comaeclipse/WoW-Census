package rolling

import (
	"context"
	_ "embed"
	"errors"
	"log"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

//go:embed reference.sql
var referenceSQL string

// Compare facts directly with a decoded edition contribution without using
// the production reader, Build or Evaluate as the reference.
func agrees(days []int, today int, got *State) bool {
	if len(days) == 0 {
		return got == nil
	}
	if got == nil {
		return false
	}
	first := today
	var want Counts
	var bits uint64
	for _, d := range days {
		first = min(first, d)
		age := today - d
		for i, w := range [][2]int{{0, 6}, {7, 13}, {0, 29}, {30, 59}, {0, 59}, {0, today}, {30, today}} {
			if age >= w[0] && age <= w[1] {
				want[i] = 1
			}
		}
		if age >= 0 && age < 60 {
			bits |= 1 << age
		}
	}
	return got.First == first && got.counts() == want && got.effectiveDays(today)&((1<<60)-1) == bits
}

func sample(ctx context.Context, tx pgx.Tx, ed string, day int, scope int32, after int64) (int64, int, bool, error) {
	for pass := 0; pass < 2; pass++ {
		rows, err := tx.Query(ctx, referenceSQL, ed, after, day)
		if err != nil {
			return after, 0, false, err
		}
		n := 0
		scanned := 0
		ok := true
		for rows.Next() {
			var days []int
			var buf []byte
			var merged bool
			if err = rows.Scan(&after, &days, &buf, &merged); err != nil {
				rows.Close()
				return after, 0, false, err
			}
			scanned++
			// Raw observations for a lineage need a separate reference. Never
			// certify merged identities as if each were an independent character.
			if merged {
				continue
			}
			var st *State
			if buf != nil {
				states, err := decodeStates(buf)
				if err != nil {
					rows.Close()
					return after, 0, false, err
				}
				st = states[scope]
			}
			n++
			if !agrees(days, day, st) {
				ok = false
			}
		}
		if err = rows.Err(); err != nil {
			return after, 0, false, err
		}
		if scanned > 0 {
			return after, n, ok, nil
		}
		after = 0
	}
	return 0, 0, false, nil
}

// One edition per expiry tick, at most one successful check per hour.
// Eligibility itself is continuously enforced by the existing reader views.
func validateNext(parent context.Context, p *pgxpool.Pool) error {
	ctx, cancel := context.WithTimeout(parent, 2*time.Second)
	defer cancel()
	var ed string
	err := pgx.BeginTxFunc(ctx, p, pgx.TxOptions{IsoLevel: pgx.RepeatableRead}, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `SET LOCAL lock_timeout='100ms'; SET LOCAL statement_timeout='1200ms';
  SET LOCAL search_path=pg_catalog,wc,marketlens_import;SET LOCAL timezone='UTC';
  SET LOCAL max_parallel_workers_per_gather=0`); err != nil {
			return err
		}
		var day, prev int
		var after int64
		err := tx.QueryRow(ctx, `SELECT r.edition,current_date-date '1970-01-01',r.day,coalesce(h.after_identity,0)
   FROM wc.rolling_release r LEFT JOIN LATERAL (SELECT day,checked_at,after_identity,status
    FROM wc.rolling_validation WHERE edition=r.edition ORDER BY day DESC LIMIT 1) h ON true
   WHERE r.verified_only AND r.published AND r.coverage_ok AND r.parity_ok AND r.reader_ok
   AND r.edition IN ('hardcore','sod','classic','classic-beta','classic-progression','mop-classic','retail')
   AND r.day<=current_date-date '1970-01-01'
   AND (h.day IS NULL OR h.day<current_date-date '1970-01-01' OR
    h.checked_at<=now()-CASE WHEN h.status='waiting' THEN interval '1 minute' ELSE interval '1 hour' END)
   ORDER BY h.checked_at NULLS FIRST,r.edition LIMIT 1 FOR UPDATE OF r SKIP LOCKED`).Scan(&ed, &day, &prev, &after)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		record := func(status string, n int) error {
			_, err := tx.Exec(ctx, `INSERT INTO wc.rolling_validation AS v(edition,day,reference_day,sampled,after_identity,status)
    VALUES($1,$2,$3,$4,$5,$6) ON CONFLICT(edition,day) DO UPDATE SET checked_at=clock_timestamp(),
    sampled=v.sampled+excluded.sampled,attempts=v.attempts+1,after_identity=excluded.after_identity,status=excluded.status`, ed, day, prev, n, after, status)
			return err
		}
		// Provisional date and its invalidation are invisible until the same
		// snapshot passes the real live reader gates, sample and counter proof.
		if _, err = tx.Exec(ctx, "SAVEPOINT candidate"); err != nil {
			return err
		}
		if prev != day {
			if _, err = tx.Exec(ctx, "UPDATE wc.rolling_release SET day=$2 WHERE edition=$1", ed, day); err != nil {
				return err
			}
		}
		wait := func() error {
			if _, err := tx.Exec(ctx, "ROLLBACK TO candidate"); err != nil {
				return err
			}
			return record("waiting", 0)
		}
		var ready bool
		if err = tx.QueryRow(ctx, `SELECT EXISTS(SELECT FROM wc.rolling_ready WHERE edition=$1 AND published)
    AND EXISTS(SELECT FROM wc.job WHERE name='rolling_expire' AND last_ok>now()-interval '2 minutes')`, ed).Scan(&ready); err != nil {
			return err
		}
		if !ready {
			return wait()
		}
		var scope int32
		var ok bool
		if err = tx.QueryRow(ctx, `SELECT t.id,coalesce(t.n7=h.seven AND t.n30=h.thirty AND t.nall=h.total AND t.pall=h.prior
    AND t.n7<=t.n30 AND t.p7<=t.n30 AND t.n30<=t.n60 AND t.p30<=t.n60 AND t.n60<=t.nall
    AND t.n60<=t.n30+t.p30 AND t.p30<=t.pall AND NOT h.outside,false)
   FROM wc.rolling_totals t CROSS JOIN LATERAL (
    SELECT coalesce(sum(n) FILTER(WHERE span='7'),0) seven,coalesce(sum(n) FILTER(WHERE span='30'),0) thirty,
    coalesce(sum(n) FILTER(WHERE span='all'),0) total,coalesce(sum(n) FILTER(WHERE span='all' AND day<=$2-30),0) prior,
    bool_or(n>0 AND (day>$2 OR (span='7' AND day<$2-6) OR (span='30' AND day<$2-29))) outside
    FROM wc.rolling_cohort WHERE scope=t.id) h
   WHERE t.kind='edition' AND t.key=$1 AND t.edition=$1`, ed, day).Scan(&scope, &ok); err != nil {
			return err
		}
		after, n, match, err := sample(ctx, tx, ed, day, scope, after)
		if err != nil {
			return err
		}
		if n == 0 {
			return wait()
		}
		if !ok || !match {
			if _, err = tx.Exec(ctx, "ROLLBACK TO candidate"); err != nil {
				return err
			}
			if _, err = tx.Exec(ctx, "UPDATE wc.rolling_release SET published=false,parity_ok=false WHERE edition=$1", ed); err != nil {
				return err
			}
			if _, err = tx.Exec(ctx, "INSERT INTO wc.rolling_catchup VALUES($1) ON CONFLICT DO NOTHING", ed); err != nil {
				return err
			}
			log.Printf("rolling validation mismatch edition=%s day=%d aggregates=%t sample=%t", ed, day, ok, match)
			return record("mismatch", n)
		}
		if day != prev {
			log.Printf("rolling renewal edition=%s previous=%d day=%d sample=%d", ed, prev, day, n)
		}
		return record("ok", n)
	})
	// A timed-out reference must yield the next tick to other editions.
	if err != nil && ed != "" {
		retry, stop := context.WithTimeout(parent, 250*time.Millisecond)
		defer stop()
		_, _ = p.Exec(retry, `INSERT INTO wc.rolling_validation AS v(edition,day,status)
		  VALUES($1,(now() AT TIME ZONE 'UTC')::date-date '1970-01-01','waiting')
		  ON CONFLICT(edition,day) DO UPDATE SET checked_at=clock_timestamp(),attempts=v.attempts+1,status='waiting'
		  WHERE v.status<>'mismatch'`, ed)
	}
	return err
}

func validateAfterExpiry(ctx context.Context, p *pgxpool.Pool) {
	if err := validateNext(ctx, p); err != nil {
		// An advisory check must not roll back expiration or fail other editions.
		log.Printf("rolling check deferred: %v", err)
	}
}
