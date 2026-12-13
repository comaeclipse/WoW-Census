package store

import (
	"context"
	"testing"
	"wowcensus.io/go-site/internal/testkit"
)

func TestItemComparisonPopulation(t *testing.T) {
	d := testkit.New(t)
	s := &Store{db: d.Pool}
	ctx := context.Background()
	d.Exec(t, `ALTER TABLE wc.serve_item_applied DISABLE TRIGGER pool_ins;
 INSERT INTO wc.serve_item_applied VALUES ('retail','1',42,'FINGER_1','Ring',2,'MAGE','Human','Alliance',60,false),
 ('retail','1',43,'FINGER_2','Pair',2,'MAGE','Human','Alliance',60,false);
 ALTER TABLE wc.serve_item_applied ENABLE TRIGGER pool_ins;
 INSERT INTO wc.serve_item_applied VALUES ('retail','2',44,'HEAD','Hat',2,'MAGE','Human','Alliance',60,false);
 INSERT INTO wc.serve_item_wear VALUES('retail',42,'Ring',2,NULL,1,1,0,'FINGER_1',60,60,60);
 INSERT INTO wc.serve_item_split VALUES('retail',42,'class','MAGE',NULL,1),('retail',42,'faction','Alliance',NULL,1);
 INSERT INTO wc.serve_item_backfill(edition,last_id,done)VALUES('retail',2,true);`)
	if w, _, err := s.ItemComparison(ctx, "retail", 42, 1); err != nil || w != nil {
		t.Fatal(w, err)
	}
	d.Exec(t, `SELECT wc.item_pool_seed();SELECT wc.item_pool_seed();SELECT wc.item_pool_seed();`)
	check := func(n int) {
		t.Helper()
		w, p, err := s.ItemComparison(ctx, "retail", 42, 1)
		if err != nil || w == nil || w.Pairs.N["43"] != 1 || p["Alliance"]["MAGE"] != n {
			t.Fatal(w, p, err)
		}
	}
	check(2)
	d.Exec(t, `DELETE FROM wc.serve_item_applied WHERE identity='2'`)
	check(1)
	d.Exec(t, `DELETE FROM wc.serve_item_applied WHERE identity='1'`)
	var n int
	if err := d.Pool.QueryRow(ctx, "select coalesce(sum(n),0) from wc.item_pool_count").Scan(&n); err != nil || n != 0 {
		t.Fatal(n, err)
	}
}
