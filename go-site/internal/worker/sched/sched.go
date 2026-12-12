// Package sched runs scheduled jobs (wc.job) and feed consumers inside one
// process, within that process's connection pool (ARCHITECTURE.md §6).
//
// Jobs: each area (ingest, census, serving, maintenance) runs at most one job
// at a time across every process, under a lease in wc.job that the running
// process renews. A crashed process's lease expires and the job, still due,
// runs again. Heavy and maintenance jobs refuse to start under the disk
// guard, and at most HeavySlots heavy jobs run at once in a process. Every
// run writes wc.job_run (duration, rows, WAL bytes, database temp bytes).
//
// Consumers: one loop per feed consumer. A loop processes batches while
// there is work and backs off while idle or failing.
//
// wcworker runs the census, serving and maintenance areas; wcingest runs the
// ingest area with its own pool and role.
package sched

import (
	"context"
	"errors"
	"fmt"
	"os"
	"sort"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"wowcensus.io/go-site/internal/ingest/disk"
	"wowcensus.io/go-site/internal/worker/feed"
)

// Job is one schedulable unit. Run returns the rows it processed.
type Job struct {
	Name  string
	Heavy bool
	// Pool overrides the scheduler's pool (for example wc_maint for
	// maintenance jobs that need longer statement timeouts).
	Pool *pgxpool.Pool
	Run  func(ctx context.Context, pool *pgxpool.Pool) (rows int64, err error)
}

// Consumer is one feed consumer the process drains.
type Consumer struct {
	Name  string
	Batch int
	Apply feed.Apply
	// Background work must leave a pool slot for foreground consumers, obey
	// the existing start guard, and yield between committed bootstrap pages.
	Background bool
}

type Scheduler struct {
	Pool      *pgxpool.Pool
	Owner     string
	Areas     []string
	Jobs      []Job
	Consumers []Consumer

	Lease      time.Duration // job lease, renewed every Lease/3 (default 2 min)
	Tick       time.Duration // how often an idle area looks for due jobs (default 5 s)
	FeedLease  time.Duration // consumer claim lease (default 2 min)
	HeavySlots int           // concurrent heavy jobs in this process (default 2)
	// Budget, when set, admits heavy jobs and background consumers against the
	// server-wide budget (budget.go). wcworker sets it; wcingest does not, so
	// ingest never waits for background work.
	Budget *Budget

	// Disk guard: heavy and maintenance jobs do not start while free space on
	// DiskPath is below MinFree. Free defaults to the OS free-space call.
	DiskPath string
	MinFree  uint64
	// Volumes are further filesystems (PostgreSQL tablespaces) guarded
	// independently of DiskPath; each must keep its own MinFree.
	Volumes []Volume
	// PauseAlert raises a job alert once a job has been held by resource
	// guards (no success) for this long. Default 30 minutes.
	PauseAlert time.Duration
	Free       func(path string) (uint64, error)

	Logf func(string, ...any)

	once  sync.Once
	heavy chan struct{}
	jobs  map[string]Job
}

// Volume is a guarded filesystem path and the free space it must keep.
type Volume struct {
	Path    string
	MinFree uint64
}

// GuardDelay is how long a job refused by the disk guard waits before it is due again.
const GuardDelay = 5 * time.Minute

// ErrDeferred marks a run that stopped because a resource guard (disk, feed
// backpressure) asked it to wait. It is retried after DeferDelay, does not
// count as a failure, and raises no alert.
var ErrDeferred = errors.New("deferred by resource guard")

// DeferDelay is how long a deferred job waits before it is due again.
const DeferDelay = 30 * time.Second

