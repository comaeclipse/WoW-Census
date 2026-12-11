package companion

import (
	"context"
	"testing"
	"wowcensus.io/go-site/internal/ingest"
	"wowcensus.io/go-site/internal/ingest/staging"
	"wowcensus.io/go-site/internal/testkit"
)

func TestMarketAndRowScanReceipt(t *testing.T) {
	d := testkit.New(t)
	d.Exec(t, `DELETE FROM wc.feed_consumer;INSERT INTO wc.feed_consumer(name,owner,kinds) VALUES('market-test','grok','{auction_item,auction_house,collection}')`)
	spool, err := staging.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	w := ingest.Worker{Pool: d.Pool, Spool: spool, Plans: map[string]ingest.PreparePlan{Kind: Prepare}}
	body := []byte(`WoWCensusDB={realms={["eu:retail:Test Realm-Alliance"]={identity={region="eu",game="retail",regionID=3,realmName="Test Realm",faction="Alliance"},itemsPacked="ML1\n900011\tItem\t\tTest\t\t\t1794000000,5,2,1,10,20,18,100\n",rowScans={{t=1794000000,mode="getAll",data="MLR1\n900011\t2:100:3*2\n"}}}}}`)
	var first int64
	for _, id := range []string{"first", "again"} {
		in := staging.Submission{Source: "market", ID: id, Edition: "retail", Kind: Kind, Payload: body}
		key, err := spool.Put(in)
		if err != nil {
			t.Fatal(err)
		}
		if err = w.Process(context.Background(), key); err != nil {
			t.Fatal(err)
		}
		var snapshots, scans, completed, version int64
		if err = d.Pool.QueryRow(context.Background(), `SELECT (SELECT count(*) FROM marketlens_import.local_auction_snapshots),(SELECT count(*) FROM marketlens_import.auction_scan_rows),(SELECT count(*) FROM marketlens_import.ingest_row_scan_state WHERE completed),(SELECT sum(version) FROM wc.feed_pending)`).Scan(&snapshots, &scans, &completed, &version); err != nil {
			t.Fatal(err)
		}
		if snapshots != 1 || scans != 1 || completed != 1 {
			t.Fatal(snapshots, scans, completed)
		}
		if first != 0 && version != first {
			t.Fatal("duplicate emitted", version, first)
		}
		first = version
	}
}
