package armory

import (
	"context"
	"encoding/json"
	"fmt"
	"github.com/jackc/pgx/v5"
	"testing"
	"time"
	"wowcensus.io/go-site/internal/ingest/staging"
	"wowcensus.io/go-site/internal/testkit"
	"wowcensus.io/go-site/internal/worker/census"
	"wowcensus.io/go-site/internal/worker/feed"
)

func TestArmoryOnlyProfilesReachCensusAndCacheAtomically(t *testing.T) {
	d := testkit.New(t)
	ctx := context.Background()
	at := time.Now().UTC().Add(-time.Hour)
	for i, edition := range []string{"retail", "forever"} {
		doc := map[string]any{"id": i + 1, "name": "Only", "surname": "Hero", "name_search": "Only Hero", "realm": map[string]any{"id": 2, "name": "Test Realm", "slug": "test-realm"}, "character_class": map[string]any{"id": 1, "name": "Warrior"}, "race": map[string]any{"id": 1, "name": "Human"}, "faction": map[string]any{"name": "Alliance"}, "ruleset": map[string]any{"name": "Normal"}, "level": 60, "last_login_timestamp": at.UnixMilli()}
		body, _ := json.Marshal(doc)
		r := Result{Source: edition, Region: "eu", Realm: "Test Realm", RealmSlug: "test-realm", Name: "Only", NameSlug: "only", PublicID: fmt.Sprintf("12345678901%d", i), FetchedAt: at, Status: 200, Profile: body, Job: "hourly-armory"}
		if edition == "forever" {
			r.Name = "Only Hero"
		}
		payload, _ := json.Marshal(r)
		a, e := PrepareResult(ctx, staging.Submission{ID: edition, Edition: edition, Payload: payload})
		if e != nil {
			t.Fatal(e)
		}
		for pass := 0; pass < 2; pass++ {
			if e = pgx.BeginFunc(ctx, d.Pool, func(tx pgx.Tx) error { _, e := a(ctx, tx); return e }); e != nil {
				t.Fatal(e)
			}
		}
	}
	var rows, links, cache int
	if e := d.Pool.QueryRow(ctx, `SELECT (SELECT count(*) FROM marketlens_import.characters),(SELECT count(*) FROM marketlens_import.ingest_character_identity),(SELECT count(*) FROM marketlens_import.hourly_armory_cache)`).Scan(&rows, &links, &cache); e != nil || rows != 2 || links != 2 || cache != 2 {
		t.Fatal(rows, links, cache, e)
	}
	consumer := feed.Consumer{Pool: d.Pool, Name: "census", Owner: "armory-only-test", Lease: time.Minute}
	for i := 0; i < 10; i++ {
		n, e := consumer.Process(ctx, 100, census.Apply)
		if e != nil {
			t.Fatal(e)
		}
		if n == 0 {
			break
		}
	}
	var members int
	if e := d.Pool.QueryRow(ctx, `SELECT count(*) FROM wc.census_member WHERE counted`).Scan(&members); e != nil || members != 2 {
		t.Fatal("Armory-only characters not counted", members, e)
	}
	// The profile/source/map/queue receipt transaction can also be rolled back.
	tx, e := d.Pool.Begin(ctx)
	if e != nil {
		t.Fatal(e)
	}
	defer tx.Rollback(ctx)
	if _, e = tx.Exec(ctx, `DELETE FROM marketlens_import.character_armory_profiles WHERE source_game='retail'`); e != nil {
		t.Fatal(e)
	}
	if e = tx.Rollback(ctx); e != nil {
		t.Fatal(e)
	}
	if e = d.Pool.QueryRow(ctx, `SELECT count(*) FROM marketlens_import.character_armory_profiles WHERE source_game='retail'`).Scan(&rows); e != nil || rows != 1 {
		t.Fatal(rows, e)
	}
}
