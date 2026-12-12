package census

import (
	"context"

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
		sched.OnlyChanged(perEdition("census_seen_windows", `SELECT DISTINCT edition FROM wc.census_seen_daily
			UNION SELECT edition FROM wc.census_seen_spans`, `SELECT wc.census_seen_windows($1)`)),
		sched.OnlyChanged(perEdition("census_realm_windows", `SELECT DISTINCT edition FROM wc.census_cnt_realm
			UNION SELECT DISTINCT edition FROM wc.census_realm_recent`, `SELECT wc.census_realm_windows($1)`)),
		perEdition("home_activity_windows", `SELECT edition FROM wc.activity_tracked
			UNION SELECT edition FROM wc.home_activity_stats`, `SELECT wc.home_activity_windows($1)`),
	}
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
			if err := pool.QueryRow(ctx, fn, e).Scan(&n); err != nil {
				return total, err
			}
			total += n
		}
		return total, nil
	}}
}
