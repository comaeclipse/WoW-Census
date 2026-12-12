package serve

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"wowcensus.io/go-site/internal/worker/sched"
)

// Saved auction item names (migration 3020). Each run folds the change log
// that the local_auction_snapshots triggers append, then, until the one-time
// bootstrap has finished, merges TID-range chunks of the heap under the
// server-wide bootstrap slot. Both run in this job, so they never overlap.
const (
	savedNamesRun       = 20 * time.Second
	savedNamesFold      = 5000
	savedNamesPages     = 2000
	savedNamesStatement = "15s"
)

func savedNames(ctx context.Context, pool *pgxpool.Pool) (int64, error) {
	deadline := time.Now().Add(savedNamesRun)
	var total int64
	for time.Now().Before(deadline) {
		n, err := savedNamesStep(ctx, pool, `SELECT wc.saved_name_fold($1)`, savedNamesFold)
		if err != nil {
			return total, err
		}
		total += n
		if n < savedNamesFold {
			break
		}
	}
	var done bool
	if err := pool.QueryRow(ctx, `SELECT done_at IS NOT NULL FROM wc.saved_name_state WHERE id = 1`).Scan(&done); err != nil {
		return total, err
	}
	if done || !time.Now().Before(deadline) {
		return total, nil
	}
	release, err := sched.HoldBootstrap(ctx)
	if err != nil {
		if errors.Is(err, sched.ErrDeferred) {
			return total, nil
		}
		return total, err
	}
	defer release()
	for time.Now().Before(deadline) {
		if sched.Yield(ctx) != nil {
			break
		}
		n, err := savedNamesStep(ctx, pool, `SELECT wc.saved_name_bootstrap($1)`, savedNamesPages)
		if err != nil {
			return total, err
		}
		if n == 0 {
			break
		}
		total += n
	}
	return total, nil
}

// savedNamesStep runs one bounded statement in its own transaction.
func savedNamesStep(ctx context.Context, pool *pgxpool.Pool, sql string, arg int) (int64, error) {
	var n int64
	err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `SET LOCAL statement_timeout = '`+savedNamesStatement+`'`); err != nil {
			return err
		}
		return tx.QueryRow(ctx, sql, arg).Scan(&n)
	})
	return n, err
}
