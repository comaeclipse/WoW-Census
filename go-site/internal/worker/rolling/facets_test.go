package rolling

import (
	"context"
	"testing"
	"time"
	"wowcensus.io/go-site/internal/testkit"
)

func TestExactWebsiteFacets(t *testing.T) {
	db := testkit.New(t)
	ctx := context.Background()
	now := time.Now().Unix()
	db.Exec(t, `INSERT INTO wc.word(w) VALUES('raw'),('realm'),('race'),('class') ON CONFLICT DO NOTHING;
 INSERT INTO wc.census_game_latest VALUES('classic','raw',2000000,'a',1);
 INSERT INTO wc.census_realm_member_s(identity,last_seen,game,realm,region,race,cf,edition)
 SELECT v.id,s,g.id,l.id,NULL,r.id,k.id,'classic' FROM (VALUES(1,2000000),(2,1913600),(3,1395200),(4,1395199)) v(id,s)
 CROSS JOIN wc.word g CROSS JOIN wc.word l CROSS JOIN wc.word r CROSS JOIN wc.word k
 WHERE g.w='raw' AND l.w='realm' AND r.w='race' AND k.w='class';`)
	db.Exec(t, `SELECT wc.record_activity('classic',ARRAY[1,1,2,3,3,4]::bigint[],
 ARRAY[$1::bigint-10,$1::bigint-800000,$1::bigint-900000,$1::bigint-1000,$1::bigint-500,$1::bigint-1209700],true)`, now)
	db.Exec(t, `SELECT wc.record_activity('classic',ARRAY[5]::bigint[],ARRAY[$1::bigint-300],false)`, now)
	fold := func(s int64) {
		db.Exec(t, `SELECT wc.fold_facets(array_fill('classic'::text,ARRAY[5]),ARRAY[1,2,3,4,5]::bigint[],$1)`, s)
	}
	check := func() {
		t.Helper()
		db.Exec(t, `SELECT wc.home_activity_windows('classic');SELECT wc.census_realm_windows('classic')`)
		var ok bool
		if err := db.Pool.QueryRow(ctx, `SELECT NOT EXISTS(
 (SELECT * FROM wc.rolling_realm_read EXCEPT ALL SELECT * FROM wc.census_realm_recent)
 UNION ALL (SELECT * FROM wc.census_realm_recent EXCEPT ALL SELECT * FROM wc.rolling_realm_read))
 AND NOT EXISTS(SELECT FROM wc.rolling_realm_due)
 AND EXISTS(SELECT FROM wc.rolling_home_read r JOIN wc.home_activity_stats h
 USING(edition,tracked,seen_7d,prior_7d,daily,last_observed) WHERE edition='classic')`).Scan(&ok); err != nil || !ok {
			t.Fatal("website counts differ", err)
		}
	}
	fold(now)
	fold(now)
	check()
	for _, s := range []int{3000000, 1900000, 2000000} {
		db.Exec(t, "UPDATE wc.census_game_latest SET latest=$1", s)
		if n, err := expireFacets(ctx, db.Pool); err != nil || n == 0 {
			t.Fatal("missing crossing", n, err)
		}
		check()
	}
	db.Exec(t, `DELETE FROM wc.census_game_latest;DELETE FROM wc.activity_day WHERE identity=3;DELETE FROM wc.census_realm_member_s WHERE identity=1`)
	fold(now)
	check()
	for _, s := range []int64{now + 604789, now + 604790, now + 1209600, now + 17*86400} {
		fold(s)
		var ok bool
		if err := db.Pool.QueryRow(ctx, `SELECT seen_7d=(SELECT count(distinct identity) FROM wc.activity_day WHERE max_stamp>$1::bigint-604800 AND min_stamp<=$1)
 AND prior_7d=(SELECT count(distinct identity) FROM wc.activity_day WHERE max_stamp>$1::bigint-1209600 AND min_stamp<=$1-604800)
 FROM wc.rolling_home_read WHERE edition='classic'`, s).Scan(&ok); err != nil || !ok {
			t.Fatal("quiet clock", s, err)
		}
	}
}

func TestFacetCaptureAndReaders(t *testing.T) {
	db, e, today := fixtureEngine(t)
	ctx := context.Background()
	*today = Day(time.Now())
	e.facets = true
	db.Exec(t, `INSERT INTO wc.character_identity(edition,region) VALUES('retail','us');
 INSERT INTO wc.home_activity_stats VALUES('retail',9,9,9,ARRAY[9]::bigint[],1,now());
 INSERT INTO wc.census_realm_recent VALUES('retail','old','realm',NULL,NULL,NULL,9,9);
 UPDATE wc.job SET enabled=true WHERE name='rolling_expire';
 UPDATE wc.feed_consumer SET enabled=true WHERE name='rolling_activity'`)
	db.Exec(t, "INSERT INTO rolling_fixture VALUES('retail',1,'edition','retail',$1)", *today)
	db.Exec(t, `SELECT wc.record_activity('retail',ARRAY[1]::bigint[],ARRAY[extract(epoch from now())::bigint-60],true)`)
	var n int
	if err := db.Pool.QueryRow(ctx, "SELECT count(*) FROM wc.feed_pending WHERE consumer='rolling_activity' AND key='1'").Scan(&n); err != nil || n != 1 {
		t.Fatal(n, err)
	}
	if _, err := e.Bootstrap(ctx, db.Pool, 8); err != nil {
		t.Fatal(err)
	}
	db.Exec(t, `INSERT INTO wc.rolling_release VALUES('retail',$1,1,repeat('a',64),true,true,true,true);
 `, *today)
	db.Exec(t, `INSERT INTO wc.rolling_facet_release VALUES('retail',repeat('b',64),true)`)
	check := func(h, r int) {
		t.Helper()
		var a, b int
		if err := db.Pool.QueryRow(ctx, `SELECT (SELECT seen_7d FROM wc.read_home() WHERE edition='retail'),(SELECT count(*) FROM wc.read_realm('retail'))`).Scan(&a, &b); err != nil || a != h || b != r {
			t.Fatal(a, b, err)
		}
	}
	check(9, 1)
	db.Exec(t, "DELETE FROM wc.feed_pending WHERE consumer='rolling_activity'")
	check(1, 0)
	db.Exec(t, "UPDATE wc.rolling_home SET due=1")
	check(9, 0) // Only the homepage deadline is overdue.
	if _, err := expireFacets(ctx, db.Pool); err != nil {
		t.Fatal(err)
	}
	check(1, 0)
	db.Exec(t, "DELETE FROM wc.activity_day WHERE edition='retail'")
	check(9, 1)
}
