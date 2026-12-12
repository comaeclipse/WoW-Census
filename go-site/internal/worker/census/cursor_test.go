package census_test

import (
	"context"
	"github.com/jackc/pgx/v5"
	"testing"
	"wowcensus.io/go-site/internal/testkit"
	"wowcensus.io/go-site/internal/worker/census"
	"wowcensus.io/go-site/internal/worker/feed"
)

func TestCollectionCursorBoundsSourcePhases(t *testing.T) {
	d := testkit.New(t)
	ctx := context.Background()
	// Multiple keys per identity and overlap across sources remain idempotent.
	d.Exec(t, `INSERT INTO wc.legacy_identity(source_game,game,character_key,id)
	 SELECT 'classic','cursor-fixture',i::text||':'||copy,i FROM generate_series(1,1000) i CROSS JOIN generate_series(1,2) copy;
	 INSERT INTO marketlens_import.ingest_character_identity(source_game,game,character_key,identity_id)
	 SELECT 'classic','cursor-fixture',i::text||':'||copy,i FROM generate_series(501,1500) i CROSS JOIN generate_series(1,2) copy`)
	finished := false
	for page := 1; page <= 24; page++ {
		if err := pgx.BeginFunc(ctx, d.Pool, func(tx pgx.Tx) error {
			return census.Apply(ctx, tx, []feed.Item{{Kind: "collection", Edition: "classic", Key: "cursor-fixture"}})
		}); err != nil {
			t.Fatal(err)
		}
		var phase string
		var exists bool
		if err := d.Pool.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM wc.census_collection_cursor WHERE edition='classic' AND game='cursor-fixture'),coalesce((SELECT phase FROM wc.census_collection_cursor WHERE edition='classic' AND game='cursor-fixture'),'done')`).Scan(&exists, &phase); err != nil {
			t.Fatal(err)
		}
		if page == 1 && phase != "legacy" {
			t.Fatal("first source skipped", phase)
		}
		if !exists {
			finished = true
			break
		}
	}
	if !finished {
		t.Fatal("source phases never completed")
	}
	var applied bool
	if err := d.Pool.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM wc.census_collection_applied WHERE edition='classic' AND game='cursor-fixture')`).Scan(&applied); err != nil || !applied {
		t.Fatal(applied, err)
	}
	// A timestamp/sweep-only re-emission must not start another identity walk.
	if err := pgx.BeginFunc(ctx, d.Pool, func(tx pgx.Tx) error {
		return census.Apply(ctx, tx, []feed.Item{{Kind: "collection", Edition: "classic", Key: "cursor-fixture"}})
	}); err != nil {
		t.Fatal(err)
	}
	if err := d.Pool.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM wc.census_collection_cursor WHERE edition='classic' AND game='cursor-fixture')`).Scan(&applied); err != nil || applied {
		t.Fatal("unchanged definition restarted full walk", applied, err)
	}
}
