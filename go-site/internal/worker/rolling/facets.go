package rolling

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Hold the same sorted identity locks for source changes, bootstrap and clocks.
func foldFacets(ctx context.Context, tx pgx.Tx, keys []Key) error {
	if len(keys) == 0 {
		return nil
	}
	ed := make([]string, len(keys))
	ids := make([]int64, len(keys))
	for i, k := range keys {
		ed[i], ids[i] = k.Edition, k.Identity
	}
	_, err := tx.Exec(ctx, "SELECT wc.fold_facets($1,$2,floor(extract(epoch from statement_timestamp()))::bigint)", ed, ids)
	return err
}

func expireFacets(ctx context.Context, p *pgxpool.Pool) (int64, error) {
	ctx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	var n int64
	err := pgx.BeginFunc(ctx, p, func(tx pgx.Tx) error {
		if err := transactionLimits(ctx, tx); err != nil {
			return err
		}
		rows, err := tx.Query(ctx, `(SELECT edition,identity FROM wc.rolling_home
   WHERE due<=floor(extract(epoch from statement_timestamp()))::bigint ORDER BY due,edition,identity LIMIT 128)
   UNION ALL (SELECT edition,identity FROM wc.rolling_realm_due LIMIT 128)`)
		if err != nil {
			return err
		}
		keys, err := pgx.CollectRows(rows, pgx.RowToStructByPos[Key])
		if err != nil {
			return err
		}
		keys = sortedKeys(keys)
		if len(keys) > 0 {
			if err = lock(ctx, tx, keys); err != nil {
				return err
			}
			if err = foldFacets(ctx, tx, keys); err != nil {
				return err
			}
		}
		n = int64(len(keys))
		var pruned int64
		err = tx.QueryRow(ctx, `SELECT coalesce(sum(wc.prune_activity_page(edition,(statement_timestamp() AT TIME ZONE 'UTC')::date-date '1970-01-01')),0)
    FROM wc.activity_tracked WHERE NOT EXISTS(SELECT FROM wc.job WHERE name='home_activity_windows' AND enabled)`).Scan(&pruned)
		n += pruned
		return err
	})
	return n, err
}
