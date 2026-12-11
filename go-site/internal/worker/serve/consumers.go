package serve

import (
	"github.com/jackc/pgx/v5/pgxpool"

	"wowcensus.io/go-site/internal/worker/sched"
)

// Consumers is the two serving feed consumers. wcworker run adds them to the
// scheduler; migration 3003 enables the rows migration 1006 inserted disabled.
// pool is the worker pool the scheduler drains them on. The reads run inside
// the claim transaction, so they do not take a connection from this pool.
func Consumers(pool *pgxpool.Pool) []sched.Consumer {
	if pool == nil {
		return nil
	}
	return []sched.Consumer{
		{Name: ArmoryConsumer, Batch: 200, Apply: Armory(ArmoryLogin).Apply},
		{Name: ProfileConsumer, Batch: 200, Apply: (&Profiles{Read: ProfileRead}).Apply},
	}
}
