package source_test

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"
	"time"
	"wowcensus.io/go-site/internal/ingest"
	"wowcensus.io/go-site/internal/ingest/armory"
	"wowcensus.io/go-site/internal/ingest/classicplus"
	"wowcensus.io/go-site/internal/ingest/companion"
	"wowcensus.io/go-site/internal/ingest/discovery"
	"wowcensus.io/go-site/internal/ingest/foreverpulse"
	"wowcensus.io/go-site/internal/ingest/inspects"
	"wowcensus.io/go-site/internal/ingest/staging"
	"wowcensus.io/go-site/internal/ingest/tw"
	"wowcensus.io/go-site/internal/testkit"
	"wowcensus.io/go-site/internal/worker/rolling"
)

func encoded(v any) []byte { b, _ := json.Marshal(v); return b }
func single(p ingest.Prepare) ingest.PreparePlan {
	return func(ctx context.Context, in staging.Submission) ([]ingest.Apply, error) {
		a, e := p(ctx, in)
		return []ingest.Apply{a}, e
	}
}
func TestEveryIdentitySourceRecordsActivityInItsWriteTransaction(t *testing.T) {
	d := testkit.New(t)
	ctx := context.Background()
	at := time.Now().UTC().Add(-time.Hour).Truncate(time.Second)
	stamp := at.Unix()
	profile := encoded(map[string]any{"id": 1, "name": "Test", "surname": "Hero", "name_search": "Test Hero", "realm": map[string]any{"id": 2, "name": "Test Realm", "slug": "test-realm"}, "level": 60, "last_login_timestamp": stamp * 1000})
	raw := []byte("reviewed-original")
	summary := encoded(map[string]any{"source_sha256": staging.Hash(raw), "scope": map[string]any{"realm_id": 6798, "realm_name": "CAMWOW US1 Realm 2 PvP", "faction": "Alliance", "region": "1", "environment": "live"}, "who_rows": 1, "who_batches": 1})
	who := foreverpulse.WhoCapture{Raw: raw, Summary: summary, CSV: fmt.Sprintf("scope_id,batch_id,name,class,race,level,guild,player_zone,batch_start_utc,batch_end_utc,batch_close_reason\n6798-PVP-Alliance,11111111-1111-1111-1111-111111111111,Other Hero,Warrior,Human,30,,Zone,%s,%s,complete\n", at.Format(time.RFC3339), at.Format(time.RFC3339))}
	type fixture struct {
		name, edition, region, table string
		prepare                      ingest.PreparePlan
		payload                      []byte
		active                       bool
	}
	cases := []fixture{
		{"profile", "retail", "eu", "character_armory_profiles", single(armory.Prepare), encoded([]armory.Record{{Source: "retail", Region: "eu", Realm: "Test Realm", RealmSlug: "test-realm", Name: "Test", NameSlug: "test", PublicID: "123456789012", FetchedAt: at, Profile: profile}}), true},
		{"retail-snapshot", "retail", "eu", "character_armory_snapshots", single(armory.PrepareResult), encoded(armory.Result{Source: "retail", Region: "eu", Realm: "Test Realm", RealmSlug: "test-realm", Name: "Test", NameSlug: "test", PublicID: "123456789012", Status: 200, FetchedAt: at, Profile: profile}), true},
		{"forever-profile-snapshot", "forever", "eu", "forever_armory_snapshots", single(armory.PrepareResult), encoded(armory.Result{Source: "forever", Region: "eu", Name: "Test Hero", Slug: "test-hero", Status: 200, FetchedAt: at, Profile: profile}), true},
		{"inspect", "retail", "eu", "character_inspects", inspects.Prepare, []byte(fmt.Sprintf(`{"source":"retail","records":[{"guid":"Player-1-ABC","name":"Test","realm":"Test Realm","observerRegion":"eu","class":"DRUID","race":"Tauren","level":20,"time":%d,"schemaVersion":2,"spec":103,"list":[{"node":1,"spell":2,"name":"Talent","rank":1,"max":5}]}]}`, stamp)), true},
		{"classicplus", "forever", "us", "external_classicplus_characters", classicplus.Prepare, []byte(fmt.Sprintf(`ClassicPlus_Database={Info={LogVer="2.13.0",DataFormat="0.8",SavedAt=%d,LoginServer="US",ClientLocale="enUS"},Packed={format=1,realms={["1_Realm"]={Alliance={Human={Warrior={"Test Hero,n20,sGuild,s%s,n4,n2,sHero;"}}}}}},Realms={["1_Realm"]={id=1,name="Realm",region="1/us",ruleset="PvP"}}}`, stamp, at.Format("2006-01-02"))), true},
		{"taiwan", "forever", "tw", "external_tw_characters", tw.Prepare, []byte(fmt.Sprintf("slug,name,level,race,class,faction,guild,itemLevel,honorableKills,first_seen,last_seen\nhero-one,Hero One,30,Human,Warrior,Alliance,,20,4,%s,%s\n", at.Add(-time.Hour).Format(time.RFC3339), at.Format(time.RFC3339))), true},
		{"verified", "forever", "us", "external_verified_characters", foreverpulse.PrepareVerified, []byte(fmt.Sprintf(`{"name":"Test Hero","region":"US","ruleset":"PvP","faction":"Alliance","race":"Human","class":"Warrior","level":30,"guild":null,"guild_id":null,"blizzard_character_id":1,"last_login_utc":%d,"realm_id_observed":6798,"forever_pulse_id":"11111111-1111-1111-1111-111111111111","verified_at_utc":%d}`, stamp-60, stamp)), true},
		{"who", "forever", "us", "external_who_sightings", foreverpulse.PrepareWho, encoded(who), true},
		{"blizzard-leaderboard", "mop-classic", "eu", "ingest_character_listings", discovery.Prepare, encoded(discovery.Capture{Source: "mop-classic", Provider: "blizzard", At: at, Rows: []discovery.Character{{Region: "eu", Realm: "Test Realm", RealmSlug: "test-realm", Name: "Hero", CharacterID: 2, Feed: "PvP", Evidence: "board"}}}), false},
		{"raiderio", "retail", "eu", "ingest_character_listings", discovery.Prepare, encoded(discovery.Capture{Source: "retail", Provider: "raiderio", Season: "season", At: at, Rows: []discovery.Character{{Region: "eu", Realm: "Test Realm", RealmSlug: "test-realm", Name: "Hero", RaiderIOID: 2}}}), false},
		{"guild-login", "mop-classic", "eu", "ingest_guild_member_observations", discovery.Prepare, encoded(discovery.Capture{Source: "mop-classic", Provider: "blizzard", At: at, Guild: &discovery.Guild{Region: "eu", Realm: "Test Realm", Slug: "guild", Name: "Guild", Faction: "Alliance", Status: 200, Members: encoded([]any{map[string]any{"character": map[string]any{"id": 2, "name": "Hero", "realm": map[string]any{"name": "Test Realm"}, "last_login_timestamp": stamp * 1000}}})}}), true},
		{"forever-guild-listed", "forever", "eu", "ingest_guild_member_observations", discovery.Prepare, encoded(discovery.Capture{Source: "forever", Provider: "blizzard", At: at, Guild: &discovery.Guild{Region: "eu", Slug: "guild", Name: "Guild", Faction: "Alliance", Ruleset: "Normal", Status: 200, Members: encoded([]any{map[string]any{"character": map[string]any{"id": 2, "name_search": "Test Hero"}}})}}), false},
		{"seller-history", "retail", "eu", "ingest_seller_observations", companion.Prepare, []byte(fmt.Sprintf(`WoWCensusDB={realms={["eu:retail:Test Realm-Alliance"]={identity={region="eu",game="retail",regionID=3,realmName="Test Realm",faction="Alliance"},sellers={["Hero-Test Realm"]={fs=%d,ls=%d,h={{%d,1}}}}}}}`, stamp-100, stamp, stamp-50)), true},
	}
	for _, f := range cases {
		t.Run(f.name, func(t *testing.T) {
			in := staging.Submission{Source: "activity-test", ID: f.name, Edition: f.edition, Region: f.region, Filename: "fixture", UploadedAt: at, Payload: f.payload}
			plan, e := f.prepare(ctx, in)
			if e != nil {
				t.Fatal(e)
			}
			tx, e := d.Pool.Begin(ctx)
			if e != nil {
				t.Fatal(e)
			}
			defer tx.Rollback(ctx)
			if _, e = tx.Exec(ctx, `SET LOCAL ROLE wc_ingest`); e != nil {
				t.Fatal(e)
			}
			for i, a := range plan {
				if _, e = a(ctx, tx); e != nil {
					t.Fatalf("chunk %d: %v", i, e)
				}
			}
			if _, e = tx.Exec(ctx, `RESET ROLE`); e != nil {
				t.Fatal(e)
			}
			var source, tracked, days int
			if e = tx.QueryRow(ctx, `SELECT (SELECT count(*) FROM marketlens_import.`+f.table+`),(SELECT count(*) FROM wc.activity_identity),(SELECT count(*) FROM wc.activity_day)`).Scan(&source, &tracked, &days); e != nil {
				t.Fatal(e)
			}
			if source == 0 || tracked == 0 || (f.active && days == 0) || (!f.active && days != 0) {
				t.Fatal(source, tracked, days)
			}
			// The replacement must recover these same activity facts directly from
			// authoritative sources, under its actual read role, without trusting
			// the old activity_day cache. Listings alone must contribute no play.
			rows, err := tx.Query(ctx, `SELECT edition,id FROM wc.character_identity WHERE merged_into IS NULL`)
			if err != nil {
				t.Fatal(err)
			}
			var keys []rolling.Key
			for rows.Next() {
				var k rolling.Key
				if err = rows.Scan(&k.Edition, &k.Identity); err != nil {
					rows.Close()
					t.Fatal(err)
				}
				keys = append(keys, k)
			}
			rows.Close()
			if err = rows.Err(); err != nil {
				t.Fatal(err)
			}
			if _, err = tx.Exec(ctx, `SET LOCAL ROLE wc_worker`); err != nil {
				t.Fatal(err)
			}
			facts, err := rolling.AuthoritativeEvidence(ctx, tx, keys, rolling.Day(at))
			if err != nil {
				t.Fatal("authoritative rolling evidence", err)
			}
			if _, err = tx.Exec(ctx, `RESET ROLE`); err != nil {
				t.Fatal(err)
			}
			observed := map[int]bool{}
			for _, entries := range facts {
				for _, e := range entries {
					if e.Scope.Kind == "edition" {
						observed[e.First] = true
						for _, d := range e.Days {
							observed[d] = true
						}
					}
				}
			}
			if (len(observed) > 0) != f.active {
				t.Fatalf("rolling source coverage: %s active=%t, days=%v", f.name, f.active, observed)
			}
			if f.active {
				wantMin, wantMax := stamp, stamp
				switch f.name {
				case "classicplus":
					day, _ := time.Parse("2006-01-02", at.Format("2006-01-02"))
					wantMin, wantMax = day.Unix(), day.Unix()
				case "taiwan":
					wantMin = stamp - 3600
				case "verified":
					wantMin, wantMax = stamp-60, stamp-60
				case "seller-history":
					wantMin = stamp - 100
				}
				var low, high int64
				if e = tx.QueryRow(ctx, `SELECT min(min_stamp),max(max_stamp) FROM wc.activity_day`).Scan(&low, &high); e != nil || low != wantMin || high != wantMax {
					t.Fatal("incorrect evidence stamps", low, high, wantMin, wantMax, e)
				}
			}
			var outside int
			if e = d.Pool.QueryRow(ctx, `SELECT count(*) FROM wc.activity_identity`).Scan(&outside); e != nil || outside != 0 {
				t.Fatal("activity escaped transaction", outside, e)
			}
			if e = tx.Rollback(ctx); e != nil {
				t.Fatal(e)
			}
			if e = d.Pool.QueryRow(ctx, `SELECT (SELECT count(*) FROM marketlens_import.`+f.table+`)+(SELECT count(*) FROM wc.activity_identity)+(SELECT count(*) FROM wc.activity_day)`).Scan(&outside); e != nil || outside != 0 {
				t.Fatal("rollback leaked source/activity", outside, e)
			}
		})
	}
}
