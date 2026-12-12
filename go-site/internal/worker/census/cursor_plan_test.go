package census

import (
	"context"
	"encoding/json"
	"testing"
	"wowcensus.io/go-site/internal/testkit"
)

func TestCollectionCursorPlanDoesNotReadFullRemainingCollection(t *testing.T) {
	d := testkit.New(t)
	ctx := context.Background()
	d.Exec(t, `INSERT INTO wc.legacy_identity(source_game,game,character_key,id)
	 SELECT 'classic',CASE WHEN i<=1000 THEN 'cursor-plan' ELSE 'other' END,lpad(i::text,8,'0'),200001-i FROM generate_series(1,200000) i;
	 ANALYZE wc.legacy_identity`)
	type plan struct {
		Plan struct {
			Rows       float64 `json:"Actual Rows"`
			Hits       int64   `json:"Shared Hit Blocks"`
			Reads      int64   `json:"Shared Read Blocks"`
			TempReads  int64   `json:"Temp Read Blocks"`
			TempWrites int64   `json:"Temp Written Blocks"`
		}
		Execution float64 `json:"Execution Time"`
	}
	explain := func(query string, after string) plan {
		t.Helper()
		conn, err := d.Pool.Acquire(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Release()
		if _, err = conn.Exec(ctx, `SET plan_cache_mode='force_generic_plan'; PREPARE wc_scope_page(text,text,text,integer) AS `+query); err != nil {
			t.Fatal(err)
		}
		defer conn.Exec(ctx, `DEALLOCATE wc_scope_page`)
		var raw []byte
		// Use SQL parameters for an EXPLAIN wrapper; checkpoint strings here are
		// fixed fixture constants, not values supplied by source data.
		if err := conn.QueryRow(ctx, `EXPLAIN(ANALYZE,BUFFERS,FORMAT JSON) EXECUTE wc_scope_page('classic','cursor-plan','`+after+`',200)`).Scan(&raw); err != nil {
			t.Fatal(err)
		}
		var result []plan
		if err := json.Unmarshal(raw, &result); err != nil || len(result) != 1 {
			t.Fatal(err)
		}
		return result[0]
	}
	for _, after := range []string{"00000000", "00000800", "00001000"} {
		p := explain(collectionSourceQuery("legacy", true), after)
		t.Logf("fixture_bindings=200000 requested_collection_bindings=1000 checkpoint=%s rows=%.0f ms=%.3f pg_buffers=%d temp_write_blocks=%d", after, p.Plan.Rows, p.Execution, p.Plan.Hits+p.Plan.Reads, p.Plan.TempWrites)
		want := float64(CollectionChunk)
		if after == "00001000" {
			want = 0
		}
		if p.Plan.Rows != want {
			t.Fatal("wrong page cardinality", p.Plan.Rows, want)
		}
		if p.Plan.Hits+p.Plan.Reads > 1000 || p.Plan.TempWrites != 0 {
			t.Fatal("sparse collection page scanned global identity range")
		}
	}
}
