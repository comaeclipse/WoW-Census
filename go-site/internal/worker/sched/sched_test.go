package sched_test

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"wowcensus.io/go-site/internal/testkit"
	"wowcensus.io/go-site/internal/worker/feed"
	"wowcensus.io/go-site/internal/worker/sched"
)

// rolePool connects to the test database as one of the application roles.
func rolePool(t *testing.T, d *testkit.DB, role string) *pgxpool.Pool {
	t.Helper()
	u, err := url.Parse(d.URL)
	if err != nil {
		t.Fatal(err)
	}
	u.User = url.User(role)
	p, err := pgxpool.New(context.Background(), u.String())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(p.Close)
	return p
}

func addJob(t *testing.T, d *testkit.DB, name, area, every string) {
	t.Helper()
	d.Exec(t, `INSERT INTO wc.job (name, area, owner, every, enabled, next_run) VALUES ($1, $2, 'claude', $3::interval, true, now() - interval '1 second')`,
		name, area, every)
}

func jobState(t *testing.T, d *testkit.DB, name string) (lastErr *string, nextIn float64, owner *string) {
	t.Helper()
	if err := d.Pool.QueryRow(context.Background(), `SELECT last_error, extract(epoch FROM next_run - now()), lease_owner FROM wc.job WHERE name = $1`, name).
		Scan(&lastErr, &nextIn, &owner); err != nil {
		t.Fatal(err)
	}
	return
}

func TestOneJobPerAreaAcrossProcesses(t *testing.T) {
	d := testkit.New(t)
	ctx := context.Background()
	pool := rolePool(t, d, "wc_worker")
	addJob(t, d, "a1", "census", "1 hour")
	addJob(t, d, "a2", "census", "1 hour")
	addJob(t, d, "b1", "serving", "1 hour")
	release := make(chan struct{})
	started := make(chan string, 4)
	block := func(name string) sched.Job {
		return sched.Job{Name: name, Run: func(ctx context.Context, _ *pgxpool.Pool) (int64, error) {
			started <- name
			<-release
			return 1, nil
		}}
	}
	all := []sched.Job{block("a1"), block("a2"), block("b1")}
	p1 := &sched.Scheduler{Pool: pool, Owner: "p1", Jobs: all}
	p2 := &sched.Scheduler{Pool: pool, Owner: "p2", Jobs: all}

	done := make(chan error, 1)
	go func() { _, err := p1.RunDue(ctx, "census"); done <- err }()
	if got := <-started; got != "a1" {
		t.Fatalf("first census job = %s, want a1 (earliest, then by name)", got)
	}
	// The census area is busy: another process must not start a2.
	if ran, err := p2.RunDue(ctx, "census"); err != nil || ran {
		t.Fatalf("second census job started while a1 runs (ran=%v err=%v)", ran, err)
	}
	// Other areas are independent.
	go func() { _, _ = p2.RunDue(ctx, "serving") }()
	if got := <-started; got != "b1" {
		t.Fatalf("serving job = %s", got)
	}
	close(release)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	// a1 finished: a2 may run now, and a1 is not due again for an hour.
	if ran, err := p2.RunDue(ctx, "census"); err != nil || !ran {
		t.Fatalf("a2 did not run after a1 finished (ran=%v err=%v)", ran, err)
	}
	if _, next, owner := jobState(t, d, "a1"); next < 3500 || next > 3601 || owner != nil {
		t.Fatalf("a1 next run in %.0fs owner %v, want about an hour and no lease", next, owner)
	}
	var runs int
	var wal, temp *int64
	if err := d.Pool.QueryRow(ctx, `SELECT count(*), max(wal_bytes), max(temp_bytes) FROM wc.job_run WHERE ok`).Scan(&runs, &wal, &temp); err != nil || runs < 2 {
		t.Fatalf("job_run rows = %d (%v)", runs, err)
	}
	if wal == nil || temp == nil {
		t.Fatal("job_run has no WAL or temp measurement (the worker role cannot read them?)")
	}
}

