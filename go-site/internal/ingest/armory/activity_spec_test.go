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
	"wowcensus.io/go-site/internal/worker/feed"
	"wowcensus.io/go-site/internal/worker/identity"
)

func TestMovedProfileThenDeleteEmitsEveryPreviousIdentity(t *testing.T) {
	d := testkit.New(t)
	ctx := context.Background()
	d.Exec(t, `DELETE FROM wc.feed_consumer;INSERT INTO wc.feed_consumer(name,owner,kinds) VALUES('identity-test','grok','{character,armory_profile,inspect,profession}')`)
	id := int64(9001)
	resolve := func(context.Context, pgx.Tx, []identity.Character) ([]int64, error) { return []int64{id}, nil }
	at := time.Now().UTC().Add(-time.Hour)
	apply := func(in staging.Submission) {
		t.Helper()
		a, e := prepare(ctx, in, resolve)
		if e != nil {
			t.Fatal(e)
		}
		e = pgx.BeginFunc(ctx, d.Pool, func(tx pgx.Tx) error { _, e := a(ctx, tx); return e })
		if e != nil {
			t.Fatal(e)
		}
	}
	apply(submission(t, "a", at, 60))
	d.Exec(t, `DELETE FROM wc.feed_pending`)
	id = 9002
	apply(submission(t, "b", at.Add(time.Minute), 61))
	var old int
	if e := d.Pool.QueryRow(ctx, `SELECT count(*) FROM wc.feed_pending WHERE key='9001'`).Scan(&old); e != nil || old != 4 {
		t.Fatal("move omitted previous owner", old, e)
	}
	d.Exec(t, `DELETE FROM marketlens_import.character_armory_profiles`)
	var n int
	if e := d.Pool.QueryRow(ctx, `SELECT count(*) FROM wc.feed_pending WHERE key IN('9001','9002')`).Scan(&n); e != nil || n != 8 {
		t.Fatal("move/delete did not invalidate both", n, e)
	}
}
func TestNativeSpecializationBuildFillsCountsAndPreservesMissingEndpoint(t *testing.T) {
	d := testkit.New(t)
	ctx := context.Background()
	at := time.Now().UTC().Add(-time.Hour).Truncate(time.Second)
	r := Result{Source: "retail", Region: "eu", Realm: "Test Realm", RealmSlug: "test-realm", Name: "Test", NameSlug: "test", PublicID: "123456789012", Status: 200, FetchedAt: at,
		Profile:   json.RawMessage(fmt.Sprintf(`{"id":1,"name":"Test","realm":{"id":2,"name":"Test Realm","slug":"test-realm"},"level":70,"last_login_timestamp":%d}`, at.UnixMilli())),
		Endpoints: map[string]json.RawMessage{"specializations": json.RawMessage(`{"active_specialization":{"id":103,"name":"Feral"},"specializations":[{"specialization":{"id":103},"loadouts":[{"is_active":true,"selected_class_talents":[{"id":1,"rank":1,"default_points":0,"tooltip":{"talent":{"id":2,"name":"Talent"},"spell_tooltip":{"spell":{"id":3,"name":"Spell"},"description":"Test"}}}]}]}]}`)}}
	apply := func() {
		t.Helper()
		payload, _ := json.Marshal(r)
		a, e := PrepareResult(ctx, staging.Submission{ID: "spec", Edition: "retail", Payload: payload})
		if e != nil {
			t.Fatal(e)
		}
		if e = pgx.BeginFunc(ctx, d.Pool, func(tx pgx.Tx) error { _, e := a(ctx, tx); return e }); e != nil {
			t.Fatal(e)
		}
	}
	apply()
	var id int64
	var spec, builds int
	if e := d.Pool.QueryRow(ctx, `SELECT identity_id,active_spec_id,(SELECT count(*) FROM marketlens_import.character_armory_builds WHERE 0=ANY(trees)) FROM marketlens_import.character_armory_profiles`).Scan(&id, &spec, &builds); e != nil || spec != 103 || builds != 1 {
		t.Fatal(id, spec, builds, e)
	}
	consumer := feed.Consumer{Pool: d.Pool, Name: "armory_spec", Owner: "native-test", Lease: time.Minute}
	// Drive the actual consumer SQL on native-written rows.
	applyCounts := func() {
		t.Helper()
		n, e := consumer.Process(ctx, 100, func(ctx context.Context, tx pgx.Tx, items []feed.Item) error {
			_, e := tx.Exec(ctx, `SELECT wc.armory_spec_apply('retail',$1::bigint[])`, []int64{id})
			return e
		})
		if e != nil || n == 0 {
			t.Fatal(n, e)
		}
	}
	applyCounts()
	var chars, withSpec, talents int
	if e := d.Pool.QueryRow(ctx, `SELECT characters,with_spec,with_talents FROM wc.armory_spec_totals WHERE edition='retail'`).Scan(&chars, &withSpec, &talents); e != nil || chars != 1 || withSpec != 1 || talents != 1 {
		t.Fatal(chars, withSpec, talents, e)
	}
	r.FetchedAt = at.Add(time.Minute)
	r.Endpoints = nil
	// Changed profile without a specialization field must not clear the endpoint-derived id.
	r.Profile = json.RawMessage(fmt.Sprintf(`{"id":1,"name":"Test","realm":{"id":2,"name":"Test Realm","slug":"test-realm"},"level":71,"last_login_timestamp":%d}`, at.UnixMilli()))
	apply()
	if e := d.Pool.QueryRow(ctx, `SELECT active_spec_id FROM marketlens_import.character_armory_profiles`).Scan(&spec); e != nil || spec != 103 {
		t.Fatal("lost endpoint spec", spec, e)
	}
	applyCounts()
	d.Exec(t, `DELETE FROM marketlens_import.character_armory_profiles`)
	applyCounts()
	if e := d.Pool.QueryRow(ctx, `SELECT characters,with_spec,with_talents FROM wc.armory_spec_totals WHERE edition='retail'`).Scan(&chars, &withSpec, &talents); e != nil || chars != 0 || withSpec != 0 || talents != 0 {
		t.Fatal("delete retained contribution", chars, withSpec, talents, e)
	}
}
