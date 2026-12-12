package census_test

import (
	"context"
	"github.com/jackc/pgx/v5"
	"testing"
	"wowcensus.io/go-site/internal/testkit"
	"wowcensus.io/go-site/internal/worker/census"
	"wowcensus.io/go-site/internal/worker/feed"
)

func TestCollectionCursorBoundsUniqueUnionInputs(t *testing.T) {
	d := testkit.New(t)
	ctx := context.Background()
	// Multiple raw keys can bind the same identity. Limiting raw rows before
	// DISTINCT would skip early ids in favor of a different branch's later ids.
	d.Exec(t, `INSERT INTO wc.legacy_identity(source_game,game,character_key,id)
	 SELECT 'classic','cursor-fixture',i::text||':'||copy,i FROM generate_series(1,1000) i CROSS JOIN generate_series(1,2) copy;
	 INSERT INTO marketlens_import.ingest_character_identity(source_game,game,character_key,identity_id)
	 SELECT 'classic','cursor-fixture',i::text||':'||copy,i FROM generate_series(501,1500) i CROSS JOIN generate_series(1,2) copy`)
	for page := 1; page <= 8; page++ {
		if err := pgx.BeginFunc(ctx, d.Pool, func(tx pgx.Tx) error {
			return census.Apply(ctx, tx, []feed.Item{{Kind: "collection", Edition: "classic", Key: "cursor-fixture"}})
		}); err != nil {
			t.Fatal(err)
		}
		var after int64
		var exists bool
		if err := d.Pool.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM wc.census_collection_cursor WHERE edition='classic' AND game='cursor-fixture'),coalesce((SELECT after FROM wc.census_collection_cursor WHERE edition='classic' AND game='cursor-fixture'),0)`).Scan(&exists, &after); err != nil {
			t.Fatal(err)
		}
		if page < 8 && (!exists || after != int64(page*200)) {
			t.Fatalf("page %d cursor=%d exists=%t", page, after, exists)
		}
		if page == 8 && exists {
			t.Fatal("completed union cursor retained", after)
		}
	}
}
