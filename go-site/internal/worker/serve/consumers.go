package serve

import (
	"context"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"wowcensus.io/go-site/internal/worker/feed"
	"wowcensus.io/go-site/internal/worker/sched"
)

// Consumers is the two serving feed consumers. wcworker run adds them to the
// scheduler; migration 3003 enables the rows migration 1006 inserted disabled.
// pool is the worker pool the scheduler drains them on. The reads run inside
// the claim transaction, so they do not take a connection from this pool.
//
// Item wearers share the armory sample consumer. A second enabled consumer
// would multiply wc.feed_pending, so the wearer diff runs in the same Apply
// after the sample membership update.
func Consumers(pool *pgxpool.Pool) []sched.Consumer {
	if pool == nil {
		return nil
	}
	sample := Armory(ArmoryLogin)
	return []sched.Consumer{
		{Name: ArmoryConsumer, Batch: 200, Apply: func(ctx context.Context, tx pgx.Tx, items []feed.Item) error {
			if err := sample.Apply(ctx, tx, items); err != nil {
				return err
			}
			return applyWorn(ctx, tx, items)
		}},
		{Name: ProfileConsumer, Batch: 200, Apply: (&Profiles{Read: ProfileRead}).Apply},
	}
}
