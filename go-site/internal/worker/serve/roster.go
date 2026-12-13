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
		sched.OnlyChanged(sched.Job{Name: "serve_pack_pages", Heavy: true, Run: packPages}),
		{Name: "serve_guild_roster_active", Heavy: true, Run: refreshGuildRosters},
		{Name: "serve_item_wear_backfill", Heavy: true, Run: backfillWorn},
		{Name: "serve_page_fresh", Run: refreshFresh},
		{Name: "serve_pack_fold", Run: foldPack},
		{Name: "serve_roster_fold", Run: foldRoster},
		{Name: "serve_saved_names", Run: savedNames},
	}
}

// refreshGuildRosters advances one chunk of guild rosters. A full pass is many
// runs; each run stays bounded. Activity is the armory last login since
// GUILD_ACTIVITY_START.
func refreshGuildRosters(ctx context.Context, pool *pgxpool.Pool) (int64, error) {
	var n int64
	err := pool.QueryRow(ctx, `SELECT wc.serve_roster_step('2026-09-23 05:00:00+00', 400)`).Scan(&n)
	return n, err
}
