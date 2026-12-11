package inspects

import (
	"context"
	"encoding/json"
	"github.com/jackc/pgx/v5"
	"testing"
	"wowcensus.io/go-site/internal/ingest"
	"wowcensus.io/go-site/internal/ingest/staging"
	"wowcensus.io/go-site/internal/testkit"
	"wowcensus.io/go-site/internal/worker/identity"
)

func TestResolvedInspectAndDuplicate(t *testing.T) {
	d := testkit.New(t)
	d.Exec(t, `DELETE FROM wc.feed_consumer; INSERT INTO wc.feed_consumer(name,owner,kinds) VALUES('inspect-test','grok','{inspect}')`)
	spool, err := staging.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	w := ingest.Worker{Pool: d.Pool, Spool: spool, Plans: map[string]ingest.PreparePlan{Kind: Prepare}}
	payload := []byte(`{"source":"retail","records":[{"guid":"Player-1-ABC","name":"Test","realm":"Test Realm","observerRegion":"eu","class":"DRUID","race":"Tauren","level":20,"time":1790810663,"schemaVersion":2,"spec":103,"list":[{"node":1,"spell":2,"name":"Test Talent","rank":1,"max":5}]}]}`)
	for _, id := range []string{"first", "repeat"} {
		in := staging.Submission{Source: "test", ID: id, Edition: "retail", Kind: Kind, Payload: payload}
		key, err := spool.Put(in)
		if err != nil {
			t.Fatal(err)
		}
		if err = w.Process(context.Background(), key); err != nil {
			t.Fatal(err)
		}
	}
	var resolved int64
	err = pgx.BeginFunc(context.Background(), d.Pool, func(tx pgx.Tx) error {
		ids, err := identity.ResolveCharacters(context.Background(), tx, []identity.Character{{Edition: "retail", Region: "eu", Realm: "Test Realm", Name: "Test"}})
		if err == nil {
			resolved = ids[0]
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	var id, version, rows int64
	var nodes string
	if err = d.Pool.QueryRow(context.Background(), `SELECT identity_id,nodes_json,(SELECT max(version) FROM wc.feed_pending),(SELECT count(*) FROM marketlens_import.character_inspects) FROM marketlens_import.character_inspects WHERE source_game='retail' AND identity_id=$1 ORDER BY inspected_at DESC LIMIT 1`, resolved).Scan(&id, &nodes, &version, &rows); err != nil {
		t.Fatal(err)
	}
	if id != resolved || version != 1 || rows != 1 {
		t.Fatal(id, resolved, version, rows)
	}
	var list []map[string]any
	if err = json.Unmarshal([]byte(nodes), &list); err != nil || len(list) != 1 {
		t.Fatal(nodes, err)
	}
}
