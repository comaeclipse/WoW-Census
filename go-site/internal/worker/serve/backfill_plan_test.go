package serve

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/jackc/pgx/v5"
	"testing"
	"wowcensus.io/go-site/internal/testkit"
)

func TestBackfillEditionDiscoveryUsesIndexedPrefixes(t *testing.T) {
	d := testkit.New(t)
	ctx := context.Background()
	d.Exec(t, `INSERT INTO marketlens_import.character_armory_profiles(source_game,public_id,region,character_id,realm_name,realm_slug,name,name_slug,fetched_at,profile_json,identity_id)
	 SELECT CASE WHEN i<=100000 THEN 'classic' ELSE 'retail' END,lpad(i::text,12,'0'),'us',i,'Realm','realm','Name','name',now(),NULL,i FROM generate_series(1,200000) i;
	 INSERT INTO wc.serve_item_backfill(edition,last_id,done) VALUES('classic',100000,true),('retail',1234,false);
	 ANALYZE marketlens_import.character_armory_profiles`)
	var ed string
	var cursor int64
	if err := d.Pool.QueryRow(ctx, backfillEditionSQL).Scan(&ed, &cursor); err != nil || ed != "retail" || cursor != 1234 {
		t.Fatal(ed, cursor, err)
	}
	type plan struct {
		Plan struct {
			Hits  int64 `json:"Shared Hit Blocks"`
			Reads int64 `json:"Shared Read Blocks"`
		}
		Execution float64 `json:"Execution Time"`
	}
	explain := func(query string) plan {
		t.Helper()
		var raw []byte
		if err := d.Pool.QueryRow(ctx, `EXPLAIN(ANALYZE,BUFFERS,FORMAT JSON) `+query).Scan(&raw); err != nil {
			t.Fatal(err)
		}
		var p []plan
		if err := json.Unmarshal(raw, &p); err != nil || len(p) != 1 {
			t.Fatal(err)
		}
		return p[0]
	}
	old := explain(`SELECT p.source_game,coalesce(b.last_id,0) FROM (
	 SELECT DISTINCT source_game FROM marketlens_import.character_armory_profiles WHERE identity_id IS NOT NULL
	 UNION SELECT 'forever' WHERE EXISTS(SELECT 1 FROM marketlens_import.forever_armory_profiles WHERE identity_id IS NOT NULL)) p
	 LEFT JOIN wc.serve_item_backfill b ON b.edition=p.source_game WHERE NOT coalesce(b.done,false) ORDER BY p.source_game LIMIT 1`)
	new := explain(backfillEditionSQL)
	t.Logf("fixture_profiles=200000 before_ms=%.3f after_ms=%.3f before_pg_buffers=%d after_pg_buffers=%d", old.Execution, new.Execution, old.Plan.Hits+old.Plan.Reads, new.Plan.Hits+new.Plan.Reads)
	if new.Plan.Hits+new.Plan.Reads > 1000 {
		t.Fatal("edition discovery reads the full profile table")
	}
	// An unfamiliar future edition must be discovered without a hardcoded list.
	d.Exec(t, `INSERT INTO marketlens_import.character_armory_profiles(source_game,public_id,region,character_id,realm_name,realm_slug,name,name_slug,fetched_at,profile_json,identity_id)
	 VALUES('custom-edition','abcdefghijkl','us',300000,'Realm','realm','Name','name',now(),'{}',300000)`)
	if err := d.Pool.QueryRow(ctx, backfillEditionSQL).Scan(&ed, &cursor); err != nil || ed != "custom-edition" || cursor != 0 {
		t.Fatal(ed, cursor, err)
	}
	d.Exec(t, `INSERT INTO wc.serve_item_backfill(edition,last_id,done) VALUES('custom-edition',300000,true); UPDATE wc.serve_item_backfill SET done=true`)
	if err := d.Pool.QueryRow(ctx, backfillEditionSQL).Scan(&ed, &cursor); !errors.Is(err, pgx.ErrNoRows) {
		t.Fatal("completed backfill was selected", err)
	}
}
