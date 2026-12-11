package jobs

import (
	"context"
	"errors"
	"fmt"
	"github.com/jackc/pgx/v5/pgxpool"
	"time"
	"wowcensus.io/go-site/internal/ingest"
	"wowcensus.io/go-site/internal/worker/sched"
)

// Schedule keeps API clients lazy: a disabled job needs no credentials and makes
// no request. All scheduled work runs under the shared ingest-area lease.
type Schedule struct {
	Worker                  *ingest.Worker
	Blizzard, RaiderIO      func() (API, error)
	StoragePath             string
	Regions, Sources        []string
	Limit, Pages, Expansion int
	Guard                   func(context.Context) error
	Now                     func() time.Time
}

func (s Schedule) Jobs() []sched.Job {
	limit := s.Limit
	if limit <= 0 {
		limit = 20
	}
	pages := s.Pages
	if pages <= 0 {
		pages = 4
	}
	expansion := s.Expansion
	if expansion <= 0 {
		expansion = 11
	}
	regions := s.Regions
	if len(regions) == 0 {
		regions = []string{"us", "eu", "kr", "tw"}
	}
	sources := s.Sources
	if len(sources) == 0 {
		sources = []string{"retail", "mop-classic", "forever"}
	}
	makeJob := func(name string, raider bool, run func(context.Context, *Runner) error) sched.Job {
		return sched.Job{Name: name, Heavy: true, Run: func(ctx context.Context, pool *pgxpool.Pool) (int64, error) {
			ctx, cancel := context.WithTimeout(ctx, 45*time.Minute)
			defer cancel()
			worker := *s.Worker
			worker.Pool = pool
			r := &Runner{Worker: &worker, StoragePath: s.StoragePath, Guard: s.Guard, Now: s.Now}
			factory := s.Blizzard
			if raider {
				factory = s.RaiderIO
			}
			if factory == nil {
				return 0, fmt.Errorf("scheduled API client is not configured")
			}
			api, err := factory()
			if err != nil {
				return 0, err
			}
			r.API = api
			// Manual local replays share this additional process lock with the scheduler.
			for {
				err = r.Exclusive(ctx, func() error { return run(ctx, r) })
				if !errors.Is(err, ErrAreaBusy) {
					break
				}
				timer := time.NewTimer(time.Second)
				select {
				case <-ctx.Done():
					timer.Stop()
					return r.Rows, ctx.Err()
				case <-timer.C:
				}
			}
			return r.Rows, err
		}}
	}
	jobs := []sched.Job{
		makeJob("hourly_armory", false, func(ctx context.Context, r *Runner) error { return r.Hourly(ctx, min(limit, 1000)) }),
		makeJob("daily_auctions", false, func(ctx context.Context, r *Runner) error { return r.Auctions(ctx, sources, regions, limit) }),
		makeJob("daily_professions", false, func(ctx context.Context, r *Runner) error { return r.Professions(ctx, min(limit, 1000)) }),
		makeJob("blizzard_discovery", false, func(ctx context.Context, r *Runner) error { return r.BlizzardDiscovery(ctx, regions, min(limit, 100)) }),
		makeJob("raiderio_discovery", true, func(ctx context.Context, r *Runner) error { return r.RaiderIODiscovery(ctx, regions, pages, expansion) }),
	}
	cursor := ""
	budget := min(max(limit, 1), 1000)
	stop := errors.New("submission budget reached")
	jobs = append(jobs, sched.Job{Name: "ingest_submissions", Heavy: true, Run: func(ctx context.Context, pool *pgxpool.Pool) (int64, error) {
		ctx, cancel := context.WithTimeout(ctx, 45*time.Second)
		defer cancel()
		worker := *s.Worker
		worker.Pool = pool
		r := Runner{Worker: &worker, StoragePath: s.StoragePath, Guard: s.Guard}
		var processed int64
		attempted := 0
		last := cursor
		err := r.Exclusive(ctx, func() error {
			return worker.Spool.Walk(func(key string) error {
				if key <= cursor {
					return nil
				}
				if err := ctx.Err(); err != nil {
					return err
				}
				attempted++
				last = key
				err := worker.Process(ctx, key)
				if err == nil {
					var changed int64
					if err = pool.QueryRow(ctx, `SELECT rows_changed FROM marketlens_import.ingest_receipts WHERE submission_key=$1`, key).Scan(&changed); err != nil {
						return err
					}
					processed += changed
				} else if !errors.Is(err, ingest.ErrDeferred) && !errors.Is(err, ingest.ErrBusy) && worker.Logf != nil {
					worker.Logf("retained submission %s: %v", key, err)
				}
				if errors.Is(err, ingest.ErrBackpressure) {
					return err
				}
				if attempted >= budget {
					return stop
				}
				return nil
			})
		})
		if errors.Is(err, stop) {
			cursor = last
			err = nil
		} else if err == nil {
			cursor = ""
		}
		return processed, err
	}})
	return jobs
}
func (r *Runner) countReceipt(ctx context.Context, key string) error {
	var n int64
	if err := r.Worker.Pool.QueryRow(ctx, `SELECT rows_changed FROM marketlens_import.ingest_receipts WHERE submission_key=$1`, key).Scan(&n); err != nil {
		return err
	}
	r.Rows += n
	return nil
}
