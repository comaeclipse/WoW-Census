package sched

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strconv"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Budget is the server-wide admission control for heavy work
// (ARCHITECTURE.md §6, checklist item 4). It lives in PostgreSQL, so it holds
// across every process that shares the cluster:
//
//   - Heavy slots: session advisory locks (BudgetLockClass, 1..Slots), held on
//     a dedicated connection while a heavy job runs. At most Slots heavy jobs
//     run server-wide; a crashed process's locks end with its session.
//   - Bootstrap: one advisory lock (BudgetLockClass, BootstrapLockKey). Exactly
//     one bootstrap runs at a time, and it also holds a heavy slot.
//   - Pressure: heavy work and background consumers yield (ErrDeferred) while
//     aggregate temp files pass TempBudget, client connections pass ConnShare
//     of max_connections, an ingest backend waits on a lock, an ingest job is
//     overdue, or a foreground feed consumer lags.
//
// Ingest work is never admitted through a Budget: it keeps its own
// per-process slots, so background load can never make ingest wait (rule 5).
// The disk guards are separate and unchanged.
type Budget struct {
	Pool       *pgxpool.Pool // probes; lock connections use its connection config
	Slots      int           // heavy slots server-wide (default 2)
	TempBudget uint64        // aggregate temp file bytes on every tablespace (default 4 GiB)
	ConnShare  float64       // client backends / max_connections (default 0.8)
	IngestLag  time.Duration // ingest-area job overdue without a lease (default 2 min)
	FeedLag    time.Duration // oldest pending change of a foreground consumer (default 2 min)
	// Background consumers (bootstraps draining through the feed) are left
	// out of FeedLag: their backlog is expected and must not stop other work.
	Background []string
	// ProbeEvery caches the pressure probe (default 5 s).
	ProbeEvery time.Duration
	Logf       func(string, ...any)

	once     sync.Once
	mu       sync.Mutex
	probedAt time.Time
	reason   string
}

const (
	// BudgetLockClass is the advisory-lock class of every budget lock
	// ('wc' in ASCII), visible in pg_locks as classid.
	BudgetLockClass = 0x7763
	// BootstrapLockKey is the objid of the single bootstrap lock.
	BootstrapLockKey = 1000
)

// ErrBudget marks a deferral by the server-wide budget. It wraps ErrDeferred.
var ErrBudget = fmt.Errorf("%w: server budget", ErrDeferred)

func (b *Budget) init() {
	b.once.Do(func() {
		if b.Slots <= 0 {
			b.Slots = 2
		}
		if b.TempBudget == 0 {
			b.TempBudget = 4 << 30
		}
		if b.ConnShare <= 0 {
			b.ConnShare = 0.8
		}
		if b.IngestLag <= 0 {
			b.IngestLag = 2 * time.Minute
		}
		if b.FeedLag <= 0 {
			b.FeedLag = 2 * time.Minute
		}
		if b.ProbeEvery <= 0 {
			b.ProbeEvery = 5 * time.Second
		}
		if b.Logf == nil {
			b.Logf = func(string, ...any) {}
		}
	})
}

// Pressure returns why heavy or background work must wait now, or "".
// A failed probe is itself a reason: work waits rather than run blind.
func (b *Budget) Pressure(ctx context.Context) string {
	b.init()
	b.mu.Lock()
	defer b.mu.Unlock()
	if !b.probedAt.IsZero() && time.Since(b.probedAt) < b.ProbeEvery {
		return b.reason
	}
	b.reason = b.probe(ctx)
	b.probedAt = time.Now()
	return b.reason
}

