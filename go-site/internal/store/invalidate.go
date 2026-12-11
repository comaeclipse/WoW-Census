package store

import (
	"context"

	"github.com/jackc/pgx/v5"
)

// DrainInvalidations deletes every queued page key and returns it. The web role
// is default-read-only and is granted DELETE on wc.page_invalidation, so the
// delete runs with transaction_read_only off for this transaction only.
// Callers evict the returned keys from Redis after the delete commits.
func (s *Store) DrainInvalidations(ctx context.Context) ([]string, error) {
	tx, err := s.db.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, `SET LOCAL transaction_read_only = off`); err != nil {
		return nil, err
	}
	rows, err := tx.Query(ctx, `DELETE FROM wc.page_invalidation RETURNING key`)
	if err != nil {
		return nil, err
	}
	keys, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	return keys, nil
}
