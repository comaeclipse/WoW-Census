package census

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"
	"wowcensus.io/go-site/internal/testkit"
)

func TestCollectionCursorPlanDoesNotReadFullRemainingCollection(t *testing.T) {
	d := testkit.New(t)
	ctx := context.Background()
	d.Exec(t, `INSERT INTO wc.legacy_identity(source_game,game,character_key,id)
	 SELECT 'classic','cursor-plan',i::text,i FROM generate_series(1,200000) i;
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
	sequence := 0
	explain := func(query string) plan {
		t.Helper()
		conn, err := d.Pool.Acquire(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Release()
		name := fmt.Sprintf("wc_cursor_plan_%d", sequence)
		sequence++
		if _, err = conn.Exec(ctx, `SET plan_cache_mode='force_generic_plan'; PREPARE `+name+`(text,text,bigint,integer) AS `+query); err != nil {
			t.Fatal(err)
		}
		defer conn.Exec(ctx, `DEALLOCATE `+name)
		var raw []byte
		if err := conn.QueryRow(ctx, `EXPLAIN(ANALYZE,BUFFERS,FORMAT JSON) EXECUTE `+name+`('classic','cursor-plan',0,200)`).Scan(&raw); err != nil {
			t.Fatal(err)
		}
		var result []plan
		if err := json.Unmarshal(raw, &result); err != nil || len(result) != 1 {
			t.Fatal(err)
		}
		return result[0]
	}
	old := explain(`SELECT id FROM (
	 SELECT id FROM wc.legacy_identity WHERE source_game=$1 AND game=$2 AND id>$3
	 UNION SELECT identity FROM wc.census_member WHERE edition=$1 AND game=$2 AND identity>$3
	 UNION SELECT identity_id FROM marketlens_import.ingest_character_identity WHERE source_game=$1 AND game=$2 AND identity_id>$3
	 ) x ORDER BY id LIMIT $4`)
	new := explain(collectionQuery(true))
	oldBuffers, newBuffers := old.Plan.Hits+old.Plan.Reads, new.Plan.Hits+new.Plan.Reads
	t.Logf("fixture_identities=200000 page_identities=%d before_ms=%.3f after_ms=%.3f before_pg_buffers=%d after_pg_buffers=%d before_temp_read_blocks=%d before_temp_write_blocks=%d after_temp_read_blocks=%d after_temp_write_blocks=%d", CollectionChunk, old.Execution, new.Execution, oldBuffers, newBuffers, old.Plan.TempReads, old.Plan.TempWrites, new.Plan.TempReads, new.Plan.TempWrites)
	if old.Plan.Rows != CollectionChunk || new.Plan.Rows != CollectionChunk {
		t.Fatal("wrong page cardinality", old.Plan.Rows, new.Plan.Rows)
	}
	// Newer PostgreSQL versions can already stream the old union. Verify the
	// work budget, not an assumed speedup on every planner/version.
	if newBuffers > 1000 || new.Plan.TempWrites != 0 {
		t.Fatalf("cursor exceeds page read/spill budget: buffers=%d temp=%d", newBuffers, new.Plan.TempWrites)
	}
}
