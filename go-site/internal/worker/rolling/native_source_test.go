package rolling

import (
	"context"
	"encoding/json"
	"github.com/jackc/pgx/v5"
	"testing"
	"time"
	"wowcensus.io/go-site/internal/ingest/armory"
	"wowcensus.io/go-site/internal/ingest/staging"
	"wowcensus.io/go-site/internal/testkit"
)

func TestNativeProfileHistoryUsesLoginNotFetchTime(t *testing.T) {
	db := testkit.New(t)
	ctx := context.Background()
	at := time.Now().UTC().Add(-time.Hour).Truncate(time.Second)
	store := func(login time.Time, fetched time.Time) {
		t.Helper()
		profile, _ := json.Marshal(map[string]any{"id": 1, "name": "Test", "realm": map[string]any{"id": 2, "name": "Test Realm", "slug": "test-realm"}, "level": 60, "last_login_timestamp": login.UnixMilli()})
		payload, _ := json.Marshal(armory.Result{Source: "retail", Region: "us", Realm: "Test Realm", RealmSlug: "test-realm", Name: "Test", NameSlug: "test", PublicID: "123456789012", Status: 200, FetchedAt: fetched, Profile: profile})
		apply, err := armory.PrepareResult(ctx, staging.Submission{Source: "fixture", ID: fetched.String(), Edition: "retail", Payload: payload})
		if err != nil {
			t.Fatal(err)
		}
		if err = pgx.BeginFunc(ctx, db.Pool, func(tx pgx.Tx) error { _, err := apply(ctx, tx); return err }); err != nil {
			t.Fatal(err)
		}
	}
	store(at.Add(-40*24*time.Hour), at.Add(-time.Hour))
	store(at.Add(-10*24*time.Hour), at)
	var id int64
	if err := db.Pool.QueryRow(ctx, `SELECT identity_id FROM marketlens_import.character_armory_profiles`).Scan(&id); err != nil {
		t.Fatal(err)
	}
	e := &Engine{Read: AuthoritativeEvidence, Expand: ExpandCanonical, Now: func() time.Time { return at }}
	if err := applyFixture(ctx, db, e, id); err != nil {
		t.Fatal(err)
	}
	assertCounts(t, db, "edition", "retail", Counts{0, 1, 1, 1, 1, 1, 1})
	assertCounts(t, db, "realm", "us:testrealm", Counts{0, 1, 1, 1, 1, 1, 1})
	// A login correction moves the latest-profile timestamp backwards. Retained
	// snapshots preserve the still-valid day-10 observation. Fetch time adds none.
	db.Exec(t, `UPDATE marketlens_import.character_armory_profiles SET last_login_at=$1,fetched_at=$2,realm_name='Transferred Realm'`, at.Add(-100*24*time.Hour), at.Add(time.Minute))
	if err := applyFixture(ctx, db, e, id); err != nil {
		t.Fatal(err)
	}
	assertCounts(t, db, "edition", "retail", Counts{0, 1, 1, 1, 1, 1, 1})
	// All retained activity follows the current realm, even when historical
	// snapshots still contain the previous realm or only a trimmed login field.
	assertCounts(t, db, "realm", "us:testrealm", Counts{})
	assertCounts(t, db, "realm", "us:transferredrealm", Counts{0, 1, 1, 1, 1, 1, 1})
	// Removing the actual snapshot retracts that historical contribution.
	db.Exec(t, `DELETE FROM marketlens_import.character_armory_snapshots WHERE snapshot_at=$1`, at)
	if err := applyFixture(ctx, db, e, id); err != nil {
		t.Fatal(err)
	}
	assertCounts(t, db, "edition", "retail", Counts{0, 0, 0, 1, 1, 1, 1})
	db.Exec(t, `DELETE FROM marketlens_import.character_armory_profiles`)
	if err := applyFixture(ctx, db, e, id); err != nil {
		t.Fatal(err)
	}
	assertCounts(t, db, "edition", "retail", Counts{})
}
