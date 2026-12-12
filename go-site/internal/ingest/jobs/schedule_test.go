package jobs

import (
	"context"
	"github.com/jackc/pgx/v5/pgxpool"
	"testing"
	"time"
	"wowcensus.io/go-site/internal/ingest"
	"wowcensus.io/go-site/internal/ingest/armory"
	"wowcensus.io/go-site/internal/ingest/companion"
	"wowcensus.io/go-site/internal/ingest/staging"
	"wowcensus.io/go-site/internal/testkit"
	"wowcensus.io/go-site/internal/worker/sched"
)

func TestDisabledJobsAndIngestRoleScheduler(t *testing.T) {
	d := testkit.New(t)
	ctx := context.Background()
	cfg, err := pgxpool.ParseConfig(d.URL)
	if err != nil {
		t.Fatal(err)
	}
	cfg.ConnConfig.User = "wc_ingest"
	cfg.MaxConns = 4
	cfg.MinConns = 0
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	spool, err := staging.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	w := &ingest.Worker{Pool: pool, Spool: spool, Adapters: map[string]ingest.Prepare{armory.ResponseKind: armory.PrepareResult}, Plans: map[string]ingest.PreparePlan{companion.Kind: companion.Prepare}}
	calls := 0
	api := &fixtureAPI{}
	config := Schedule{Worker: w, StoragePath: spool.Root, Limit: 2, Regions: []string{"eu"}, Guard: func(context.Context) error { return nil }, Blizzard: func() (API, error) { calls++; return api, nil }}
	scheduler := sched.Scheduler{Pool: pool, Areas: []string{"ingest"}, Jobs: config.Jobs(), DiskPath: spool.Root, MinFree: 12 << 30, Free: func(string) (uint64, error) { return 20 << 30, nil }}
	if ran, err := scheduler.RunDue(ctx, "ingest"); err != nil || ran || calls != 0 {
		t.Fatal(ran, calls, err)
	}
	var disabled int
	if err = d.Pool.QueryRow(ctx, `SELECT count(*) FROM wc.job WHERE owner='codex' AND area IN ('ingest','fetch','transport') AND NOT enabled`).Scan(&disabled); err != nil || disabled != 12 {
		t.Fatal(disabled, err)
	}
	payload := []byte(`WoWCensusDB={realms={["eu:retail:Test Realm-Alliance"]={identity={region="eu",regionID=3,game="retail",realmName="Test Realm",faction="Alliance"},population={samples={{t=1794000000,observed=0,total=0}}}}}}`)
	in := staging.Submission{Source: "fixture", ID: "scheduled", Edition: "retail", Kind: companion.Kind, Payload: payload}
	if _, err = spool.Put(in); err != nil {
		t.Fatal(err)
	}
	d.Exec(t, `UPDATE wc.job SET enabled=true WHERE name='ingest_submissions'`)
	if ran, err := scheduler.RunDue(ctx, "ingest"); err != nil || !ran || calls != 0 {
		t.Fatal(ran, calls, err)
	}
	var rows int64
	var ok bool
	if err = d.Pool.QueryRow(ctx, `SELECT rows_in,ok FROM wc.job_run WHERE job='ingest_submissions' ORDER BY started_at DESC LIMIT 1`).Scan(&rows, &ok); err != nil || rows <= 0 || !ok {
		t.Fatal(rows, ok, err)
	}
	d.Exec(t, `UPDATE wc.job SET enabled=false WHERE name='ingest_submissions';UPDATE wc.job SET enabled=true WHERE name='hourly_armory';INSERT INTO marketlens_import.hourly_armory_queue(source,region,realm,name,realm_key,name_key) VALUES('retail','eu','Test Realm','Test','test realm','test')`)
	if ran, err := scheduler.RunDue(ctx, "fetch"); err != nil || !ran || calls != 1 || api.calls != 4 {
		t.Fatal(ran, calls, api.calls, err)
	}
	if err = d.Pool.QueryRow(ctx, `SELECT rows_in,ok FROM wc.job_run WHERE job='hourly_armory' ORDER BY started_at DESC LIMIT 1`).Scan(&rows, &ok); err != nil || rows <= 0 || !ok {
		t.Fatal(rows, ok, err)
	}
	var next time.Time
	if err = d.Pool.QueryRow(ctx, `SELECT next_run FROM wc.job WHERE name='hourly_armory' AND lease_owner IS NULL AND lease_until IS NULL`).Scan(&next); err != nil || !next.After(time.Now()) {
		t.Fatal(next, err)
	}
}