func TestExpiredLeaseRunsAgainAndScheduleDoesNotDrift(t *testing.T) {
	d := testkit.New(t)
	ctx := context.Background()
	addJob(t, d, "j", "census", "1 hour")
	// A crashed process: lease expired, job still due 3.5 hours late.
	d.Exec(t, `UPDATE wc.job SET lease_owner = 'dead', lease_until = now() - interval '1 second',
		next_run = now() - interval '3 hours 30 minutes' WHERE name = 'j'`)
	var n atomic.Int32
	s := &sched.Scheduler{Pool: rolePool(t, d, "wc_worker"), Owner: "p", Jobs: []sched.Job{{Name: "j",
		Run: func(context.Context, *pgxpool.Pool) (int64, error) { n.Add(1); return 0, nil }}}}
	if ran, err := s.RunDue(ctx, "census"); err != nil || !ran || n.Load() != 1 {
		t.Fatalf("ran=%v err=%v runs=%d", ran, err, n.Load())
	}
	// Next run is the next whole hour after the old due time (30 minutes from now), not now + 1 hour.
	if _, next, _ := jobState(t, d, "j"); next < 1700 || next > 1801 {
		t.Fatalf("next run in %.0fs, want about 1800", next)
	}
}

func TestDiskGuardRefusesMaintenanceAndHeavyJobs(t *testing.T) {
	d := testkit.New(t)
	ctx := context.Background()
	addJob(t, d, "vacuumish", "maintenance", "1 day")
	addJob(t, d, "big", "census", "1 day")
	addJob(t, d, "light", "serving", "1 day")
	var ran atomic.Int32
	job := func(name string, heavy bool) sched.Job {
		return sched.Job{Name: name, Heavy: heavy, Run: func(context.Context, *pgxpool.Pool) (int64, error) { ran.Add(1); return 0, nil }}
	}
	s := &sched.Scheduler{Pool: rolePool(t, d, "wc_worker"), Owner: "p",
		Jobs:     []sched.Job{job("vacuumish", false), job("big", true), job("light", false)},
		DiskPath: "/data", MinFree: 12 << 30, Free: func(string) (uint64, error) { return 3 << 30, nil }}
	for _, area := range []string{"maintenance", "census", "serving"} {
		if _, err := s.RunDue(ctx, area); err != nil {
			t.Fatal(err)
		}
	}
	if ran.Load() != 1 {
		t.Fatalf("%d jobs ran under the disk guard, want only the light serving job", ran.Load())
	}
	for _, name := range []string{"vacuumish", "big"} {
		msg, next, _ := jobState(t, d, name)
		if msg == nil || !strings.Contains(*msg, "disk guard") || next < 290 || next > 301 {
			t.Fatalf("%s: error %v, next in %.0fs; want a disk guard refusal retried in 5 minutes", name, msg, next)
		}
	}
}

func TestFailuresAndPanicsAreRecorded(t *testing.T) {
	d := testkit.New(t)
	ctx := context.Background()
	addJob(t, d, "bad", "census", "10 minutes")
	addJob(t, d, "worse", "serving", "10 minutes")
	s := &sched.Scheduler{Pool: rolePool(t, d, "wc_worker"), Owner: "p", Jobs: []sched.Job{
		{Name: "bad", Run: func(context.Context, *pgxpool.Pool) (int64, error) { return 0, errors.New("boom") }},
		{Name: "worse", Run: func(context.Context, *pgxpool.Pool) (int64, error) { panic("kaboom") }},
	}}
	for _, area := range []string{"census", "serving"} {
		if _, err := s.RunDue(ctx, area); err != nil {
			t.Fatal(err)
		}
	}
	for name, want := range map[string]string{"bad": "boom", "worse": "panic: kaboom"} {
		msg, next, owner := jobState(t, d, name)
		if msg == nil || *msg != want || owner != nil || next < 25 || next > 31 {
			t.Fatalf("%s: error %v owner %v next %.0f", name, msg, owner, next)
		}
	}
}

