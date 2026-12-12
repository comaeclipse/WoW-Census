package rolling

import (
	"context"
	"testing"
	"time"
	"wowcensus.io/go-site/internal/testkit"
)

func TestCurrentRealmMovesAllActivityAndTracksUnknownCoverage(t *testing.T) {
	db := testkit.New(t)
	ctx := context.Background()
	const today = 20800
	db.Exec(t, `INSERT INTO wc.character_identity(id,edition,region) OVERRIDING SYSTEM VALUE VALUES(1,'retail','us');
 INSERT INTO marketlens_import.datasets(game,source_game) VALUES('a','retail'),('b','retail');
 INSERT INTO marketlens_import.ingest_character_identity(game,source_game,character_key,identity_id) VALUES('a','retail','old',1),('b','retail','new',1)`)
	db.Exec(t, `INSERT INTO marketlens_import.characters(game,source_game,character_key,full_name,name,realm,first_seen,last_seen)
 VALUES('a','retail','old','Test','Test','One',$1,$2)`, int64(today-40)*86400, int64(today-8)*86400)
	db.Exec(t, `INSERT INTO marketlens_import.character_observations(game,source_game,character_key,day,first_seen,last_seen)
 VALUES('a','retail','old',$1,$2,$2)`, today-8, int64(today-8)*86400)
	e := &Engine{Read: AuthoritativeEvidence, Expand: ExpandCanonical, Now: func() time.Time { return time.Unix(today*86400, 0) }}
	if err := applyFixture(ctx, db, e, 1); err != nil {
		t.Fatal(err)
	}
	assertCounts(t, db, "realm", "us:one", Counts{0, 1, 1, 1, 1, 1, 1})
	db.Exec(t, `INSERT INTO marketlens_import.characters(game,source_game,character_key,full_name,name,realm,first_seen,last_seen)
 VALUES('b','retail','new','Test','Test','Two',$1,$1)`, int64(today-2)*86400)
	if err := applyFixture(ctx, db, e, 1); err != nil {
		t.Fatal(err)
	}
	want := Counts{1, 1, 1, 1, 1, 1, 1}
	assertCounts(t, db, "realm", "us:one", Counts{})
	assertCounts(t, db, "realm", "us:two", want)
	assertCounts(t, db, "edition", "retail", want)
	// Same-time, equally authoritative conflicting locations are incomplete
	// coverage. The character remains counted once edition-wide, never on both.
	db.Exec(t, `UPDATE marketlens_import.characters SET last_seen=$1 WHERE game='a'`, int64(today-2)*86400)
	if err := applyFixture(ctx, db, e, 1); err != nil {
		t.Fatal(err)
	}
	assertCounts(t, db, "realm", "us:two", Counts{})
	assertCounts(t, db, "coverage", "realm_unknown", want)
	assertCounts(t, db, "edition", "retail", want)
	// A later confirmed location retracts unknown coverage and restores all of
	// the identity's activity windows under exactly one current realm.
	db.Exec(t, `UPDATE marketlens_import.characters SET last_seen=$1 WHERE game='b'`, int64(today-1)*86400)
	if err := applyFixture(ctx, db, e, 1); err != nil {
		t.Fatal(err)
	}
	assertCounts(t, db, "coverage", "realm_unknown", Counts{})
	assertCounts(t, db, "realm", "us:two", want)
	// A roster may confirm a transfer even with no login. Deleting it
	// restores the preceding location and leaves the edition total alone.
	db.Exec(t, `INSERT INTO marketlens_import.ingest_guild_member_observations
	 (source_game,region,guild_scope,captured_at,member_key,identity_id,name,realm)
	 VALUES('retail','us','guild',to_timestamp($1),'test',1,'Test','Three')`, int64(today)*86400)
	if err := applyFixture(ctx, db, e, 1); err != nil {
		t.Fatal(err)
	}
	assertCounts(t, db, "realm", "us:two", Counts{})
	assertCounts(t, db, "realm", "us:three", want)
	db.Exec(t, `DELETE FROM marketlens_import.ingest_guild_member_observations`)
	if err := applyFixture(ctx, db, e, 1); err != nil {
		t.Fatal(err)
	}
	assertCounts(t, db, "realm", "us:three", Counts{})
	assertCounts(t, db, "realm", "us:two", want)
	assertCounts(t, db, "edition", "retail", want)
}
