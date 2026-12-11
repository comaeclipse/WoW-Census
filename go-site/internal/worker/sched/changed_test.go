package sched_test

import (
	"context"
	"errors"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"testing"
	"wowcensus.io/go-site/internal/testkit"
	"wowcensus.io/go-site/internal/worker/sched"
)

func TestCommittedInputVersionsSkipIdleAndPreserveRacingChanges(t *testing.T) {
	d := testkit.New(t)
	ctx := context.Background()
	calls := 0
	fail := false
	race := false
	job := sched.OnlyChanged(sched.Job{Name: "census_seen_windows", Run: func(ctx context.Context, p *pgxpool.Pool) (int64, error) {
		calls++
		if fail {
			return 0, errors.New("crash before completing work")
		}
		if race {
			race = false
			_, err := p.Exec(ctx, `INSERT INTO wc.census_seen_daily VALUES('fixture',3,1)`)
			return 1, err
		}
		return 1, nil
	}})
	run := func() {
		t.Helper()
		if _, err := job.Run(ctx, d.Pool); err != nil {
			t.Fatal(err)
		}
	}
	run()
	run()
	if calls != 1 {
		t.Fatal("idle input recomputed", calls)
	}
	tx, err := d.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = tx.Exec(ctx, `INSERT INTO wc.census_seen_daily VALUES('fixture',1,1)`); err != nil {
		t.Fatal(err)
	}
	if err = tx.Rollback(ctx); err != nil && !errors.Is(err, pgx.ErrTxClosed) {
		t.Fatal(err)
	}
	run()
	if calls != 1 {
		t.Fatal("rolled-back input triggered work", calls)
	}
	d.Exec(t, `INSERT INTO wc.census_seen_daily VALUES('fixture',2,1)`)
	race = true
	run()
	run()
	run()
	if calls != 3 {
		t.Fatal("lost racing input or repeated idle work", calls)
	}
	d.Exec(t, `UPDATE wc.census_seen_daily SET n=n`)
	run()
	if calls != 3 {
		t.Fatal("unchanged update triggered work", calls)
	}
	d.Exec(t, `UPDATE wc.census_seen_daily SET n=n+1`)
	fail = true
	if _, err = job.Run(ctx, d.Pool); err == nil {
		t.Fatal("expected simulated crash")
	}
	fail = false
	run()
	run()
	if calls != 5 {
		t.Fatal("crash acknowledged unprocessed input", calls)
	}
	// Transaction ids are allocated before commit. A lower-id writer can
	// commit after a higher-id event was handled; it must still cause work.
	late, err := d.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = late.Exec(ctx, `INSERT INTO wc.census_seen_daily VALUES('fixture',9,1)`); err != nil {
		t.Fatal(err)
	}
	d.Exec(t, `INSERT INTO wc.census_seen_daily VALUES('fixture',10,1)`)
	run()
	if err = late.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	run()
	run()
	if calls != 7 {
		t.Fatal("late commit was lost behind a watermark", calls)
	}
}
