package armory

import (
	"context"
	"encoding/csv"
	"encoding/json"
	"os"
	"strings"
	"testing"
	"time"
	"wowcensus.io/go-site/internal/ingest"
	"wowcensus.io/go-site/internal/ingest/staging"
	"wowcensus.io/go-site/internal/testkit"
)

func TestArmoryColumnsMatchCapturedLive(t *testing.T) {
	d := testkit.New(t)
	raw, err := os.ReadFile("../../../../docs/go-native/live-columns-2026-12-10.csv")
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.SplitN(string(raw), "\n", 2)
	rows, err := csv.NewReader(strings.NewReader(lines[1])).ReadAll()
	if err != nil {
		t.Fatal(err)
	}
	audited := map[string]bool{"character_armory_profiles": true, "forever_armory_profiles": true, "character_armory_snapshots": true, "forever_armory_snapshots": true, "character_armory_gear": true, "armory_item_variants": true, "character_armory_profession_tiers": true, "character_armory_titles": true, "character_armory_slim": true, "forever_armory_gear": true, "forever_armory_item_variants": true, "forever_armory_talents": true, "character_armory_builds": true}
	checked := 0
	for _, r := range rows[1:] {
		if !audited[r[0]] {
			continue
		}
		var typ string
		var required bool
		err = d.Pool.QueryRow(context.Background(), `SELECT format_type(a.atttypid,a.atttypmod),a.attnotnull FROM pg_attribute a WHERE a.attrelid=to_regclass('marketlens_import.'||$1) AND a.attname=$2 AND NOT a.attisdropped`, r[0], r[2]).Scan(&typ, &required)
		if err != nil || typ != r[3] || required != (r[4] == "t") {
			t.Fatalf("%s.%s live=(%s,%s) native=(%s,%v): %v", r[0], r[2], r[3], r[4], typ, required, err)
		}
		checked++
	}
	if checked < 100 {
		t.Fatal("incomplete schema audit", checked)
	}
}
func TestTypedSnapshotsAndGlobalDocumentDedup(t *testing.T) {
	d := testkit.New(t)
	ctx := context.Background()
	spool, err := staging.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	w := ingest.Worker{Pool: d.Pool, Spool: spool, Adapters: map[string]ingest.Prepare{ResponseKind: PrepareResult}}
	at := time.Date(2026, 12, 10, 22, 0, 0, 0, time.UTC)
	equipment := json.RawMessage(`{"equipped_items":[{"item":{"id":123},"name":"Item","slot":{"type":"HEAD","name":"Head"},"quality":{"type":"RARE"},"stats":[{"display":{"display_string":"+1 Stamina"}}]}]}`)
	professions := json.RawMessage(`{"primaries":[{"profession":{"name":"Alchemy"},"tiers":[{"tier":{"name":"Alchemy"},"skill_points":1,"max_skill_points":300,"known_recipes":[]}]}]}`)
	results := []Result{{Source: "retail", Region: "eu", Realm: "Test Realm", RealmSlug: "test-realm", Name: "Test", NameSlug: "test", PublicID: "123456789012", FetchedAt: at, Status: 200, Profile: json.RawMessage(`{"id":1,"name":"Test","realm":{"id":2,"name":"Test Realm","slug":"test-realm"},"level":70,"last_login_timestamp":1797000000000}`)}, {Source: "forever", Region: "eu", Name: "Test Hero", Slug: "test-hero", FetchedAt: at, Status: 200, Profile: json.RawMessage(`{"id":2,"name":"Test","surname":"Hero","name_search":"Test Hero","level":60,"last_login_timestamp":1797000000000}`)}}
	for i, r := range results {
		r.Endpoints = map[string]json.RawMessage{"equipment": equipment, "professions": professions}
		payload, _ := json.Marshal(r)
		in := staging.Submission{Source: "typed-test", ID: r.Source, Edition: r.Source, Kind: ResponseKind, Payload: payload}
		key, err := spool.Put(in)
		if err != nil {
			t.Fatal(err)
		}
		if err = w.Process(ctx, key); err != nil {
			t.Fatal(i, err)
		}
	}
	var blobs, refs, standardGear, foreverGear, tiers int64
	if err = d.Pool.QueryRow(ctx, `SELECT (SELECT count(*) FROM marketlens_import.ingest_armory_documents),(SELECT count(*) FROM marketlens_import.ingest_armory_document_refs),(SELECT count(*) FROM marketlens_import.character_armory_gear),(SELECT count(*) FROM marketlens_import.forever_armory_gear),(SELECT count(*) FROM marketlens_import.character_armory_profession_tiers)`).Scan(&blobs, &refs, &standardGear, &foreverGear, &tiers); err != nil || blobs != 4 || refs != 6 || standardGear != 1 || foreverGear != 1 || tiers != 1 {
		t.Fatal(blobs, refs, standardGear, foreverGear, tiers, err)
	}
	var profile []byte
	var equip, prof, appearance []byte
	err = d.Pool.QueryRow(ctx, `SELECT profile_json,equipment_json,professions_json,appearance_json FROM marketlens_import.character_armory_snapshots`).Scan(&profile, &equip, &prof, &appearance)
	if err != nil || string(profile) != `{"last_login_timestamp": 1797000000000}` || len(equip) > 0 || len(prof) > 0 || len(appearance) > 0 {
		t.Fatal(string(profile), string(equip), string(prof), err)
	}

	var retained int64
	if err = d.Pool.QueryRow(ctx, `SELECT count(*) FROM marketlens_import.character_armory_profiles WHERE profile_json IS NOT NULL`).Scan(&retained); err != nil || retained != 0 {
		t.Fatal("full profile retained", retained, err)
	}
}
