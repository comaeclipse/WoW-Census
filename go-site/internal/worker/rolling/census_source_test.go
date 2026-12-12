package rolling

import (
	"context"
	"testing"
	"time"
	"wowcensus.io/go-site/internal/testkit"
)

func TestCensusSourcesCanonicalBindingsAndCorrections(t *testing.T) {
	db := testkit.New(t)
	ctx := context.Background()
	const today = 20800
	db.Exec(t, `INSERT INTO wc.character_identity(id,edition,region) OVERRIDING SYSTEM VALUE VALUES(1,'retail','us'),(2,'retail','us'),(3,'retail','us');
	 INSERT INTO marketlens_import.datasets(game,source_game) VALUES('a','retail'),('b','retail');
	 INSERT INTO wc.collection_alias VALUES('a','b');
	 INSERT INTO wc.legacy_identity VALUES('retail','a','same-name',1);
	 INSERT INTO marketlens_import.ingest_character_identity(game,source_game,character_key,identity_id) VALUES('a','retail','same-name',2),('b','retail','distinct',3)`)
	db.Exec(t, `INSERT INTO marketlens_import.characters(game,source_game,character_key,full_name,name,realm,first_seen,last_seen)
	 VALUES('a','retail','same-name','Same','Same','One',$1,$1),('b','retail','distinct','Same','Same','Two',$1,$1)`, int64(today-100)*86400)
	// The old census_seen cache omitted these authoritative daily observations.
	db.Exec(t, `INSERT INTO marketlens_import.character_observations(game,source_game,character_key,day,first_seen,last_seen)
	 VALUES('a','retail','same-name',$1,$2,$2),('a','retail','same-name',$3,$4,$4)`, today-2, int64(today-2)*86400, today+1, int64(today+1)*86400)
	db.Exec(t, `INSERT INTO marketlens_import.character_location_observations(game,source_game,sweep_id,character_key,query_index,observed_at)
	 VALUES('b','retail','sweep','distinct',1,$1)`, int64(today-8)*86400)
	e := &Engine{Read: CensusEvidence, Expand: ExpandCanonical, Now: func() time.Time { return time.Unix(today*86400, 0) }}
	if err := applyFixture(ctx, db, e, 1, 2, 3); err != nil {
		t.Fatal(err)
	}
	assertCounts(t, db, "edition", "retail", Counts{1, 1, 2, 0, 2, 2, 2})
	assertCounts(t, db, "collection", "b", Counts{1, 1, 2, 0, 2, 2, 2})
	assertCounts(t, db, "realm", "us:one", Counts{1, 0, 1, 0, 1, 1, 1})
	var ghost int
	if err := db.Pool.QueryRow(ctx, `SELECT count(*) FROM wc.rolling_member WHERE identity=1`).Scan(&ghost); err != nil || ghost != 0 {
		t.Fatal("superseded legacy binding counted", ghost, err)
	}
	// Explicitly merge identity 3 into 2. Delivering just the merged-away key
	// must update both old and surviving contributions without a name merge.
	db.Exec(t, `UPDATE wc.character_identity SET merged_into=2 WHERE id=3`)
	if err := applyFixture(ctx, db, e, 3); err != nil {
		t.Fatal(err)
	}
	assertCounts(t, db, "edition", "retail", Counts{1, 1, 1, 0, 1, 1, 1})
	assertCounts(t, db, "realm", "us:two", Counts{})
	assertCounts(t, db, "realm", "us:one", Counts{1, 1, 1, 0, 1, 1, 1})
	// Deleting a source observation removes its contribution, including after
	// a merge. Future days must never activate an identity prematurely.
	db.Exec(t, `DELETE FROM marketlens_import.character_observations WHERE day=$1`, today-2)
	if err := applyFixture(ctx, db, e, 2); err != nil {
		t.Fatal(err)
	}
	assertCounts(t, db, "edition", "retail", Counts{0, 1, 1, 0, 1, 1, 1})
	db.Exec(t, `DELETE FROM marketlens_import.character_location_observations`)
	if err := applyFixture(ctx, db, e, 2); err != nil {
		t.Fatal(err)
	}
	assertCounts(t, db, "edition", "retail", Counts{0, 0, 0, 0, 0, 1, 1})
	// Dataset removal retracts only the sources in the removed collection.
	db.Exec(t, `DELETE FROM marketlens_import.datasets`)
	if err := applyFixture(ctx, db, e, 2); err != nil {
		t.Fatal(err)
	}
	assertCounts(t, db, "edition", "retail", Counts{})
}
