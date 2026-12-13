package rolling

import (
	"context"
	"testing"
	"time"
)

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
	db.Exec(t, `INSERT INTO wc.rolling_release VALUES('retail',$1,1,repeat('a',64),true,true,true,true)`, *today)
	check("retail", 1)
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
	db.Exec(t, `UPDATE wc.rolling_release SET published=false;SELECT wc.run_seen('retail')`)
	if err := db.Pool.QueryRow(ctx, `SELECT count(*) FROM wc.rolling_catchup`).Scan(&n); err != nil || n != 0 {
		t.Fatal(n, err)
	}
}
