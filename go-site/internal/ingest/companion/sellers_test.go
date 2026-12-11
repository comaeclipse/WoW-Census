package companion

import (
	"context"
	"testing"
	"wowcensus.io/go-site/internal/ingest"
	"wowcensus.io/go-site/internal/ingest/staging"
	"wowcensus.io/go-site/internal/testkit"
)

func TestSellerRowsAndTypedHistoryMatchSource(t *testing.T) {
	d := testkit.New(t)
	ctx := context.Background()
	spool, e := staging.Open(t.TempDir())
	if e != nil {
		t.Fatal(e)
	}
	w := ingest.Worker{Pool: d.Pool, Spool: spool, Plans: map[string]ingest.PreparePlan{Kind: Prepare}}
	raw := []byte(`WoWCensusDB={realms={["eu:retail:Test Realm-Alliance"]={identity={region="eu",game="retail",regionID=3,realmName="Test Realm",faction="Alliance"},lastSellerScanStats={ownerCoverage=0.625},sellers={["Hero-Test Realm"]={firstSeen=1794000000,lastSeen=1794001000,seenCount=2,listings={["1"]={q=2,l=10},["2"]={q=3,l=20}},hist={{t=1794001000,items=2,qty=5,value=80}}}}}}}`)
	for _, id := range []string{"first", "duplicate"} {
		key, e := spool.Put(staging.Submission{Source: "fixture", ID: id, Edition: "retail", Kind: Kind, Payload: raw})
		if e != nil {
			t.Fatal(e)
		}
		if e = w.Process(ctx, key); e != nil {
			t.Fatal(e)
		}
	}
	var qty, value, typedQty, typedValue int64
	var coverage float64
	if e = d.Pool.QueryRow(ctx, `SELECT qty,value FROM marketlens_import.sellers`).Scan(&qty, &value); e != nil || qty != 5 || value != 80 {
		t.Fatal(qty, value, e)
	}
	if e = d.Pool.QueryRow(ctx, `SELECT quantity,value FROM marketlens_import.ingest_seller_history WHERE quantity IS NOT NULL`).Scan(&typedQty, &typedValue); e != nil || typedQty != 5 || typedValue != 80 {
		t.Fatal(typedQty, typedValue, e)
	}
	if e = d.Pool.QueryRow(ctx, `SELECT owner_coverage FROM marketlens_import.ingest_seller_scan_metadata`).Scan(&coverage); e != nil || coverage != 0.625 {
		t.Fatal(coverage, e)
	}
}
