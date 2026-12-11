package sched

import (
	"context"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// OnlyChanged skips a job without committed input events. This interim guard
// is not an entity-level incremental job. Only the captured events are acked;
// late commits and arrivals during the work remain pending. No global counter
// row is locked by source writers. A crash before ack repeats the work.
func OnlyChanged(job Job) Job {
	run := job.Run
	job.Run = func(ctx context.Context, pool *pgxpool.Pool) (int64, error) {
		rows, err := pool.Query(ctx, `SELECT transaction_id FROM wc.job_input_event WHERE job=$1 ORDER BY transaction_id LIMIT 100000`, job.Name)
		if err != nil {
			return 0, err
		}
		ids, err := pgx.CollectRows(rows, pgx.RowTo[int64])
		if err != nil {
			return 0, err
		}
		if len(ids) == 0 {
			return 0, nil
		}
		n, err := run(ctx, pool)
		if err != nil {
			return n, err
		}
		_, err = pool.Exec(ctx, `DELETE FROM wc.job_input_event WHERE job=$1 AND transaction_id=ANY($2)`, job.Name, ids)
		return n, err
	}
	return job
}
