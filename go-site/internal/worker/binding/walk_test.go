package binding

import (
	"context"
	"errors"
	"testing"
	"wowcensus.io/go-site/internal/testkit"
	"wowcensus.io/go-site/internal/worker/sched"
)

func TestBackfill(t *testing.T) {
	db := testkit.New(t)
	ctx := context.Background()
	var version string
	if err := db.Pool.QueryRow(ctx, "show server_version").Scan(&version); err != nil {
		t.Fatal(err)
	}
	t.Log(version)
	db.Exec(t, `INSERT INTO wc.character_identity(edition,region) VALUES ('retail','us'),('retail','us');
 INSERT INTO marketlens_import.census_collection_realms(game,source_game,realm_name,region) VALUES('current','retail','Realm','us');
 INSERT INTO wc.collection_alias VALUES('g','intermediate'),('intermediate','current');
 INSERT INTO marketlens_import.characters(game,source_game,character_key,name,full_name,realm,class_file,first_seen,last_seen)
 VALUES('g','retail','key','Test','Test','Realm','MAGE',1,100);
 INSERT INTO wc.legacy_identity VALUES('retail','g','key',1);
 INSERT INTO marketlens_import.ingest_character_identity(game,source_game,character_key,identity_id) VALUES('g','retail','key',2);
 INSERT INTO marketlens_import.character_inspects(source_game,guid,captured_at,raw_name,name,realm,class_file,schema_version,match_status,collector,nodes_json,raw_json,game,character_key)
 SELECT 'retail','x',i,'Test','Test','Realm','MAGE',1,'context-name','test','[]','{}','g','key' FROM unnest(ARRAY[2,10,101]) i;
 DELETE FROM wc.binding_review;
 INSERT INTO wc.census_collection_cursor(edition,game) VALUES('retail','g')`)
	if _, err := Step(ctx, db.Pool, 1, true); !errors.Is(err, sched.ErrDeferred) {
		t.Fatal(err)
	}
	db.Exec(t, "DELETE FROM wc.census_collection_cursor")
	step := func() Result {
		t.Helper()
		r, e := Step(ctx, db.Pool, 1, true)
		if e != nil {
			t.Fatal(e)
		}
		return r
	}
	if r := step(); r.Bound != 1 {
		t.Fatal(r)
	}
	db.Exec(t, `INSERT INTO wc.identity_event(entity,id,kind) VALUES('character',2,'name_moved')`)
	if r := step(); r.Ambiguous != 1 {
		t.Fatal(r)
	}
	if r := step(); r.Unresolved != 1 {
		t.Fatal(r)
	}
	db.Exec(t, `DELETE FROM wc.identity_event;UPDATE marketlens_import.character_inspects SET level=50 WHERE captured_at=10`)
	if r := step(); r.Lane != "change" || r.Bound != 1 {
		t.Fatal(r)
	}
	db.Exec(t, `DELETE FROM marketlens_import.character_inspects WHERE captured_at=101`)
	for i := 0; i < 8; i++ {
		step()
	}
	if r := step(); r.Source != "" {
		t.Fatal(r)
	}
	var n, q int
	if err := db.Pool.QueryRow(ctx, `SELECT count(*),(SELECT count(*) FROM wc.binding_review) FROM marketlens_import.character_inspects WHERE identity_id=2`).Scan(&n, &q); err != nil || n != 2 || q != 0 {
		t.Fatal(n, q, err)
	}
	for src, s := range sources {
		rows, err := db.Pool.Query(ctx, s.page(src, false, false), []string{"a", "1", "2"}, 1)
		if err != nil {
			t.Fatal(src, err)
		}
		rows.Close()
		if rows.Err() != nil {
			t.Fatal(src, rows.Err())
		}
	}
}

func TestVerifiedForeverOwner(t *testing.T) {
	d := testkit.New(t)
	ctx := context.Background()
	d.Exec(t, `INSERT INTO wc.character_identity(edition,region) VALUES('forever','us');
 INSERT INTO marketlens_import.external_verified_sources VALUES('v','source','method',1,now(),now(),now());
 INSERT INTO marketlens_import.external_verified_characters(region,name,ruleset,faction,race,class,level,blizzard_character_id,last_login_at,realm_id_observed,forever_pulse_id,verified_at,source_sha256,identity_id)
 VALUES('us','Test One','PvP','Horde','Orc','Mage',50,77,now()-interval '2 days',123,gen_random_uuid(),now(),'v',1);
 INSERT INTO marketlens_import.forever_armory_profiles(region,character_id,name,full_name,slug,class_name,race_name,faction,fetched_at,run_id,profile_json,last_login_at)
 VALUES('us',77,'Test','Test One','test-one','Warrior','Orc','Horde',now(),1,'{}',now())`)
	if r, err := Step(ctx, d.Pool, 8, false); err != nil || r.Unresolved != 1 {
		t.Fatal(r, err)
	}
	d.Exec(t, `UPDATE marketlens_import.forever_armory_profiles SET class_name='Mage'`)
	if r, err := Step(ctx, d.Pool, 8, false); err != nil || r.Bound != 1 {
		t.Fatal(r, err)
	}
	if r, err := Step(ctx, d.Pool, 8, false); err != nil || r.Examined != 0 {
		t.Fatal(r, err)
	}
}