func TestJobFailuresBackOffAlertAndRecover(t *testing.T) {
	d := testkit.New(t)
	ctx := context.Background()
	addJob(t, d, "retrying", "fetch", "1 day")
	fail := true
	s := &sched.Scheduler{Pool: rolePool(t, d, "wc_ingest"), Owner: "retry-test", Jobs: []sched.Job{{Name: "retrying", Run: func(context.Context, *pgxpool.Pool) (int64, error) {
		if fail {
			return 0, errors.New("temporary upstream failure")
		}
		return 1, nil
	}}}}
	for i := 0; i < 4; i++ {
		d.Exec(t, `UPDATE wc.job SET next_run=now()-interval '1 second' WHERE name='retrying'`)
		if ran, err := s.RunDue(ctx, "fetch"); err != nil || !ran {
			t.Fatal(ran, err)
		}
		_, next, _ := jobState(t, d, "retrying")
		want := float64(30 * (int64(1) << i))
		if next < want-3 || next > want+1 {
			t.Fatalf("retry %d delay %.1f, want %.1f", i, next, want)
		}
	}
	var alerts int
	if err := d.Pool.QueryRow(ctx, `SELECT count(*) FROM wc.job_alert WHERE job='retrying' AND failures=4`).Scan(&alerts); err != nil || alerts != 1 {
		t.Fatal(alerts, err)
	}
	fail = false
	d.Exec(t, `UPDATE wc.job SET next_run=now()-interval '1 second' WHERE name='retrying'`)
	if _, err := s.RunDue(ctx, "fetch"); err != nil {
		t.Fatal(err)
	}
	if err := d.Pool.QueryRow(ctx, `SELECT count(*) FROM wc.job_alert WHERE job='retrying'`).Scan(&alerts); err != nil || alerts != 0 {
		t.Fatal(alerts, err)
	}
}

func TestVolumeGuardIsIndependent(t *testing.T) {
	d := testkit.New(t)
	ctx := context.Background()
	addJob(t, d, "heavy", "serving", "1 hour")
	ran := false
	frees := map[string]uint64{"/data": 20 << 30, "/vol": 1 << 30}
	free := func(p string) (uint64, error) { return frees[p], nil }
	s := &sched.Scheduler{Pool: rolePool(t, d, "wc_worker"), Owner: "vol-test", DiskPath: "/data", MinFree: 12 << 30,
		Volumes: []sched.Volume{{Path: "/vol", MinFree: 5 << 30}}, Free: free,
		Jobs: []sched.Job{{Name: "heavy", Heavy: true, Run: func(context.Context, *pgxpool.Pool) (int64, error) { ran = true; return 1, nil }}}}
	if _, err := s.RunDue(ctx, "serving"); err != nil {
		t.Fatal(err)
	}
	lastErr, _, _ := jobState(t, d, "heavy")
	if ran || lastErr == nil || !strings.Contains(*lastErr, "on /vol") {
		t.Fatal(ran, lastErr)
	}
	frees["/vol"] = 10 << 30
	d.Exec(t, `UPDATE wc.job SET next_run=now()-interval '1 second' WHERE name='heavy'`)
	if _, err := s.RunDue(ctx, "serving"); err != nil || !ran {
		t.Fatal(ran, err)
	}
	d.Exec(t, `UPDATE wc.job SET next_run=now()-interval '1 second', enabled=true WHERE name='health_sample'`)
	h := &sched.Scheduler{Pool: rolePool(t, d, "wc_maint"), Owner: "vol-health", Jobs: []sched.Job{sched.HealthSampleVolume("/data", "/vol", free)}}
	if _, err := h.RunDue(ctx, "maintenance"); err != nil {
		t.Fatal(err)
	}
	var root, vol int64
	if err := d.Pool.QueryRow(ctx, `SELECT free_mb, vol_free_mb FROM wc.server_health_sample ORDER BY sampled_at DESC LIMIT 1`).Scan(&root, &vol); err != nil || root != 20<<10 || vol != 10<<10 {
		t.Fatal(root, vol, err)
	}
}

