package serve

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"wowcensus.io/go-site/internal/worker/sched"
)

// Item names (migration 3020). Inserts maintain wc_serve.item_name in the
// snapshot transaction. This job only copies names that already existed, in
// bounded heap pages, under the shared bootstrap slot. It does not mark the
// dictionary ready or published. Once done_at is set it reads that one row
// and returns.
const (
	itemNamesRun       = 20 * time.Second
	itemNamesPages     = 128
	itemNamesStatement = "3500ms"
)

func itemNames(ctx context.Context, pool *pgxpool.Pool) (int64, error) {
	var done bool
	if err := pool.QueryRow(ctx, `SELECT done_at IS NOT NULL FROM wc.item_name_bootstrap WHERE id = 1`).Scan(&done); err != nil {
		return 0, err
	}
	if done {
		return 0, nil
	}
	release, err := sched.HoldBootstrap(ctx)
	if err != nil {
		if errors.Is(err, sched.ErrDeferred) {
			return 0, nil
		}
		return 0, err
	}
	defer release()
	deadline := time.Now().Add(itemNamesRun)
	var total int64
	for time.Now().Before(deadline) {
		if err := sched.Yield(ctx); err != nil {
			break
		}
		var n int64
		err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
			if _, err := tx.Exec(ctx, `SET LOCAL statement_timeout = '`+itemNamesStatement+`'; SET LOCAL lock_timeout = '500ms'`); err != nil {
				return err
			}
			return tx.QueryRow(ctx, `SELECT wc.item_name_bootstrap_step($1)`, itemNamesPages).Scan(&n)
		})
		if err != nil {
			return total, err
		}
		total += n
		if n == 0 {
			break
		}
	}
	return total, nil
}
