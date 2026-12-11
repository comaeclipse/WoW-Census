package dungeons

import (
	"context"
	"testing"
	"wowcensus.io/go-site/internal/ingest"
	"wowcensus.io/go-site/internal/ingest/staging"
	"wowcensus.io/go-site/internal/testkit"
)

func TestRunAndLootDuplicate(t *testing.T) {
	d := testkit.New(t)
	d.Exec(t, `DELETE FROM wc.feed_consumer;INSERT INTO wc.feed_consumer(name,owner,kinds) VALUES('run-test','grok','{dungeon_run}')`)
	spool, err := staging.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	w := ingest.Worker{Pool: d.Pool, Spool: spool, Plans: map[string]ingest.PreparePlan{Kind: Prepare}}
	raw := []byte(`DungeonJournal={character="Private Hero",realm="Realm",characterData={runLog={runs={{dungeon="Dungeon",created=1794000000,lastSeen=1794000100,deaths=1,exits={{why="released"}},kills={{t=1794000050,b="Boss",m="Mob",loot={{id=123,count=2,link="|cnIQ3:|Hitem:123:0|h[Item]|h"}}}}}}}}}`)
	var version int64
	for _, id := range []string{"first", "duplicate"} {
		in := staging.Submission{Source: "fixture", ID: id, Edition: "forever", AccountID: "install", Kind: Kind, Payload: raw}
		key, err := spool.Put(in)
		if err != nil {
			t.Fatal(err)
		}
		if err = w.Process(context.Background(), key); err != nil {
			t.Fatal(err)
		}
		var runs, kills, loot, v int64
		if err = d.Pool.QueryRow(context.Background(), `SELECT (SELECT count(*) FROM marketlens_import.dungeon_runs),(SELECT count(*) FROM marketlens_import.dungeon_run_kills),(SELECT count(*) FROM marketlens_import.dungeon_run_loot),(SELECT sum(version) FROM wc.feed_pending)`).Scan(&runs, &kills, &loot, &v); err != nil || runs != 1 || kills != 1 || loot != 1 {
			t.Fatal(runs, kills, loot, err)
		}
		if version != 0 && v != version {
			t.Fatal("duplicate emitted", v, version)
		}
		version = v
	}
}