func TestDeferredJobsRetrySoonWithoutFailing(t *testing.T) {
	d := testkit.New(t)
	ctx := context.Background()
	addJob(t, d, "guarded", "ingest", "5 seconds")
	held := true
	s := &sched.Scheduler{Pool: rolePool(t, d, "wc_ingest"), Owner: "defer-test", Jobs: []sched.Job{{Name: "guarded", Run: func(context.Context, *pgxpool.Pool) (int64, error) {
		if !held {
			return 1, nil
		}
		return 0, fmt.Errorf("%w: feed backpressure", sched.ErrDeferred)
	}}}}
	for i := 0; i < 5; i++ {
		d.Exec(t, `UPDATE wc.job SET next_run=now()-interval '1 second' WHERE name='guarded'`)
		if ran, err := s.RunDue(ctx, "ingest"); err != nil || !ran {
			t.Fatal(ran, err)
		}
		lastErr, next, _ := jobState(t, d, "guarded")
		if lastErr == nil || next < sched.DeferDelay.Seconds()-3 || next > sched.DeferDelay.Seconds()+1 {
			t.Fatalf("deferral %d: next in %.1f s, error %v", i, next, lastErr)
		}
	}
	var failures, alerts int
	if err := d.Pool.QueryRow(ctx, `SELECT consecutive_failures, (SELECT count(*) FROM wc.job_alert WHERE job='guarded') FROM wc.job WHERE name='guarded'`).Scan(&failures, &alerts); err != nil || failures != 0 || alerts != 0 {
		t.Fatal(failures, alerts, err)
	}
	// A pause longer than PauseAlert raises one alert event; success clears it.
	d.Exec(t, `UPDATE wc.job SET paused_since=now()-interval '31 minutes', next_run=now()-interval '1 second' WHERE name='guarded'`)
	for i := 0; i < 2; i++ {
		d.Exec(t, `UPDATE wc.job SET next_run=now()-interval '1 second' WHERE name='guarded'`)
		if _, err := s.RunDue(ctx, "ingest"); err != nil {
			t.Fatal(err)
		}
	}
	var events int
	if err := d.Pool.QueryRow(ctx, `SELECT (SELECT count(*) FROM wc.job_alert WHERE job='guarded' AND failures=0),
	 (SELECT count(*) FROM wc.alert_event WHERE entity='guarded' AND summary LIKE 'Job paused by resource guards: held since %')`).Scan(&alerts, &events); err != nil || alerts != 1 || events != 1 {
		t.Fatal(alerts, events, err)
	}
	held = false
	d.Exec(t, `UPDATE wc.job SET next_run=now()-interval '1 second' WHERE name='guarded'`)
	if _, err := s.RunDue(ctx, "ingest"); err != nil {
		t.Fatal(err)
	}
	var paused *time.Time
	if err := d.Pool.QueryRow(ctx, `SELECT paused_since, (SELECT count(*) FROM wc.job_alert WHERE job='guarded') FROM wc.job WHERE name='guarded'`).Scan(&paused, &alerts); err != nil || paused != nil || alerts != 0 {
		t.Fatal(paused, alerts, err)
	}
}

func TestBuiltinJobsAsMaintenanceRole(t *testing.T) {
	d := testkit.New(t)
	ctx := context.Background()
	maint := rolePool(t, d, "wc_maint")
	d.Exec(t, `UPDATE wc.job SET enabled = true, next_run = now() - interval '1 second' WHERE name IN ('health_sample', 'job_run_retention');
		INSERT INTO wc.job_run (job, started_at, ms, ok) VALUES ('health_sample', now() - interval '100 days', 1, true)`)
	health := sched.HealthSample("/data", func(string) (uint64, error) { return 20 << 30, nil })
	health.Pool = maint
	ret := sched.JobRunRetention()
	ret.Pool = maint
	s := &sched.Scheduler{Pool: rolePool(t, d, "wc_worker"), Owner: "p", Jobs: []sched.Job{health, ret},
		DiskPath: "/data", MinFree: 12 << 30, Free: func(string) (uint64, error) { return 20 << 30, nil }}
	for i := 0; i < 2; i++ {
		if ran, err := s.RunDue(ctx, "maintenance"); err != nil || !ran {
			t.Fatalf("run %d: ran=%v err=%v", i, ran, err)
		}
	}
	var errs int
	rows, _ := d.Pool.Query(ctx, `SELECT name, last_error FROM wc.job WHERE last_error IS NOT NULL`)
	for rows.Next() {
		var n, e string
		_ = rows.Scan(&n, &e)
		t.Errorf("%s: %s", n, e)
		errs++
	}
	rows.Close()
	if errs > 0 {
		t.FailNow()
	}
	var free int64
	var old int
	if err := d.Pool.QueryRow(ctx, `SELECT (SELECT free_mb FROM wc.server_health_sample),
		(SELECT count(*) FROM wc.job_run WHERE started_at < now() - interval '90 days')`).Scan(&free, &old); err != nil {
		t.Fatal(err)
	}
	if free != 20<<10 || old != 0 {
		t.Fatalf("health free_mb=%d, old job_run rows=%d", free, old)
	}
}

