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

// Compare the actual authoritative reader and expiry path with a direct distinct
// query over synthetic inputs. Every profile overlaps an inspect on one day.
// Only inspections carry explicit collection provenance.
func TestIndependentWindowParityAfterQuietDays(t *testing.T) {
	db := testkit.New(t)
	ctx := context.Background()
	db.Exec(t, `INSERT INTO wc.character_identity(edition,region,armory_id)
 SELECT 'retail','us',i FROM generate_series(1,8)i;
 INSERT INTO marketlens_import.character_armory_profiles(source_game,region,public_id,character_id,name,name_slug,realm_name,realm_slug,fetched_at,last_login_at,profile_json,identity_id)
 SELECT 'retail','us',lpad(id::text,12,'0'),id,'Test'||id,'test'||id,'Realm','realm',to_timestamp(20800*86400),to_timestamp((20800-(id-1)*8)*86400),'{}',id FROM wc.character_identity;
 INSERT INTO marketlens_import.character_inspects(source_game,guid,captured_at,raw_name,name,realm,class_file,schema_version,match_status,collector,nodes_json,raw_json,game,character_key,identity_id)
 SELECT 'retail','guid'||id,(20800-(id-1)*8-d)*86400,'Test'||id,'Test'||id,'Realm','MAGE',1,'context-name','test','[]','{}','fixture','k'||id,id
 FROM wc.character_identity CROSS JOIN unnest(ARRAY[0,7,30]) d;`)
	day := 20800
	e := &Engine{Read: AuthoritativeEvidence, Expand: ExpandCanonical, Now: func() time.Time { return time.Unix(int64(day)*86400, 0) }}
	if err := applyFixture(ctx, db, e, 1, 2, 3, 4, 5, 6, 7, 8); err != nil {
		t.Fatal(err)
	}
	for _, offset := range []int{0, 1, 7, 14, 30, 60} {
		day = 20800 + offset
		for j := 0; j < 32; j++ {
			n, err := e.Expire(ctx, db.Pool, 3)
			if err != nil {
				t.Fatal(err)
			}
			if n == 0 {
				break
			}
			if j == 31 {
				t.Fatal("expiration did not drain")
			}
		}
		var want Counts
		err := db.Pool.QueryRow(ctx, `WITH raw AS (
 SELECT identity_id id, captured_at/86400 d FROM marketlens_import.character_inspects
 UNION ALL SELECT identity_id, floor(extract(epoch from last_login_at)/86400)::bigint FROM marketlens_import.character_armory_profiles)
 SELECT count(distinct id) filter(where age between 0 and 6), count(distinct id) filter(where age between 7 and 13),
 count(distinct id) filter(where age between 0 and 29), count(distinct id) filter(where age between 30 and 59),
 count(distinct id) filter(where age between 0 and 59),count(distinct id),count(distinct id) filter(where age>=30)
 FROM (select id,$1::bigint-d age from raw) a`, day).Scan(&want[0], &want[1], &want[2], &want[3], &want[4], &want[5], &want[6])
		if err != nil {
			t.Fatal(err)
		}
		for kind, key := range map[string]string{"edition": "retail", "region": "us", "realm": "us:realm", "collection": "fixture"} {
			assertCounts(t, db, kind, key, want)
		}
	}
}
