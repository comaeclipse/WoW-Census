package census

import (
	"context"
	"log"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"wowcensus.io/go-site/internal/worker/sched"
)

// Jobs are the census area's scheduled jobs (wc.job rows from migration 1007):
// time windows that move without new data. Each edition runs in its own
// transaction and reads only the rows inside its window. They are heavy (full
// window recounts that spill temp files): disk guard and server budget apply.
func Jobs() []sched.Job {
	return []sched.Job{
		seenJob(),
		realmJob(),
		perEdition("home_activity_windows", `SELECT edition FROM wc.activity_tracked
			UNION SELECT edition FROM wc.home_activity_stats`, `SELECT wc.home_activity_windows($1), EXISTS(SELECT FROM wc.home_ready WHERE edition=$1)`),
	}
}

func realmJob() sched.Job {
	const name = "census_realm_windows"
	const call = "SELECT wc.census_realm_windows($1), EXISTS(SELECT FROM wc.realm_ready WHERE edition=$1)"
	j := sched.OnlyChanged(perEdition(name, `SELECT DISTINCT edition FROM wc.census_cnt_realm
		UNION SELECT DISTINCT edition FROM wc.census_realm_recent`, call))
	run := j.Run
	catchup := perEdition(name, `SELECT edition FROM wc.rolling_facet_release f WHERE realm_skipped
		AND NOT EXISTS(SELECT FROM wc.realm_ready r WHERE r.edition=f.edition)`, call)
	j.Run = func(ctx context.Context, pool *pgxpool.Pool) (int64, error) {
		n, err := run(ctx, pool)
		if err != nil {
			return n, err
		}
		m, err := catchup.Run(ctx, pool)
		return n + m, err
	}
	return j
}

func seenJob() sched.Job {
	const name = "census_seen_windows"
	const call = "SELECT wc.run_seen($1), EXISTS(SELECT FROM wc.rolling_ready WHERE edition=$1 AND published)"
	j := sched.OnlyChanged(perEdition(name, `SELECT DISTINCT edition FROM wc.census_seen_daily
		UNION SELECT edition FROM wc.census_seen_spans`, call))
	run := j.Run
	// A certificate can lapse on a quiet day without another input event.
	// Rebuild only skipped editions that lost their route.
	catchup := perEdition(name, `SELECT edition FROM wc.rolling_catchup c
		WHERE NOT EXISTS(SELECT FROM wc.rolling_ready r WHERE r.edition=c.edition AND r.published)`, call)
	j.Run = func(ctx context.Context, pool *pgxpool.Pool) (int64, error) {
		n, err := run(ctx, pool)
		if err != nil {
			return n, err
		}
		m, err := catchup.Run(ctx, pool)
		return n + m, err
	}
	return j
}

func perEdition(name, editionsSQL, fn string) sched.Job {
	return sched.Job{Name: name, Heavy: true, Run: func(ctx context.Context, pool *pgxpool.Pool) (int64, error) {
		rows, err := pool.Query(ctx, editionsSQL)
		if err != nil {
			return 0, err
		}
		editions, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			return 0, err
		}
		var total int64
		for _, e := range editions {
			var n int64
			var eligible bool
			start := time.Now()
			if err := pool.QueryRow(ctx, fn, e).Scan(&n, &eligible); err != nil {
				return total, err
			}
			// Report elapsed time and eligibility at the statement snapshot.
			// WAL and temp deltas in job_run include concurrent activity.
			log.Printf("window job=%s edition=%s eligible=%t elapsed_us=%d changed=%d", name, e, eligible, time.Since(start).Microseconds(), n)
			total += n
		}
		return total, nil
	}}
}