func (s *Scheduler) init() {
	s.once.Do(func() {
		if s.Lease <= 0 {
			s.Lease = 2 * time.Minute
		}
		if s.PauseAlert <= 0 {
			s.PauseAlert = 30 * time.Minute
		}
		if s.Tick <= 0 {
			s.Tick = 5 * time.Second
		}
		if s.FeedLease <= 0 {
			s.FeedLease = 2 * time.Minute
		}
		if s.HeavySlots <= 0 {
			s.HeavySlots = 2
		}
		if s.Owner == "" {
			h, _ := os.Hostname()
			s.Owner = fmt.Sprintf("%s:%d", h, os.Getpid())
		}
		if s.Logf == nil {
			s.Logf = func(string, ...any) {}
		}
		s.heavy = make(chan struct{}, s.HeavySlots)
		s.jobs = map[string]Job{}
		for _, j := range s.Jobs {
			s.jobs[j.Name] = j
		}
	})
}

// Run drives every area and consumer until ctx ends.
func (s *Scheduler) Run(ctx context.Context) error {
	s.init()
	var wg sync.WaitGroup
	for _, area := range s.Areas {
		wg.Add(1)
		go func(area string) {
			defer wg.Done()
			for ctx.Err() == nil {
				ran, err := s.RunDue(ctx, area)
				if err != nil && ctx.Err() == nil {
					s.Logf("sched: area %s: %v", area, err)
				}
				if !ran {
					sleep(ctx, s.Tick)
				}
			}
		}(area)
	}
	for _, c := range s.Consumers {
		wg.Add(1)
		go func(c Consumer) {
			defer wg.Done()
			s.drain(ctx, c)
		}(c)
	}
	wg.Wait()
	return ctx.Err()
}

func (s *Scheduler) drain(ctx context.Context, c Consumer) {
	fc := &feed.Consumer{Pool: s.Pool, Name: c.Name, Owner: s.Owner, Lease: s.FeedLease}
	batch := c.Batch
	if batch <= 0 {
		batch = 500
	}
	idle := 200 * time.Millisecond
	for ctx.Err() == nil {
		if c.Background {
			stat := s.Pool.Stat()
			if s.guard() != "" || stat.MaxConns() > 1 && stat.AcquiredConns() >= stat.MaxConns()-1 {
				sleep(ctx, time.Second)
				continue
			}
			if s.Budget != nil && s.Budget.Pressure(ctx) != "" {
				sleep(ctx, 5*time.Second)
				continue
			}
		}
		started := time.Now()
		progress, err := fc.ProcessBatch(ctx, batch, c.Apply)
		if err != nil && ctx.Err() == nil {
			s.Logf("sched: consumer %s: %v", c.Name, err)
		}
		if progress.Applied > 0 && err == nil {
			idle = 200 * time.Millisecond
			if c.Background {
				delay := time.Second
				var foreground bool
				probe, cancel := context.WithTimeout(ctx, time.Second)
				probeErr := s.Pool.QueryRow(probe, `SELECT EXISTS(SELECT 1 FROM wc.feed_pending WHERE consumer='census' AND kind='character' LIMIT 1)`).Scan(&foreground)
				cancel()
				if foreground || probeErr != nil || time.Since(started) > 500*time.Millisecond {
					delay = 2 * time.Second
				}
				sleep(ctx, delay)
			}
			continue
		}
		sleep(ctx, idle)
		if idle < 5*time.Second {
			idle *= 2
		}
	}
}

