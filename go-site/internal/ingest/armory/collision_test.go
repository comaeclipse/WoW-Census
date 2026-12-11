package armory

import (
	"context"
	"encoding/json"
	"testing"
	"time"
	"wowcensus.io/go-site/internal/ingest"
	"wowcensus.io/go-site/internal/ingest/staging"
	"wowcensus.io/go-site/internal/testkit"
)

func TestPublicIDTakeoverEvidenceAndStaleRetry(t *testing.T) {
	d := testkit.New(t)
	d.Exec(t, `INSERT INTO wc.feed_consumer(name,owner,kinds) VALUES('collision','claude','{character,armory_profile}');
	 DELETE FROM wc.feed_consumer WHERE name <> 'collision'`)
	spool, err := staging.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	worker := ingest.Worker{Pool: d.Pool, Spool: spool, Adapters: map[string]ingest.Prepare{Kind: Prepare}}
	at := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	first := submission(t, "old", at, 60)
	second := submission(t, "new", at.Add(time.Hour), 61)
	var rows []Record
	if err = json.Unmarshal(second.Payload, &rows); err != nil {
		t.Fatal(err)
	}
	var p map[string]any
	if err = json.Unmarshal(rows[0].Profile, &p); err != nil {
		t.Fatal(err)
	}
	p["id"] = 202
	rows[0].Profile, _ = json.Marshal(p)
	second.Payload, _ = json.Marshal(rows)
	for _, in := range []staging.Submission{first, second} {
		if _, err = spool.Put(in); err != nil {
			t.Fatal(err)
		}
		if err = worker.Process(context.Background(), in.Key()); err != nil {
			t.Fatal(err)
		}
	}
	var oldID, newID, oldArmory, newArmory, current int64
	if err = d.Pool.QueryRow(context.Background(), `SELECT old_identity,new_identity,old_armory_id,new_armory_id FROM marketlens_import.armory_identity_collision`).Scan(&oldID, &newID, &oldArmory, &newArmory); err != nil {
		t.Fatal(err)
	}
	if oldID == newID || oldArmory != 72 || newArmory != 202 {
		t.Fatal(oldID, newID, oldArmory, newArmory)
	}
	if err = d.Pool.QueryRow(context.Background(), `SELECT character_id FROM marketlens_import.character_armory_profiles`).Scan(&current); err != nil || current != 202 {
		t.Fatal(current, err)
	}
	var n int
	if err = d.Pool.QueryRow(context.Background(), `SELECT count(*) FROM wc.feed_pending WHERE kind IN ('character','armory_profile')`).Scan(&n); err != nil || n != 4 {
		t.Fatal(n, err)
	}
	// A stale capture of the old holder must neither reclaim the public id nor
	// move its natural name back in the shared identity map.
	first.ID = "old-retry"
	if _, err = spool.Put(first); err != nil {
		t.Fatal(err)
	}
	if err = worker.Process(context.Background(), first.Key()); err != nil {
		t.Fatal(err)
	}
	var nameID int64
	if err = d.Pool.QueryRow(context.Background(), `SELECT id FROM wc.character_name WHERE edition='retail' AND region='eu' AND name_key='éowyn'`).Scan(&nameID); err != nil || nameID != newID {
		t.Fatal(nameID, newID, err)
	}
}