func (b *Budget) probe(ctx context.Context) string {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	var temp int64
	var conns, maxConns, ingestWaits int
	var ingestOverdue, feedLag float64
	background := b.Background
	if background == nil {
		background = []string{}
	}
	err := b.Pool.QueryRow(ctx, `SELECT
	  (SELECT coalesce(sum(f.size), 0) FROM pg_tablespace t CROSS JOIN LATERAL pg_ls_tmpdir(t.oid) f
	    WHERE t.spcname <> 'pg_global')::bigint,
	  (SELECT count(*) FROM pg_stat_activity WHERE backend_type = 'client backend')::int,
	  current_setting('max_connections')::int,
	  (SELECT count(*) FROM pg_stat_activity WHERE usename = 'wc_ingest' AND wait_event_type = 'Lock')::int,
	  coalesce((SELECT extract(epoch FROM now() - min(next_run)) FROM wc.job
	    WHERE enabled AND area = 'ingest' AND next_run < now() AND (lease_until IS NULL OR lease_until < now())), 0)::float8,
	  coalesce((SELECT max(extract(epoch FROM now() - o.changed_at)) FROM wc.feed_consumer c
	    CROSS JOIN LATERAL (SELECT p.changed_at FROM wc.feed_pending p WHERE p.consumer = c.name
	                         ORDER BY p.changed_at LIMIT 1) o
	    WHERE c.enabled AND c.name <> ALL ($1::text[])), 0)::float8`, background).
		Scan(&temp, &conns, &maxConns, &ingestWaits, &ingestOverdue, &feedLag)
	switch {
	case err != nil:
		return "budget probe: " + err.Error()
	case uint64(temp) >= b.TempBudget:
		return fmt.Sprintf("temp files %.1f GiB, budget %.1f GiB", float64(temp)/(1<<30), float64(b.TempBudget)/(1<<30))
	case float64(conns) >= b.ConnShare*float64(maxConns):
		return fmt.Sprintf("connections %d of %d", conns, maxConns)
	case ingestWaits > 0:
		return fmt.Sprintf("%d ingest backends waiting on locks", ingestWaits)
	case ingestOverdue >= b.IngestLag.Seconds():
		return fmt.Sprintf("ingest job overdue %.0f s", ingestOverdue)
	case feedLag >= b.FeedLag.Seconds():
		return fmt.Sprintf("feed lag %.0f s", feedLag)
	}
	return ""
}

// Lease is a held budget admission: heavy slots and/or the bootstrap lock on
// one dedicated connection. Release ends them all.
type Lease struct {
	b    *Budget
	conn *pgx.Conn
	keys []int32
}

// Release drops every lock of the lease. Safe to call twice.
func (l *Lease) Release() {
	if l == nil || l.conn == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = l.conn.Close(ctx) // session advisory locks end with the session
	l.conn = nil
}

func (b *Budget) connect(ctx context.Context) (*pgx.Conn, error) {
	cfg := b.Pool.Config().ConnConfig.Copy()
	if cfg.RuntimeParams == nil {
		cfg.RuntimeParams = map[string]string{}
	}
	cfg.RuntimeParams["application_name"] = "wc-budget"
	return pgx.ConnectConfig(ctx, cfg)
}

func tryLock(ctx context.Context, conn *pgx.Conn, key int32) (bool, error) {
	var ok bool
	err := conn.QueryRow(ctx, `SELECT pg_try_advisory_lock($1, $2)`, int32(BudgetLockClass), key).Scan(&ok)
	return ok, err
}

func (l *Lease) takeSlot(ctx context.Context) error {
	for slot := int32(1); slot <= int32(l.b.Slots); slot++ {
		ok, err := tryLock(ctx, l.conn, slot)
		if err != nil {
			return err
		}
		if ok {
			l.keys = append(l.keys, slot)
			return nil
		}
	}
	return fmt.Errorf("%w: all %d heavy slots busy", ErrBudget, l.b.Slots)
}

// AcquireHeavy admits one heavy job: no pressure, and a free slot. A refusal
// wraps ErrDeferred.
func (b *Budget) AcquireHeavy(ctx context.Context) (*Lease, error) {
	b.init()
	if r := b.Pressure(ctx); r != "" {
		return nil, fmt.Errorf("%w: %s", ErrBudget, r)
	}
	conn, err := b.connect(ctx)
	if err != nil {
		return nil, err
	}
	l := &Lease{b: b, conn: conn}
	if err := l.takeSlot(ctx); err != nil {
		l.Release()
		return nil, err
	}
	return l, nil
}

// AcquireBootstrap admits a bootstrap: the single bootstrap lock plus a heavy
// slot, under no pressure. A refusal wraps ErrDeferred.
func (b *Budget) AcquireBootstrap(ctx context.Context) (*Lease, error) {
	b.init()
	if r := b.Pressure(ctx); r != "" {
		return nil, fmt.Errorf("%w: %s", ErrBudget, r)
	}
	conn, err := b.connect(ctx)
	if err != nil {
		return nil, err
	}
	l := &Lease{b: b, conn: conn}
	if err := l.bootstrap(ctx); err != nil {
		l.Release()
		return nil, err
	}
	if err := l.takeSlot(ctx); err != nil {
		l.Release()
		return nil, err
	}
	return l, nil
}

