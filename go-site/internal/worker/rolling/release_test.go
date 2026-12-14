package rolling

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"
)

func TestStagedCaptureAdmission(t *testing.T) {
	db, e, _ := fixtureEngine(t)
	ctx := context.Background()
	db.Exec(t, `ALTER TABLE marketlens_import.character_inspects DISABLE TRIGGER rolling_ins;
	 UPDATE wc.feed_consumer SET enabled=true WHERE name='rolling_activity'`)
	if _, err := e.Bootstrap(ctx, db.Pool, 8); err == nil {
		t.Fatal("advanced with missing capture")
	}
	db.Exec(t, `UPDATE wc.feed_consumer SET enabled=false WHERE name='rolling_activity';
	 UPDATE wc.job SET enabled=false WHERE name IN ('rolling_bootstrap','rolling_expire')`)
	body, err := os.ReadFile("../../../../tools/rolling-activate.sql")
	if err != nil {
		t.Fatal(err)
	}
	db.Exec(t, strings.Replace(string(body), `\set ON_ERROR_STOP on`, "", 1))
	if ok, err := CaptureReady(ctx, db.Pool); err != nil || !ok {
		t.Fatal(ok, err)
	}
	db.Exec(t, `INSERT INTO marketlens_import.character_observations(game,source_game,character_key,day,sightings,first_seen,last_seen)
	 VALUES('missing','retail','k',1,1,86400,86400)`)
	var n int
	if err := db.Pool.QueryRow(ctx, `SELECT count(*) FROM wc.rolling_gap WHERE source='character_observations' AND edition='retail'`).Scan(&n); err != nil || n != 1 {
		t.Fatal(n, err)
	}
}

func TestEditionReleaseAndFallback(t *testing.T) {
	db, e, today := fixtureEngine(t)
	ctx := context.Background()
	*today = Day(time.Now())
	db.Exec(t, `INSERT INTO wc.character_identity(edition,region) VALUES('retail','us');
 INSERT INTO wc.census_seen_spans(edition,last_day,n7,p7,n30,p30,nall,pall)
 VALUES ('retail',1,9,0,9,0,9,0),('classic',1,8,0,8,0,8,0);
 UPDATE wc.feed_consumer SET enabled=true WHERE name='rolling_activity';
 UPDATE wc.job SET enabled=true WHERE name='rolling_expire';`)
	db.Exec(t, "INSERT INTO rolling_fixture VALUES ('retail',1,'edition','retail',$1)", *today)
	if n, err := e.Bootstrap(ctx, db.Pool, 8); err != nil || n != 1 {
		t.Fatal(n, err)
	}
	check := func(ed string, want int) {
		t.Helper()
		var n int
		if err := db.Pool.QueryRow(ctx, `SELECT n7 FROM wc.read_seen($1) LIMIT 1`, ed).Scan(&n); err != nil || n != want {
			t.Fatal(ed, n, want, err)
		}
	}
	check("retail", 9)
	body, err := os.ReadFile("../../../../tools/rolling-route.sql")
	if err != nil {
		t.Fatal(err)
	}
	route := func(value string) {
		db.Exec(t, strings.NewReplacer(`\set ON_ERROR_STOP on`, "", ":'edition'", "'retail'", ":'publish'", "'"+value+"'").Replace(string(body)))
	}
	db.Exec(t, `INSERT INTO wc.rolling_release VALUES('retail',$1,1,repeat('a',64),true,true,true,false)`, *today)
	check("retail", 9)
	route("true")
	check("retail", 1)
	db.Exec(t, `INSERT INTO wc.binding_review(src,k,edition,reason)
	 VALUES ('character_inspects',ARRAY['retail','a','1'],'retail','missing_region')`)
	check("retail", 9)
	db.Exec(t, "UPDATE wc.rolling_release SET verified_only=true")
	check("retail", 1)
	var disclosed bool
	if err := db.Pool.QueryRow(ctx, "SELECT wc.seen_unlinked('retail')=0 AND wc.seen_unlinked('classic') IS NULL").Scan(&disclosed); err != nil || !disclosed {
		t.Fatal("missing scope notice", err)
	}
	db.Exec(t, "UPDATE wc.binding_review SET reason='pending'")
	check("retail", 9)
	db.Exec(t, "DELETE FROM wc.binding_review")
	db.Exec(t, `INSERT INTO wc.rolling_facet_release(edition,evidence_sha256,published)
	 VALUES('retail',repeat('b',64),true);
	 INSERT INTO wc.rolling_home VALUES('retail',1,true,false,'{}',1);
	 SELECT wc.census_realm_windows('retail');
	 SELECT wc.home_activity_windows('retail')`)
	if err := db.Pool.QueryRow(ctx, "SELECT NOT EXISTS(TABLE wc.home_ready) AND EXISTS(TABLE wc.realm_ready)").Scan(&disclosed); err != nil || !disclosed {
		t.Fatal("mixed expiration scopes", err)
	}
	db.Exec(t, "DELETE FROM wc.rolling_home")
	if err := db.Pool.QueryRow(ctx, "SELECT realm_skipped FROM wc.rolling_facet_release").Scan(&disclosed); err != nil || !disclosed {
		t.Fatal("missed realm retirement", err)
	}
	db.Exec(t, "UPDATE wc.rolling_facet_release SET published=false; SELECT wc.census_realm_windows('retail')")
	if err := db.Pool.QueryRow(ctx, "SELECT realm_skipped FROM wc.rolling_facet_release").Scan(&disclosed); err != nil || disclosed {
		t.Fatal("failed to restore realm fallback", err)
	}
	check("classic", 8)
	db.Exec(t, `SELECT wc.run_seen('retail'); INSERT INTO marketlens_import.datasets(game,source_game) VALUES('g','classic');`)
	check("retail", 1)
	db.Exec(t, `BEGIN;INSERT INTO wc.collection_alias VALUES('g','other');ROLLBACK;`)
	check("retail", 1)
	db.Exec(t, `INSERT INTO wc.feed_pending(consumer,kind,edition,key) VALUES ('rolling_activity','rolling_identity','retail','1')`)
	check("retail", 9)
	db.Exec(t, `DELETE FROM wc.feed_pending WHERE consumer='rolling_activity';UPDATE wc.rolling_release SET day=day-1`)
	check("retail", 9)
	db.Exec(t, `UPDATE wc.rolling_release SET day=day+1`)
	check("retail", 1)
	db.Exec(t, `INSERT INTO marketlens_import.datasets(game,source_game) VALUES('h','retail')`)
	check("retail", 9)
	db.Exec(t, `DELETE FROM wc.rolling_gap;TRUNCATE marketlens_import.character_inspects`)
	check("retail", 9)
	var n int
	if err := db.Pool.QueryRow(ctx, `SELECT count(*) FROM wc.rolling_catchup`).Scan(&n); err != nil || n != 1 {
		t.Fatal(n, err)
	}
	route("false")
	db.Exec(t, `SELECT wc.run_seen('retail')`)
	if err := db.Pool.QueryRow(ctx, `SELECT count(*) FROM wc.rolling_catchup`).Scan(&n); err != nil || n != 0 {
		t.Fatal(n, err)
	}
}
