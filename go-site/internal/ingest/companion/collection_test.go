package companion

import (
	"context"
	"testing"
	"wowcensus.io/go-site/internal/ingest"
	"wowcensus.io/go-site/internal/ingest/staging"
	"wowcensus.io/go-site/internal/testkit"
)

func TestZeroResultQueryEmitsCollectionOnlyOnce(t *testing.T) {
	d := testkit.New(t)
	d.Exec(t, `INSERT INTO wc.feed_consumer(name,owner,kinds) VALUES('collections','claude','{collection,character}')`)
	spool, err := staging.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	w := ingest.Worker{Pool: d.Pool, Spool: spool, Plans: map[string]ingest.PreparePlan{Kind: Prepare}}
	body := `WoWCensusDB={realms={["eu:retail:Test Realm-Alliance"]={identity={region="eu",regionID=3,game="retail",realmID=7,realmName="Test Realm",realmNormalized="TestRealm",faction="Alliance"},population={samples={{t=1794000000,observed=0,total=0}},sweeps={one={startedAt=1794000000,status="complete",queries={{t=1794000000,observed=0,total=0}}}}}}}}`
	var version int64
	for _, id := range []string{"zero", "retry"} {
		in := staging.Submission{Source: "companion", ID: id, Edition: "retail", Kind: Kind, Payload: []byte(body)}
		if _, err = spool.Put(in); err != nil {
			t.Fatal(err)
		}
		if err = w.Process(context.Background(), in.Key()); err != nil {
			t.Fatal(err)
		}
		var current int64
		if err = d.Pool.QueryRow(context.Background(), `SELECT version FROM wc.feed_pending WHERE kind='collection' AND edition='retail' AND key='realm:eu:retail:Test Realm-Alliance'`).Scan(&current); err != nil {
			t.Fatal(err)
		}
		if version != 0 && version != current {
			t.Fatal("unchanged retry emitted collection", version, current)
		}
		version = current
	}
	var n int
	if err = d.Pool.QueryRow(context.Background(), `SELECT count(*) FROM wc.feed_pending WHERE kind='character'`).Scan(&n); err != nil || n != 0 {
		t.Fatal(n, err)
	}
}
