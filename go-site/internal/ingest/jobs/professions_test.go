package jobs

import (
	"context"
	"testing"
	"time"
	"wowcensus.io/go-site/internal/ingest"
	"wowcensus.io/go-site/internal/ingest/armory"
	"wowcensus.io/go-site/internal/ingest/staging"
	"wowcensus.io/go-site/internal/testkit"
)

func TestProfessionRotationHashAndIdentityGuard(t *testing.T) {
	d := testkit.New(t)
	ctx := context.Background()
	spool, err := staging.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	w := &ingest.Worker{Pool: d.Pool, Spool: spool, Adapters: map[string]ingest.Prepare{armory.ResponseKind: armory.PrepareResult}}
	at := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
	api := &fixtureAPI{}
	r := Runner{Worker: w, API: api, Now: func() time.Time { return at }, Guard: func(context.Context) error { return nil }}
	if err = r.RefreshCandidates(ctx, []Candidate{{Source: "forever", Region: "eu", Name: "Test Hero"}}, "hourly-armory"); err != nil {
		t.Fatal(err)
	}
	d.Exec(t, `INSERT INTO wc.feed_consumer(name,owner,kinds) VALUES('prof-test','grok','{profession,armory_profile,character}')`)
	at = at.Add(time.Hour)
	if err = r.Professions(ctx, 1); err != nil {
		t.Fatal(err)
	}
	var snapshots, version int64
	if err = d.Pool.QueryRow(ctx, `SELECT count(*),(SELECT coalesce(sum(version),0) FROM wc.feed_pending) FROM marketlens_import.forever_armory_snapshots`).Scan(&snapshots, &version); err != nil {
		t.Fatal(err)
	}
	if snapshots != 2 {
		t.Fatalf("snapshots=%d", snapshots)
	}
	var sampled time.Time
	var status int
	if err = d.Pool.QueryRow(ctx, `SELECT last_sample_at,last_status FROM marketlens_import.ingest_profession_queue`).Scan(&sampled, &status); err != nil || !sampled.Equal(at) || status != 200 {
		t.Fatal(sampled, status, err)
	}
	at = at.Add(24 * time.Hour)
	d.Exec(t, `UPDATE marketlens_import.ingest_profession_queue SET due_at='-infinity'`)
	if err = r.Professions(ctx, 1); err != nil {
		t.Fatal(err)
	}
	var again, versions int64
	if err = d.Pool.QueryRow(ctx, `SELECT count(*),(SELECT coalesce(sum(version),0) FROM wc.feed_pending) FROM marketlens_import.forever_armory_snapshots`).Scan(&again, &versions); err != nil || again != snapshots || versions != version {
		t.Fatal(again, versions, err)
	}
	// A reassigned name must never attach profession observations to the old id.
	result, err := r.FetchArmory(ctx, Candidate{Source: "forever", Region: "eu", Name: "Test Hero", CharacterID: 999}, "professions", 0)
	if err != nil || result.Status != 409 {
		t.Fatal(result.Status, err)
	}
}
