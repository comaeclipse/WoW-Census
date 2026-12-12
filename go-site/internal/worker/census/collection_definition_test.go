package census

import (
	"context"
	"testing"
	"time"
	"wowcensus.io/go-site/internal/testkit"
	"wowcensus.io/go-site/internal/worker/feed"
)

func TestCollectionOnlyReconcilesChangedDefinitions(t *testing.T) {
	d := testkit.New(t)
	ctx := context.Background()
	d.Exec(t, `INSERT INTO marketlens_import.datasets(game,source_game,updated_at) VALUES('definition-fixture','classic','first');
	 INSERT INTO wc.legacy_identity VALUES('classic','definition-fixture','key',1);
	 SELECT wc.feed_emit('collection','classic','{definition-fixture}')`)
	c := feed.Consumer{Pool: d.Pool, Name: CollectionConsumer, Owner: "definition-fixture", Lease: time.Minute}
	drain := func() {
		t.Helper()
		for i := 0; i < 10; i++ {
			n, err := c.Process(ctx, 1, Apply)
			if err != nil {
				t.Fatal(err)
			}
			if n == 0 {
				var left int
				if err := d.Pool.QueryRow(ctx, `SELECT count(*) FROM wc.feed_pending WHERE consumer=$1`, CollectionConsumer).Scan(&left); err != nil {
					t.Fatal(err)
				}
				if left == 0 {
					return
				}
			}
		}
		t.Fatal("collection did not drain")
	}
	drain()
	var before time.Time
	if err := d.Pool.QueryRow(ctx, `SELECT applied_at FROM wc.census_collection_applied WHERE edition='classic' AND game='definition-fixture'`).Scan(&before); err != nil {
		t.Fatal(err)
	}
	// Any unnecessary aggregate work now fails the test immediately.
	d.Exec(t, `ALTER FUNCTION wc.census_apply(text,bigint[]) RENAME TO census_apply_fixture_original;
	 CREATE FUNCTION wc.census_apply(text,bigint[]) RETURNS integer LANGUAGE plpgsql AS $$BEGIN RAISE EXCEPTION 'irrelevant metadata caused aggregate work';END$$;
	 UPDATE marketlens_import.datasets SET updated_at='later',seller_updated_at='later',seller_meta='different';
	 SELECT wc.feed_emit('collection','classic','{definition-fixture}')`)
	d.Pool.Reset()
	drain()
	var after time.Time
	if err := d.Pool.QueryRow(ctx, `SELECT applied_at FROM wc.census_collection_applied WHERE edition='classic' AND game='definition-fixture'`).Scan(&after); err != nil || !after.Equal(before) {
		t.Fatal("unchanged definition rewritten", before, after, err)
	}
	// Alias changes must be durably emitted even when made directly in SQL.
	d.Exec(t, `INSERT INTO wc.collection_alias VALUES('definition-fixture','new-canonical')`)
	if _, err := c.Process(ctx, 1, Apply); err == nil {
		t.Fatal("real alias change skipped identity reconciliation")
	}
	d.Exec(t, `DROP FUNCTION wc.census_apply(text,bigint[]); ALTER FUNCTION wc.census_apply_fixture_original(text,bigint[]) RENAME TO census_apply;
	 UPDATE wc.feed_pending SET lease_until=now()-interval '1 second' WHERE consumer='census_collections'`)
	d.Pool.Reset()
	drain()
	var alias string
	if err := d.Pool.QueryRow(ctx, `SELECT definition->>'alias' FROM wc.census_collection_applied WHERE edition='classic' AND game='definition-fixture'`).Scan(&alias); err != nil || alias != "new-canonical" {
		t.Fatal(alias, err)
	}
	// Realm definition updates emit the collection in their own source commit.
	d.Exec(t, `INSERT INTO marketlens_import.census_collection_realms(game,source_game,region,realm_name) VALUES('definition-fixture','classic','us','Corrected Realm')`)
	var pending int
	if err := d.Pool.QueryRow(ctx, `SELECT count(*) FROM wc.feed_pending WHERE consumer='census_collections' AND key='definition-fixture'`).Scan(&pending); err != nil || pending != 1 {
		t.Fatal("realm change not durable", pending, err)
	}
	drain()
}
