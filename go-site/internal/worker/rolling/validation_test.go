package rolling

import (
	"context"
	"testing"
	"time"
	"wowcensus.io/go-site/internal/worker/feed"
)

func TestAutoValidationAtBoundary(t *testing.T) {
	db, e, clock := fixtureEngine(t)
	ctx := context.Background()
	today := Day(time.Now())
	*clock = today - 1
	db.Exec(t, `INSERT INTO wc.character_identity(edition,region) VALUES('classic','us');
 INSERT INTO marketlens_import.datasets(game,source_game) VALUES('a','classic');
 INSERT INTO wc.legacy_identity VALUES('classic','a','x',1);
 UPDATE wc.job SET enabled=true,last_ok=now() WHERE name='rolling_expire'`)
	db.Exec(t, `INSERT INTO marketlens_import.characters(game,source_game,character_key,full_name,name,realm,first_seen,last_seen)
 VALUES('a','classic','x','X','X','One',$1,$1)`, int64(today-7)*86400)
	db.Exec(t, `UPDATE wc.feed_consumer SET enabled=true WHERE name='rolling_activity'`)
	e.Read = AuthoritativeEvidence
	if _, err := e.Bootstrap(ctx, db.Pool, 8); err != nil {
		t.Fatal(err)
	}
	db.Exec(t, `INSERT INTO wc.rolling_release VALUES('classic',$1,1,repeat('a',64),true,true,true,true,true)`, today-1)
	check := func(want string) {
		t.Helper()
		if err := validateNext(ctx, db.Pool); err != nil {
			t.Fatal(err)
		}
		var status string
		if err := db.Pool.QueryRow(ctx, `SELECT status FROM wc.rolling_validation WHERE edition='classic'`).Scan(&status); err != nil || status != want {
			t.Fatal(status, err)
		}
		db.Exec(t, `UPDATE wc.rolling_validation SET checked_at=now()-interval '2h'`)
	}
	check("waiting")
	*clock = today
	if _, err := e.Expire(ctx, db.Pool, 8); err != nil {
		t.Fatal(err)
	}
	db.Exec(t, `SELECT wc.feed_emit('rolling_identity','classic',ARRAY['1'])`)
	check("waiting")
	db.Exec(t, "DELETE FROM wc.feed_pending")
	check("ok")
	var ok bool
	if err := db.Pool.QueryRow(ctx, `SELECT EXISTS(SELECT FROM wc.read_seen('classic') WHERE n7=0 AND p7=1)`).Scan(&ok); err != nil || !ok {
		t.Fatal(err)
	}
	db.Exec(t, "UPDATE wc.rolling_count SET n7=n7+1")
	check("mismatch")
	if err := db.Pool.QueryRow(ctx, `SELECT NOT published AND NOT parity_ok FROM wc.rolling_release`).Scan(&ok); err != nil || !ok {
		t.Fatal(err)
	}
}

func TestSnapshotDeliveryAfterCommit(t *testing.T) {
	db, e, _ := fixtureEngine(t)
	db.Exec(t, `UPDATE wc.rolling_bootstrap SET capture_editions=ARRAY['classic'];
 UPDATE wc.feed_consumer SET enabled=true WHERE name='rolling_activity';
 INSERT INTO marketlens_import.character_armory_snapshots(source_game,region,character_id,snapshot_at,profile_json,endpoint_status_json)
 VALUES ('classic','us',123,now(),'{}','{}'),('sod','us',456,now(),'{}','{}');
 UPDATE marketlens_import.character_armory_snapshots SET profile_json='{}';`)
	ctx := context.Background()
	var ok bool
	if err := db.Pool.QueryRow(ctx, `SELECT NOT EXISTS(TABLE wc.rolling_gap) AND count(*)=1 AND bool_and(kind='rolling_snapshot' AND key='123:us') FROM wc.feed_pending WHERE consumer='rolling_activity'`).Scan(&ok); err != nil || !ok {
		t.Fatal(err)
	}
	c := feed.Consumer{Pool: db.Pool, Name: Consumer, Owner: "test", Lease: time.Minute}
	if n, err := c.Process(ctx, 8, e.Apply); err != nil || n != 1 {
		t.Fatal(n, err)
	}
	// A snapshot alone does not count. A later verified owner makes the
	// retained login visible, even when the profile has no login of its own.
	e.Read = AuthoritativeEvidence
	e.Now = time.Now
	db.Exec(t, `UPDATE marketlens_import.character_armory_snapshots SET profile_json=
	 jsonb_build_object('last_login_timestamp',floor(extract(epoch FROM now())*1000)::bigint);
	 INSERT INTO wc.character_identity(edition,region,armory_id) VALUES ('classic','us',123);
	 INSERT INTO marketlens_import.character_armory_profiles(source_game,region,public_id,character_id,name,name_slug,realm_name,realm_slug,level,fetched_at,profile_json,identity_id)
	 VALUES('classic','us','000000000123',123,'Test','test','Realm','realm',50,now(),'{}',1)`)
	if n, err := c.Process(ctx, 8, e.Apply); err != nil || n < 2 {
		t.Fatal(n, err)
	}
	if err := db.Pool.QueryRow(ctx, `SELECT n7=1 AND nall=1 FROM wc.rolling_totals WHERE edition='classic' AND kind='edition'`).Scan(&ok); err != nil || !ok {
		t.Fatal(err)
	}
}
