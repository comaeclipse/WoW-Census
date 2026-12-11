package serve

import (
	"context"

	"github.com/jackc/pgx/v5/pgxpool"

	"wowcensus.io/go-site/internal/worker/sched"
)

// Jobs are the serving-area timers that replace the PHP page builders.
// wcworker runs them on the maintenance pool. Migration 3005 inserts the rows
// and enables them.
func Jobs() []sched.Job {
	return []sched.Job{
		{Name: "serve_pack_pages", Heavy: true, Run: packPages},
		{Name: "serve_guild_roster_active", Heavy: true, Run: refreshGuildRosters},
		{Name: "serve_item_wear_backfill", Heavy: true, Run: backfillWorn},
	}
}

// refreshGuildRosters recounts active roster members since GUILD_ACTIVITY_START.
func refreshGuildRosters(ctx context.Context, pool *pgxpool.Pool) (int64, error) {
	var n int64
	err := pool.QueryRow(ctx, `SELECT wc.serve_refresh_guild_roster('2026-09-23 05:00:00+00')`).Scan(&n)
	return n, err
}