func TestIngestRoleCanRunItsArea(t *testing.T) {
	d := testkit.New(t)
	addJob(t, d, "pull", "ingest", "5 minutes")
	s := &sched.Scheduler{Pool: rolePool(t, d, "wc_ingest"), Owner: "i", Jobs: []sched.Job{{Name: "pull",
		Run: func(context.Context, *pgxpool.Pool) (int64, error) { return 3, nil }}}}
	if ran, err := s.RunDue(context.Background(), "ingest"); err != nil || !ran {
		t.Fatalf("ran=%v err=%v", ran, err)
	}
	if msg, _, owner := jobState(t, d, "pull"); msg != nil || owner != nil {
		t.Fatalf("error %v owner %v", msg, owner)
	}
}

func TestConsumerLoopsDrainTheFeed(t *testing.T) {
	d := testkit.New(t)
	d.Exec(t, `INSERT INTO wc.feed_consumer (name, owner, kinds) VALUES ('t_sum', 'claude', '{character}');
		CREATE TABLE wc.t_seen (key text PRIMARY KEY, version bigint NOT NULL)`)
	pool := rolePool(t, d, "wc_worker")
	apply := func(ctx context.Context, tx pgx.Tx, items []feed.Item) error {
		for _, it := range items {
			if _, err := tx.Exec(ctx, `INSERT INTO wc.t_seen VALUES ($1, $2) ON CONFLICT (key) DO UPDATE SET version = excluded.version`, it.Key, it.Version); err != nil {
				return err
			}
		}
		return nil
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	s := &sched.Scheduler{Pool: pool, Owner: "p", Consumers: []sched.Consumer{{Name: "t_sum", Batch: 50, Apply: apply}}, Tick: 50 * time.Millisecond}
	done := make(chan error, 1)
	go func() { done <- s.Run(ctx) }()
	for round := 0; round < 3; round++ {
		keys := make([]string, 300)
		for i := range keys {
			keys[i] = strings.Repeat("k", 1+i%7) + string(rune('a'+i%26)) + string(rune('a'+i/26))
		}
		d.Exec(t, `SELECT wc.feed_emit('character', 'classic', $1)`, keys)
		time.Sleep(100 * time.Millisecond)
	}
	deadline := time.Now().Add(20 * time.Second)
	for {
		var left, seen int
		if err := d.Pool.QueryRow(context.Background(), `SELECT (SELECT count(*) FROM wc.feed_pending WHERE consumer = 't_sum'),
			(SELECT count(*) FROM wc.t_seen)`).Scan(&left, &seen); err != nil {
			t.Fatal(err)
		}
		if left == 0 && seen == 300 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("not drained: %d pending, %d applied", left, seen)
		}
		time.Sleep(100 * time.Millisecond)
	}
	cancel()
	if err := <-done; err != nil && !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
}

func TestBackgroundConsumerWaitsForHeadroomAndResumes(t *testing.T) {
	d := testkit.New(t)
	d.Exec(t, `INSERT INTO wc.feed_consumer(name,owner,kinds) VALUES('background_fixture','codex','{character}'); SELECT wc.feed_emit('character','classic','{one}')`)
	var free atomic.Bool
	var applied atomic.Int32
	pool := rolePool(t, d, "wc_worker")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	s := &sched.Scheduler{Pool: pool, Owner: "background-guard", DiskPath: "fixture", MinFree: 12 << 30,
		Free: func(string) (uint64, error) {
			if free.Load() {
				return 13 << 30, nil
			}
			return 11 << 30, nil
		},
		Consumers: []sched.Consumer{{Name: "background_fixture", Batch: 1, Background: true, Apply: func(context.Context, pgx.Tx, []feed.Item) error { applied.Add(1); return nil }}}}
	done := make(chan error, 1)
	go func() { done <- s.Run(ctx) }()
	time.Sleep(200 * time.Millisecond)
	if applied.Load() != 0 {
		t.Fatal("background consumer ignored disk guard")
	}
	free.Store(true)
	deadline := time.Now().Add(4 * time.Second)
	for applied.Load() == 0 && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	if applied.Load() != 1 {
		t.Fatal("background consumer did not resume", applied.Load())
	}
	cancel()
	<-done
	var pending int
	if err := d.Pool.QueryRow(context.Background(), `SELECT count(*) FROM wc.feed_pending WHERE consumer='background_fixture'`).Scan(&pending); err != nil || pending != 0 {
		t.Fatal("queue not acknowledged", pending, err)
	}
}