func (l *Lease) bootstrap(ctx context.Context) error {
	ok, err := tryLock(ctx, l.conn, BootstrapLockKey)
	if err != nil {
		return err
	}
	if !ok {
		return fmt.Errorf("%w: another bootstrap is running", ErrBudget)
	}
	l.keys = append(l.keys, BootstrapLockKey)
	return nil
}

type leaseKey struct{}
type budgetKey struct{}

// HoldBootstrap admits a bootstrap from inside a job or command. Under the
// scheduler, a heavy job adds the bootstrap lock to the slot it already
// holds; elsewhere it takes the lock and a slot itself. Without a budget in
// ctx (tests, ingest) it admits at once. Call release when the bootstrap
// stops (finished or paused between bounded pages); errors wrap ErrDeferred
// when it must wait.
func HoldBootstrap(ctx context.Context) (release func(), err error) {
	if l, _ := ctx.Value(leaseKey{}).(*Lease); l != nil && l.conn != nil {
		if err := l.bootstrap(ctx); err != nil {
			return func() {}, err
		}
		return func() {
			c, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			if l.conn != nil {
				_, _ = l.conn.Exec(c, `SELECT pg_advisory_unlock($1, $2)`, int32(BudgetLockClass), int32(BootstrapLockKey))
			}
		}, nil
	}
	b, _ := ctx.Value(budgetKey{}).(*Budget)
	if b == nil {
		return func() {}, nil
	}
	l, err := b.AcquireBootstrap(ctx)
	if err != nil {
		return func() {}, err
	}
	return l.Release, nil
}

// WithBudget makes HoldBootstrap use b in ctx (for commands outside the
// scheduler, such as a one-off bootstrap).
func WithBudget(ctx context.Context, b *Budget) context.Context {
	return context.WithValue(ctx, budgetKey{}, b)
}

// Yield reports whether background work should pause now: the budget's
// pressure (when ctx carries one) as an error wrapping ErrDeferred. Bounded
// bootstraps call it between pages.
func Yield(ctx context.Context) error {
	b, _ := ctx.Value(budgetKey{}).(*Budget)
	if b == nil {
		return nil
	}
	if r := b.Pressure(ctx); r != "" {
		return fmt.Errorf("%w: %s", ErrBudget, r)
	}
	return nil
}

// Wait admits a heavy job (or, with bootstrap, a bootstrap) for work outside
// the scheduler: one-off commands and wchold. It retries every poll until
// admitted or until wait has passed; the last refusal wraps ErrDeferred.
func (b *Budget) Wait(ctx context.Context, bootstrap bool, wait, poll time.Duration) (*Lease, error) {
	if poll <= 0 {
		poll = 5 * time.Second
	}
	deadline := time.Now().Add(wait)
	for {
		var l *Lease
		var err error
		if bootstrap {
			l, err = b.AcquireBootstrap(ctx)
		} else {
			l, err = b.AcquireHeavy(ctx)
		}
		if err == nil || !errors.Is(err, ErrDeferred) || !time.Now().Add(poll).Before(deadline) {
			return l, err
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(poll):
		}
	}
}

// BudgetFromEnv is the server budget every process must share:
// WC_HEAVY_SLOTS (default 2) and WC_TEMP_BUDGET_GIB (default 4), with the
// given background consumers left out of the feed-lag check.
func BudgetFromEnv(pool *pgxpool.Pool, background []string, logf func(string, ...any)) *Budget {
	return &Budget{
		Pool:       pool,
		Slots:      envPositive("WC_HEAVY_SLOTS", 2),
		TempBudget: uint64(envPositive("WC_TEMP_BUDGET_GIB", 4)) << 30,
		Background: background,
		Logf:       logf,
	}
}

func envPositive(k string, d int) int {
	if n, err := strconv.Atoi(os.Getenv(k)); err == nil && n > 0 {
		return n
	}
	return d
}
