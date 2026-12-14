package rolling

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"wowcensus.io/go-site/internal/worker/sched"
)

// Shadow schedules only private counters. No web reader or legacy job changes.
func Shadow() ([]sched.Job, sched.Consumer) {
	e := &Engine{facets: true, Read: AuthoritativeEvidence, Expand: ExpandCanonical}
	return []sched.Job{
		{Name: "rolling_bootstrap", Heavy: true, Run: e.runBootstrap},
		{Name: "rolling_expire", Heavy: true, Run: func(ctx context.Context, p *pgxpool.Pool) (int64, error) {
			n, err := e.Expire(ctx, p, 256)
			if err != nil {
				return n, err
			}
			m, err := expireFacets(ctx, p)
			if err == nil {
				validateAfterExpiry(ctx, p)
			}
			return n + m, err
		}},
	}, sched.Consumer{Name: Consumer, Batch: 128, Background: true, Apply: e.Apply}
}

func (e *Engine) runBootstrap(ctx context.Context, p *pgxpool.Pool) (int64, error) {
	release, err := sched.HoldBootstrap(ctx)
	if err != nil {
		return 0, err
	}
	defer release()
	// Collection reconciliation predates the shared bootstrap lock.
	var busy bool
	if err = p.QueryRow(ctx, `SELECT EXISTS(SELECT FROM wc.census_collection_cursor)`).Scan(&busy); err != nil {
		return 0, err
	}
	if busy {
		return 0, fmt.Errorf("%w: collection reconciliation active", sched.ErrDeferred)
	}
	end := time.Now().Add(2 * time.Second)
	var total int64
	for page := 0; page < 8 && time.Now().Before(end); page++ {
		if err = sched.Yield(ctx); err != nil {
			return total, err
		}
		n, err := e.Bootstrap(ctx, p, 128)
		if err != nil {
			return total, err
		}
		total += n
		if n < 128 {
			break
		}
		// A scoped range can finish on an exactly full page. Honor its
		// stop before another iteration can start the global walk.
		var enabled bool
		if err = p.QueryRow(ctx, `SELECT enabled FROM wc.job WHERE name='rolling_bootstrap'`).Scan(&enabled); err != nil {
			return total, err
		}
		if !enabled {
			break
		}
	}
	return total, nil
}