// RunDue runs the earliest due job of one area, if the area is free and this
// process knows the job. It reports whether a job was started.
func (s *Scheduler) RunDue(ctx context.Context, area string) (bool, error) {
	s.init()
	names := make([]string, 0, len(s.jobs))
	for n := range s.jobs {
		names = append(names, n)
	}
	sort.Strings(names)
	var name string
	err := pgx.BeginFunc(ctx, s.Pool, func(tx pgx.Tx) error {
		// Serialize claims per area across processes; the lease does the rest.
		if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended('wcjob:' || $1, 0))`, area); err != nil {
			return err
		}
		err := tx.QueryRow(ctx, `
			UPDATE wc.job j SET lease_owner = $2, lease_until = now() + $3::interval, last_start = now()
			 WHERE j.name = (SELECT c.name FROM wc.job c
			                  WHERE c.enabled AND c.area = $1 AND c.next_run <= now() AND c.name = ANY ($4)
			                    AND NOT EXISTS (SELECT 1 FROM wc.job o WHERE o.area = $1 AND o.lease_until > now())
			                  ORDER BY c.next_run, c.name LIMIT 1)
			RETURNING j.name`, area, s.Owner, s.Lease.String(), names).Scan(&name)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		return err
	})
	if err != nil || name == "" {
		return false, err
	}
	return true, s.run(ctx, area, s.jobs[name])
}

func (s *Scheduler) run(ctx context.Context, area string, j Job) error {
	pool := j.Pool
	if pool == nil {
		pool = s.Pool
	}
	start := time.Now()
	if j.Heavy || area == "maintenance" {
		if msg := s.guard(); msg != "" {
			return s.finish(ctx, j.Name, start, 0, nil, nil, errors.New(msg), GuardDelay)
		}
	}
	if j.Heavy {
		select {
		case s.heavy <- struct{}{}:
			defer func() { <-s.heavy }()
		case <-ctx.Done():
			return ctx.Err()
		}
	}

	// Renew the lease while the job runs.
	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	if s.Budget != nil {
		runCtx = WithBudget(runCtx, s.Budget)
		if j.Heavy {
			lease, err := s.Budget.AcquireHeavy(ctx)
			if err != nil {
				if !errors.Is(err, ErrDeferred) {
					err = fmt.Errorf("%w: %v", ErrBudget, err)
				}
				return s.finish(ctx, j.Name, start, 0, nil, nil, err, DeferDelay)
			}
			defer lease.Release()
			runCtx = context.WithValue(runCtx, leaseKey{}, lease)
		}
	}
	go func() {
		t := time.NewTicker(s.Lease / 3)
		defer t.Stop()
		for {
			select {
			case <-runCtx.Done():
				return
			case <-t.C:
				tag, err := s.Pool.Exec(runCtx, `UPDATE wc.job SET lease_until = now() + $3::interval
				  WHERE name = $1 AND lease_owner = $2`, j.Name, s.Owner, s.Lease.String())
				if err != nil || tag.RowsAffected() != 1 {
					s.Logf("ALERT sched: job %s lease renewal lost: %v", j.Name, err)
					cancel()
					return
				}
			}
		}
	}()

	wal0, temp0 := s.counters(ctx)
	rows, err := safeRun(runCtx, pool, j)
	wal1, temp1 := s.counters(ctx)
	if err != nil {
		s.Logf("sched: job %s failed after %s: %v", j.Name, time.Since(start).Round(time.Millisecond), err)
	}
	var delay time.Duration
	if errors.Is(err, ErrDeferred) {
		delay = DeferDelay
	}
	return s.finish(ctx, j.Name, start, rows, diff(wal0, wal1), diff(temp0, temp1), err, delay)
}

func safeRun(ctx context.Context, pool *pgxpool.Pool, j Job) (rows int64, err error) {
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("panic: %v", r)
		}
	}()
	return j.Run(ctx, pool)
}

// finish releases the lease, records the run and schedules the next one: the
// next multiple of every after the previous due time (no drift, no catch-up
// bursts), or delay from now when delay is set.
func (s *Scheduler) finish(ctx context.Context, name string, start time.Time, rows int64, wal, temp *int64, runErr error, delay time.Duration) error {
	ms := time.Since(start).Milliseconds()
	var msg *string
	if runErr != nil {
		m := runErr.Error()
		msg = &m
	}
	// Recorded even if the run's own context was cancelled.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 8*time.Second)
	defer cancel()
	return pgx.BeginFunc(ctx, s.Pool, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `
			UPDATE wc.job SET lease_owner = NULL, lease_until = NULL, last_ms = $3, last_error = $4,
			       consecutive_failures=CASE WHEN $4::text IS NULL THEN 0 WHEN $5::bigint > 0 THEN consecutive_failures ELSE least(consecutive_failures+1,30) END,
			       last_ok = CASE WHEN $4::text IS NULL THEN now() ELSE last_ok END,
			       paused_since = CASE WHEN $4::text IS NULL THEN NULL WHEN $5::bigint > 0 THEN coalesce(paused_since, now()) ELSE paused_since END,
			       next_run = CASE
			         WHEN $5::bigint > 0 THEN now() + make_interval(secs => $5::bigint)
			         WHEN $4::text IS NOT NULL THEN now()+make_interval(secs=>least(3600,30*power(2,least(consecutive_failures,7)))::integer)
			         WHEN every IS NULL THEN 'infinity'
			         ELSE next_run + every * greatest(1, ceil(extract(epoch FROM now() - next_run) / extract(epoch FROM every)))
			       END
			 WHERE name = $1 AND lease_owner = $2`, name, s.Owner, ms, msg, int64(delay/time.Second))
		if err != nil {
			return err
		}
		if tag.RowsAffected() != 1 {
			return fmt.Errorf("job %s lease lost before completion", name)
		}
		if runErr == nil {
			if _, err := tx.Exec(ctx, `DELETE FROM wc.job_alert WHERE job=$1`, name); err != nil {
				return err
			}
		} else if delay > 0 {
			if _, err := tx.Exec(ctx, `INSERT INTO wc.job_alert(job,last_error,failures)
			 SELECT name,'held since '||to_char(paused_since AT TIME ZONE 'UTC','YYYY-MM-DD HH24:MI')||' UTC: '||last_error,0
			   FROM wc.job WHERE name=$1 AND paused_since <= now()-make_interval(secs=>$2::bigint)
			 ON CONFLICT(job) DO UPDATE SET last_error=excluded.last_error`, name, int64(s.PauseAlert/time.Second)); err != nil {
				return err
			}
		} else {
			if _, err := tx.Exec(ctx, `INSERT INTO wc.job_alert(job,last_error,failures)
			 SELECT name,last_error,consecutive_failures FROM wc.job WHERE name=$1 AND consecutive_failures>=3
			 ON CONFLICT(job) DO UPDATE SET last_error=excluded.last_error,failures=excluded.failures`, name); err != nil {
				return err
			}
		}
		_, err = tx.Exec(ctx, `INSERT INTO wc.job_run (job, started_at, ms, rows_in, wal_bytes, temp_bytes, ok, error)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8) ON CONFLICT DO NOTHING`,
			name, start, ms, rows, wal, temp, runErr == nil, msg)
		return err
	})
}

// guard returns a refusal message when free disk is under MinFree.
func (s *Scheduler) guard() string {
	free := s.Free
	if free == nil {
		free = diskFree
	}
	guards := s.Volumes
	if s.MinFree != 0 && s.DiskPath != "" {
		guards = append([]Volume{{Path: s.DiskPath, MinFree: s.MinFree}}, guards...)
	}
	for i, g := range guards {
		if g.Path == "" || g.MinFree == 0 {
			continue
		}
		n, err := free(g.Path)
		if err != nil {
			return "disk guard: " + g.Path + ": " + err.Error()
		}
		if n < g.MinFree {
			where := ""
			if i > 0 || s.DiskPath == "" || s.MinFree == 0 {
				where = " on " + g.Path
			}
			return fmt.Sprintf("disk guard: %.1f GiB free%s, below %.1f GiB", float64(n)/(1<<30), where, float64(g.MinFree)/(1<<30))
		}
	}
	return ""
}

// counters reads the WAL position and the database's temp bytes. Temp bytes
// are database-wide, so concurrent work is included; WAL likewise.
func (s *Scheduler) counters(ctx context.Context) (*int64, *int64) {
	var wal, temp int64
	err := s.Pool.QueryRow(ctx, `SELECT pg_wal_lsn_diff(pg_current_wal_lsn(), '0/0')::bigint,
		coalesce((SELECT temp_bytes FROM pg_stat_database WHERE datname = current_database()), 0)`).Scan(&wal, &temp)
	if err != nil {
		return nil, nil
	}
	return &wal, &temp
}

func diff(a, b *int64) *int64 {
	if a == nil || b == nil {
		return nil
	}
	d := *b - *a
	return &d
}

func sleep(ctx context.Context, d time.Duration) {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
	case <-t.C:
	}
}

func diskFree(path string) (uint64, error) { return disk.Free(path) }
