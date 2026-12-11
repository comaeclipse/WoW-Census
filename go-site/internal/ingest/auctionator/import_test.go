package auctionator

import (
	"context"
	"testing"
	"time"
	"wowcensus.io/go-site/internal/ingest"
	"wowcensus.io/go-site/internal/ingest/staging"
	"wowcensus.io/go-site/internal/testkit"
)

func TestPriceChronologyAndDuplicate(t *testing.T) {
	d := testkit.New(t)
	d.Exec(t, `DELETE FROM wc.feed_consumer;INSERT INTO wc.feed_consumer(name,owner,kinds) VALUES('price-test','grok','{auction_item}')`)
	spool, err := staging.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	w := ingest.Worker{Pool: d.Pool, Spool: spool, Plans: map[string]ingest.PreparePlan{Kind: Prepare}}
	at := time.Date(2026, 12, 10, 22, 0, 0, 0, time.UTC)
	body := []byte(`AuctionatorPrices={["PvP Alliance"]={["123"]={h={["1"]=100},l={["1"]=50},a={["1"]=3}}}}`)
	for _, id := range []string{"first", "repeat", "older"} {
		in := staging.Submission{Source: "fixture", ID: id, Edition: "forever", Kind: Kind, Region: "us", AccountID: "one", UploadedAt: at, Payload: body}
		if id == "older" {
			in.UploadedAt = at.Add(-time.Hour)
			in.Payload = []byte(`AuctionatorPrices={["PvP Alliance"]={["123"]={h={["1"]=200},l={["1"]=20}}}}`)
		}
		key, err := spool.Put(in)
		if err != nil {
			t.Fatal(err)
		}
		if err = w.Process(context.Background(), key); err != nil {
			t.Fatal(err)
		}
	}
	var low, high, version int64
	if err = d.Pool.QueryRow(context.Background(), `SELECT low_unit,high_unit,(SELECT sum(version) FROM wc.feed_pending) FROM marketlens_import.auctionator_price_days`).Scan(&low, &high, &version); err != nil || low != 50 || high != 100 || version != 1 {
		t.Fatal(low, high, version, err)
	}
	if _, err = Prepare(context.Background(), staging.Submission{Edition: "forever", AccountID: "one", Payload: body}); err == nil {
		t.Fatal("accepted absent region provenance")
	}
}
