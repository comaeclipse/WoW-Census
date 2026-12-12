package auctions

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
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

// A capture above InlineDocuments stores a reference to its byte-exact spool
// submission instead of parsing the bodies into jsonb in the final chunk; a
// small capture still stores its documents inline.
func TestLargeCaptureStoresDocumentReference(t *testing.T) {
	d := testkit.New(t)
	ctx := context.Background()
	spool, err := staging.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	w := ingest.Worker{Pool: d.Pool, Spool: spool, Plans: map[string]ingest.PreparePlan{Kind: Prepare}}
	at := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC).Format(http.TimeFormat)
	small := []byte(`{"auctions":[{"item":{"id":7},"quantity":1,"unit_price":5}]}`)
	large := []byte(`{"auctions":[{"item":{"id":7},"quantity":2,"unit_price":6}]` + strings.Repeat(" ", InlineDocuments) + `}`)
	for i, body := range [][]byte{small, large} {
		game := fmt.Sprintf("realm:us:retail:Test%d", i)
		b, _ := json.Marshal(Capture{Source: "retail", Region: "us", Game: game, House: int64(40 + i), Responses: []Response{{Body: body, LastModified: at}}})
		in := staging.Submission{Source: "daily-auctions", ID: game, Edition: "retail", Kind: Kind, Payload: b}
		if _, err = spool.Put(in); err != nil {
			t.Fatal(err)
		}
		if err = w.Process(ctx, in.Key()); err != nil {
			t.Fatal(err)
		}
		var stored, key, hash string
		var docs, size int
		if err = d.Pool.QueryRow(ctx, `SELECT coalesce(documents->>'stored',''),coalesce(documents->>'submission_key',''),
		 coalesce(documents->'documents'->0->>'sha256',''),coalesce((documents->'documents'->0->>'bytes')::int,0),
		 CASE jsonb_typeof(documents) WHEN 'array' THEN jsonb_array_length(documents) ELSE jsonb_array_length(documents->'documents') END
		 FROM marketlens_import.ingest_auction_documents WHERE game=$1`, game).Scan(&stored, &key, &hash, &size, &docs); err != nil {
			t.Fatal(err)
		}
		if i == 0 && (stored != "" || docs != 1) {
			t.Fatalf("small capture: stored=%q docs=%d", stored, docs)
		}
		if i == 1 && (stored != "spool" || key != in.Key() || hash != staging.Hash(body) || size != len(body) || docs != 1) {
			t.Fatalf("large capture: stored=%q key=%q hash=%q size=%d docs=%d", stored, key, hash, size, docs)
		}
		var n int
		if err = d.Pool.QueryRow(ctx, `SELECT count(*) FROM marketlens_import.local_auction_snapshots WHERE game=$1`, game).Scan(&n); err != nil || n != 1 {
			t.Fatal(n, err)
		}
	}
}
