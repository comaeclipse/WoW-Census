package armory

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"wowcensus.io/go-site/internal/ingest"
	"wowcensus.io/go-site/internal/ingest/staging"
	"wowcensus.io/go-site/internal/testkit"
	"wowcensus.io/go-site/internal/worker/identity"
)

func submission(t *testing.T, id string, at time.Time, level int) staging.Submission {
	t.Helper()
	p, err := json.Marshal(map[string]any{"id": 72, "name": "Éowyn", "level": level, "realm": map[string]any{"id": 4, "name": "Test Realm", "slug": "test-realm"}, "guild": map[string]any{"name": "Guild One"}})
	if err != nil {
		t.Fatal(err)
	}
	b, err := json.Marshal([]Record{{Source: "retail", PublicID: "123456789012", Region: "eu", Realm: "Test Realm", RealmSlug: "test-realm", Name: "Éowyn", NameSlug: "éowyn", FetchedAt: at, Profile: p}})
	if err != nil {
		t.Fatal(err)
	}
	return staging.Submission{Source: "armory", ID: id, Edition: "retail", Kind: Kind, Payload: b}
}

func TestProfilesChangedUnchangedAndOutOfOrder(t *testing.T) {
	d := testkit.New(t)
	d.Exec(t, `INSERT INTO wc.feed_consumer(name,owner,kinds) VALUES('profile-test','grok','{character,armory_profile}');
	 DELETE FROM wc.feed_consumer WHERE name <> 'profile-test';`)
	s, err := staging.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	calls := 0
	resolve := func(_ context.Context, _ pgx.Tx, in []identity.Character) ([]int64, error) {
		calls++
		want := []identity.Character{{Edition: "retail", Region: "eu", Realm: "Test Realm", Name: "Éowyn", ArmoryID: 72}}
		if !reflect.DeepEqual(in, want) {
			t.Fatalf("identity input=%+v", in)
		}
		return []int64{9001}, nil
	}
	w := &ingest.Worker{Pool: d.Pool, Spool: s, Adapters: map[string]ingest.Prepare{Kind: func(ctx context.Context, in staging.Submission) (ingest.Apply, error) {
		return prepare(ctx, in, resolve)
	}}}
	at := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	for _, in := range []staging.Submission{
		submission(t, "first", at, 60),
		submission(t, "unchanged", at.Add(2*time.Hour), 60),
		submission(t, "stale", at.Add(time.Hour), 59),
		submission(t, "changed", at.Add(3*time.Hour), 61),
	} {
		if _, err = s.Put(in); err != nil {
			t.Fatal(err)
		}
		if err = w.Process(context.Background(), in.Key()); err != nil {
			t.Fatal(err)
		}
	}
	if calls != 3 {
		t.Fatalf("resolve calls=%d", calls)
	}
	var level int
	var checked, fetched time.Time
	if err = d.Pool.QueryRow(context.Background(), `SELECT level,checked_at,fetched_at FROM marketlens_import.character_armory_profiles`).Scan(&level, &checked, &fetched); err != nil {
		t.Fatal(err)
	}
	if level != 61 || !checked.Equal(at.Add(3*time.Hour)) || !fetched.Equal(checked) {
		t.Fatalf("level=%d checked=%v fetched=%v", level, checked, fetched)
	}
	var events, receipts int
	if err = d.Pool.QueryRow(context.Background(), `SELECT count(*) FROM wc.feed_pending WHERE edition='retail' AND key='9001' AND version=2`).Scan(&events); err != nil {
		t.Fatal(err)
	}
	if events != 2 {
		t.Fatalf("expected two kinds at version 2, got %d", events)
	}
	if err = d.Pool.QueryRow(context.Background(), `SELECT count(*) FROM marketlens_import.ingest_receipts`).Scan(&receipts); err != nil {
		t.Fatal(err)
	}
	if receipts != 4 {
		t.Fatalf("receipts=%d", receipts)
	}
}

func TestIdentityFailureRetainsSubmission(t *testing.T) {
	d := testkit.New(t)
	s, err := staging.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	in := submission(t, "not-ready", time.Now().UTC(), 60)
	if _, err = s.Put(in); err != nil {
		t.Fatal(err)
	}
	identityFailure := errors.New("identity resolution failed")
	w := &ingest.Worker{Pool: d.Pool, Spool: s, Adapters: map[string]ingest.Prepare{Kind: func(ctx context.Context, in staging.Submission) (ingest.Apply, error) {
		return prepare(ctx, in, func(context.Context, pgx.Tx, []identity.Character) ([]int64, error) { return nil, identityFailure })
	}}}
	if err = w.Process(context.Background(), in.Key()); !errors.Is(err, identityFailure) {
		t.Fatalf("want identity failure: %v", err)
	}
	if _, err = s.Read(in.Key()); err != nil {
		t.Fatal("submission lost", err)
	}
	for _, table := range []string{"character_armory_profiles", "ingest_receipts", "ingest_acknowledgements"} {
		var n int
		if err = d.Pool.QueryRow(context.Background(), "SELECT count(*) FROM marketlens_import."+table).Scan(&n); err != nil {
			t.Fatal(err)
		}
		if n != 0 {
			t.Fatalf("%s rows=%d", table, n)
		}
	}
}

func TestPrepareRejectsUnsupportedEndpointData(t *testing.T) {
	in := submission(t, "invalid", time.Now().UTC(), 60)
	in.Payload = []byte(`[{"endpoints":{"equipment":{}}}]`)
	if _, err := Prepare(context.Background(), in); err == nil {
		t.Fatal("silently accepted unimplemented endpoint data")
	}
}
