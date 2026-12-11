package auctions

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"
	"time"
	"wowcensus.io/go-site/internal/ingest"
	"wowcensus.io/go-site/internal/ingest/staging"
	"wowcensus.io/go-site/internal/testkit"
)

func TestAuctionSourceObservationsAndUnchangedReplay(t *testing.T) {
	d := testkit.New(t)
	d.Exec(t, `INSERT INTO wc.feed_consumer(name,owner,kinds) VALUES('auction-test','grok','{auction_item,auction_house,collection}')`)
	spool, err := staging.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	raw := []byte(`{ "auctions": [{"item":{"id":1},"quantity":2,"unit_price":11},{"item":{"id":1},"quantity":3,"buyout":60},{"item":{"id":2,"pet_species_id":5},"quantity":1,"buyout":99},{"item":{"id":3},"quantity":0,"buyout":2}] }`)
	c := Capture{Source: "retail", Region: "us", Game: "realm:us:retail:Test", House: 42, Responses: []Response{{Body: raw, LastModified: time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC).Format(http.TimeFormat)}}}
	b, _ := json.Marshal(c)
	in := staging.Submission{Source: "daily-auctions", ID: "one", Edition: "retail", Kind: Kind, Payload: b}
	w := ingest.Worker{Pool: d.Pool, Spool: spool, Plans: map[string]ingest.PreparePlan{Kind: Prepare}}
	var version int64
	for _, id := range []string{"one", "retry"} {
		in.ID = id
		if _, err = spool.Put(in); err != nil {
			t.Fatal(err)
		}
		if err = w.Process(context.Background(), in.Key()); err != nil {
			t.Fatal(err)
		}
		var v int64
		if err = d.Pool.QueryRow(context.Background(), `SELECT sum(version) FROM wc.feed_pending`).Scan(&v); err != nil {
			t.Fatal(err)
		}
		if version != 0 && version != v {
			t.Fatal("unchanged auction re-emitted")
		}
		version = v
	}
	var quantity, count, lowest, med, average int64
	var hash string
	if err = d.Pool.QueryRow(context.Background(), `SELECT quantity,auctions,lowest,median,weighted_average,source_sha256 FROM marketlens_import.local_auction_snapshots`).Scan(&quantity, &count, &lowest, &med, &average, &hash); err != nil {
		t.Fatal(err)
	}
	if quantity != 5 || count != 2 || lowest != 11 || med != 20 || average != 16 || hash != staging.Hash(raw) {
		t.Fatal(quantity, count, lowest, med, average, hash)
	}
	// Price history is now an explicit ingest-owned live-writer requirement; current items remain serving-owned.
	var derived bool
	if err = d.Pool.QueryRow(context.Background(), `SELECT to_regclass('marketlens_import.items') IS NOT NULL`).Scan(&derived); err != nil || derived {
		t.Fatal(derived, err)
	}
	var mv, asp, q int64
	if err = d.Pool.QueryRow(context.Background(), `SELECT mv,asp,q FROM marketlens_import.history`).Scan(&mv, &asp, &q); err != nil || mv != 82 || asp != 16 || q != 5 {
		t.Fatal(mv, asp, q, err)
	}
}

func TestMissingSnapshotTimeRetainsSubmission(t *testing.T) {
	in := staging.Submission{Edition: "retail"}
	in.Payload, _ = json.Marshal(Capture{Source: "retail", Region: "us", Game: "realm:us:retail:Test", Responses: []Response{{Body: []byte(`{"auctions":[]}`)}}})
	if _, err := Prepare(context.Background(), in); err == nil {
		t.Fatal("invented an API capture timestamp")
	}
}
