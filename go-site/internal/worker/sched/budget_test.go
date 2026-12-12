package sched_test

import (
	"context"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"wowcensus.io/go-site/internal/testkit"
	"wowcensus.io/go-site/internal/worker/sched"
)

// The budget is server-wide: two Budget values stand for two processes.
func TestHeavySlotsAreServerWide(t *testing.T) {
	d := testkit.New(t)
	ctx := context.Background()
	p1 := &sched.Budget{Pool: rolePool(t, d, "wc_worker"), Slots: 2}
	p2 := &sched.Budget{Pool: rolePool(t, d, "wc_maint"), Slots: 2}
	a, err := p1.AcquireHeavy(ctx)
	if err != nil {
		t.Fatal(err)
	}
	b, err := p2.AcquireHeavy(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := p1.AcquireHeavy(ctx); !errors.Is(err, sched.ErrDeferred) {
		t.Fatalf("third heavy job admitted across processes: %v", err)
	}
	var held int
	if err := d.Pool.QueryRow(ctx, `SELECT count(*) FROM pg_locks WHERE locktype='advisory' AND classid=$1 AND granted`, sched.BudgetLockClass).Scan(&held); err != nil || held != 2 {
		t.Fatal("held slots", held, err)
	}
	a.Release()
	a.Release()
	c, err := p2.AcquireHeavy(ctx)
	if err != nil {
		t.Fatalf("slot not freed by release: %v", err)
	}
	b.Release()
	c.Release()
}

func TestExactlyOneBootstrap(t *testing.T) {
	d := testkit.New(t)
	ctx := context.Background()
	p1 := &sched.Budget{Pool: rolePool(t, d, "wc_worker"), Slots: 3}
	p2 := &sched.Budget{Pool: rolePool(t, d, "wc_worker"), Slots: 3}
	release, err := sched.HoldBootstrap(sched.WithBudget(ctx, p1))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := sched.HoldBootstrap(sched.WithBudget(ctx, p2)); !errors.Is(err, sched.ErrDeferred) || !strings.Contains(err.Error(), "another bootstrap") {
		t.Fatalf("second bootstrap admitted: %v", err)
	}
	// A bootstrap also takes a heavy slot: 3 slots leave 2 heavy jobs.
	h1, err := p2.AcquireHeavy(ctx)
	if err != nil {
		t.Fatal(err)
	}
	h2, err := p2.AcquireHeavy(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := p2.AcquireHeavy(ctx); !errors.Is(err, sched.ErrDeferred) {
		t.Fatalf("bootstrap did not hold a heavy slot: %v", err)
	}
	h1.Release()
	h2.Release()
	release()
	release2, err := sched.HoldBootstrap(sched.WithBudget(ctx, p2))
	if err != nil {
		t.Fatalf("bootstrap lock not freed: %v", err)
	}
	release2()
	// Without a budget (tests, ingest) a bootstrap is admitted at once.
	r, err := sched.HoldBootstrap(ctx)
	if err != nil {
		t.Fatal(err)
	}
	r()
}

// A heavy job without a free slot is deferred (retry soon, no failure), and a
// bootstrap inside a scheduled heavy job reuses that job's slot.
func TestSchedulerDefersHeavyJobsOnBudget(t *testing.T) {
	d := testkit.New(t)
	ctx := context.Background()
	pool := rolePool(t, d, "wc_worker")
	addJob(t, d, "big", "census", "1 hour")
	budget := &sched.Budget{Pool: pool, Slots: 1}
	var ran atomic.Int32
	var bootstrapErr error
	s := &sched.Scheduler{Pool: pool, Owner: "budget-test", Budget: budget, Jobs: []sched.Job{{Name: "big", Heavy: true,
		Run: func(ctx context.Context, _ *pgxpool.Pool) (int64, error) {
			ran.Add(1)
			release, err := sched.HoldBootstrap(ctx)
			bootstrapErr = err
			release()
			return 1, nil
		}}}}
	other := &sched.Budget{Pool: rolePool(t, d, "wc_maint"), Slots: 1}
	hold, err := other.AcquireHeavy(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if ok, err := s.RunDue(ctx, "census"); err != nil || !ok {
		t.Fatal(ok, err)
	}
	lastErr, next, _ := jobState(t, d, "big")
	if ran.Load() != 0 || lastErr == nil || !strings.Contains(*lastErr, "heavy slots busy") || next > sched.DeferDelay.Seconds()+1 {
		t.Fatalf("not deferred: ran %d, error %v, next in %.0f s", ran.Load(), lastErr, next)
	}
	var failures int
	if err := d.Pool.QueryRow(ctx, `SELECT consecutive_failures FROM wc.job WHERE name='big'`).Scan(&failures); err != nil || failures != 0 {
		t.Fatal("deferral counted as failure", failures, err)
	}
	hold.Release()
	d.Exec(t, `UPDATE wc.job SET next_run=now()-interval '1 second' WHERE name='big'`)
	if ok, err := s.RunDue(ctx, "census"); err != nil || !ok {
		t.Fatal(ok, err)
	}
	if lastErr, _, _ := jobState(t, d, "big"); ran.Load() != 1 || lastErr != nil || bootstrapErr != nil {
		t.Fatalf("job did not run: ran %d, error %v, bootstrap %v", ran.Load(), lastErr, bootstrapErr)
	}
}

func TestPressureDefersBackgroundWork(t *testing.T) {
	d := testkit.New(t)
	ctx := context.Background()
	pool := rolePool(t, d, "wc_worker")
	fresh := func(b *sched.Budget) *sched.Budget { b.Pool = pool; b.ProbeEvery = time.Nanosecond; return b }

	if r := fresh(&sched.Budget{}).Pressure(ctx); r != "" {
		t.Fatalf("idle database under pressure: %s", r)
	}
	if r := fresh(&sched.Budget{ConnShare: 0.0001}).Pressure(ctx); !strings.HasPrefix(r, "connections") {
		t.Fatalf("connection share: %q", r)
	}
	if r := fresh(&sched.Budget{TempBudget: 1}).Pressure(ctx); r != "" && !strings.HasPrefix(r, "temp files") {
		t.Fatalf("temp budget: %q", r)
	}
	// An overdue ingest job (no lease) means ingest is starved.
	addJob(t, d, "ingest_fixture", "ingest", "1 minute")
	d.Exec(t, `UPDATE wc.job SET next_run = now() - interval '5 minutes' WHERE name = 'ingest_fixture'`)
	if r := fresh(&sched.Budget{}).Pressure(ctx); !strings.HasPrefix(r, "ingest job overdue") {
		t.Fatalf("ingest lag: %q", r)
	}
	d.Exec(t, `UPDATE wc.job SET lease_owner = 'wcingest', lease_until = now() + interval '1 minute' WHERE name = 'ingest_fixture'`)
	// A foreground consumer's old change is feed lag; a background one's is not.
	d.Exec(t, `INSERT INTO wc.feed_consumer(name,owner,kinds) VALUES ('fg_fixture','claude','{character}'), ('bg_fixture','claude','{character}');
		SELECT wc.feed_emit('character','classic','{old}');
		UPDATE wc.feed_pending SET changed_at = now() - interval '10 minutes' WHERE consumer = 'bg_fixture'`)
	if r := fresh(&sched.Budget{Background: []string{"bg_fixture"}}).Pressure(ctx); r != "" {
		t.Fatalf("background backlog counted as lag: %q", r)
	}
	d.Exec(t, `UPDATE wc.feed_pending SET changed_at = now() - interval '10 minutes' WHERE consumer = 'fg_fixture'`)
	if r := fresh(&sched.Budget{Background: []string{"bg_fixture"}}).Pressure(ctx); !strings.HasPrefix(r, "feed lag") {
		t.Fatalf("feed lag: %q", r)
	}
	// Under pressure a heavy job is refused before any slot is taken.
	if _, err := fresh(&sched.Budget{Background: []string{"bg_fixture"}}).AcquireHeavy(ctx); !errors.Is(err, sched.ErrDeferred) {
		t.Fatal(err)
	}
	if err := sched.Yield(sched.WithBudget(ctx, fresh(&sched.Budget{}))); !errors.Is(err, sched.ErrDeferred) {
		t.Fatal("Yield ignored pressure", err)
	}
}

// One-off commands (wchold, wcworker seed/compare/selftest) wait for a slot
// that a scheduled job in another process holds, and get it once it frees.
func TestWaitAdmitsWhenSlotFrees(t *testing.T) {
	d := testkit.New(t)
	ctx := context.Background()
	held := &sched.Budget{Pool: rolePool(t, d, "wc_worker"), Slots: 1}
	oneOff := &sched.Budget{Pool: rolePool(t, d, "wc_maint"), Slots: 1}
	l, err := held.AcquireHeavy(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := oneOff.Wait(ctx, false, 300*time.Millisecond, 100*time.Millisecond); !errors.Is(err, sched.ErrDeferred) {
		t.Fatalf("while the slot is held: %v", err)
	}
	time.AfterFunc(300*time.Millisecond, l.Release)
	got, err := oneOff.Wait(ctx, false, 5*time.Second, 100*time.Millisecond)
	if err != nil {
		t.Fatalf("after release: %v", err)
	}
	if _, err := held.AcquireHeavy(ctx); !errors.Is(err, sched.ErrDeferred) {
		t.Fatalf("the one-off's slot is not enforced on the scheduler: %v", err)
	}
	got.Release()
	b, err := oneOff.Wait(ctx, true, time.Second, 100*time.Millisecond)
	if err != nil {
		t.Fatal(err)
	}
	defer b.Release()
	if _, err := held.Wait(ctx, true, 300*time.Millisecond, 100*time.Millisecond); !errors.Is(err, sched.ErrDeferred) {
		t.Fatalf("second bootstrap admitted: %v", err)
	}
}
