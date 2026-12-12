package jobs

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"wowcensus.io/go-site/internal/ingest"
	"wowcensus.io/go-site/internal/ingest/auctions"
	"wowcensus.io/go-site/internal/ingest/blizzard"
	"wowcensus.io/go-site/internal/ingest/staging"
	"wowcensus.io/go-site/internal/testkit"
	"wowcensus.io/go-site/internal/worker/sched"
)

type auctionAPI struct {
	mu        sync.Mutex
	responses map[string]blizzard.Response
	calls     map[string]int
}

func (a *auctionAPI) Get(_ context.Context, url string) (blizzard.Response, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.calls[url]++
	if r, ok := a.responses[url]; ok {
		return r, nil
	}
	return blizzard.Response{Status: 404, Body: []byte(`{}`), Header: http.Header{}}, nil
}

func (a *auctionAPI) set(path, namespace, body string, modified time.Time) {
	h := http.Header{}
	if !modified.IsZero() {
		h.Set("Last-Modified", modified.UTC().Format(http.TimeFormat))
	}
	a.responses[dataURL("us", namespace, path)] = blizzard.Response{Status: 200, Body: []byte(body), Header: h}
}

func (a *auctionAPI) count(fragment string) int {
	a.mu.Lock()
	defer a.mu.Unlock()
	n := 0
	for url, c := range a.calls {
		if strings.Contains(url, fragment) {
			n += c
		}
	}
	return n
}

func auctionDoc(items, base int) string {
	var b strings.Builder
	b.WriteString(`{"auctions":[`)
	for i := 1; i <= items; i++ {
		if i > 1 {
			b.WriteByte(',')
		}
		fmt.Fprintf(&b, `{"item":{"id":%d},"quantity":%d,"unit_price":%d}`, i, 1+i%3, base+i)
	}
	b.WriteString(`]}`)
	return b.String()
}

func auctionCount(t *testing.T, d *testkit.DB, sql string, args ...any) int64 {
	t.Helper()
	var n int64
	if err := d.Pool.QueryRow(context.Background(), sql, args...).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// The cursor is durable: a run stopped by a guard resumes with the next house
// (no refetch of finished houses), an interrupted snapshot resumes its
// remaining chunks, unchanged snapshots write nothing, nothing-due runs make no
// request, and one failing house does not stop the others.
func TestAuctionCursorBoundedAndResumable(t *testing.T) {
	d := testkit.New(t)
	ctx := context.Background()
	spool, err := staging.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	w := &ingest.Worker{Pool: d.Pool, Spool: spool, Plans: map[string]ingest.PreparePlan{auctions.Kind: auctions.Prepare}}
	t1 := time.Now().Add(-2 * time.Hour).Truncate(time.Second)
	api := &auctionAPI{responses: map[string]blizzard.Response{}, calls: map[string]int{}}
	api.set("connected-realm/index", "dynamic", `{"connected_realms":[{"href":"https://us.api.blizzard.com/data/wow/connected-realm/11?namespace=dynamic-us"},{"href":"https://us.api.blizzard.com/data/wow/connected-realm/12?namespace=dynamic-us"},{"href":"https://us.api.blizzard.com/data/wow/connected-realm/13?namespace=dynamic-us"}]}`, time.Time{})
	for _, id := range []int{11, 12, 13} {
		api.set(fmt.Sprintf("connected-realm/%d", id), "dynamic", fmt.Sprintf(`{"realms":[{"name":"Realm %d"},{"name":"Other %d"}]}`, id, id), time.Time{})
	}
	api.set("auctions/commodities", "dynamic", auctionDoc(5, 100), t1)
	api.set("connected-realm/11/auctions", "dynamic", auctionDoc(250, 1000), t1)
	api.set("connected-realm/12/auctions", "dynamic", auctionDoc(40, 2000), t1)
	api.set("connected-realm/13/auctions", "dynamic", auctionDoc(30, 3000), t1)
	// Forever: one listed, known house with its commodities document.
	api.set("ruleset/1/auctions/", "dynamic-forever", `{"auctions":[{"id":110}]}`, time.Time{})
	api.set("ruleset/1/auctions/110", "dynamic-forever", auctionDoc(12, 50), t1)
	api.set("ruleset/1/auctions/110/commodities", "dynamic-forever", auctionDoc(3, 70), t1)

	guardCalls, refuseAfter := 0, -1
	r := Runner{Worker: w, API: api, Guard: func(context.Context) error {
		guardCalls++
		if refuseAfter >= 0 && guardCalls > refuseAfter {
			return errors.New("job disk guard: fewer than 12 GiB free")
		}
		return nil
	}}
	sources, regions := []string{"retail", "forever"}, []string{"us"}

	// Run 1: the guard refuses part-way. The run is deferred, not failed, and
	// keeps what it finished.
	refuseAfter = 6
	err = r.Auctions(ctx, sources, regions, 100)
	if !errors.Is(err, sched.ErrDeferred) {
		t.Fatalf("run 1: want ErrDeferred, got %v", err)
	}
	done1 := auctionCount(t, d, `SELECT count(*) FROM marketlens_import.ingest_auction_cursor WHERE last_ok_at IS NOT NULL`)
	if done1 == 0 || done1 >= 5 {
		t.Fatalf("run 1 finished %d houses, want a partial run", done1)
	}
	fetched := map[string]int{}
	for _, p := range []string{"auctions/commodities", "connected-realm/11/auctions", "connected-realm/12/auctions", "connected-realm/13/auctions", "ruleset/1/auctions/110?"} {
		fetched[p] = api.count(p)
	}

	// Run 2: resumes; finished houses are not fetched again.
	refuseAfter = -1
	if err = r.Auctions(ctx, sources, regions, 100); err != nil {
		t.Fatal(err)
	}
	if n := auctionCount(t, d, `SELECT count(*) FROM marketlens_import.ingest_auction_cursor WHERE last_ok_at IS NOT NULL AND NOT retired`); n != 5 {
		t.Fatalf("run 2: %d houses done, want 5", n)
	}
	for p, before := range fetched {
		if before > 0 && api.count(p) != before {
			t.Fatalf("finished house %s fetched again (%d -> %d)", p, before, api.count(p))
		}
	}
	if n := api.count("connected-realm/11?"); n != 1 {
		t.Fatalf("members fetched %d times", n)
	}
	rows := auctionCount(t, d, `SELECT count(*) FROM marketlens_import.local_auction_snapshots`)
	if rows != 5+250+40+30+12+3-3 { // forever's two documents share item ids 1..3
		t.Fatalf("snapshot rows = %d", rows)
	}
	if n := auctionCount(t, d, `SELECT count(*) FROM marketlens_import.local_auction_snapshots WHERE game='realm:us:retail:Realm 11'`); n != 250 {
		t.Fatalf("realm 11 rows = %d", n)
	}

	// Run 3: nothing is due, so no request and no write.
	calls := api.count("")
	if err = r.Auctions(ctx, sources, regions, 100); err != nil {
		t.Fatal(err)
	}
	if api.count("") != calls {
		t.Fatal("a run with nothing due made API requests")
	}

	// Run 4: everything due again but Blizzard serves the same snapshots:
	// no receipt, no row, no cursor rewrite beyond the timestamps.
	receipts := auctionCount(t, d, `SELECT count(*) FROM marketlens_import.ingest_receipts`)
	d.Exec(t, `UPDATE marketlens_import.ingest_auction_cursor SET next_due='-infinity'`)
	if err = r.Auctions(ctx, sources, regions, 100); err != nil {
		t.Fatal(err)
	}
	if auctionCount(t, d, `SELECT count(*) FROM marketlens_import.ingest_receipts`) != receipts || auctionCount(t, d, `SELECT count(*) FROM marketlens_import.local_auction_snapshots`) != rows {
		t.Fatal("unchanged snapshots were imported again")
	}
	if n := auctionCount(t, d, `SELECT count(*) FROM marketlens_import.ingest_auction_cursor WHERE next_due<=now()`); n != 0 {
		t.Fatalf("%d unchanged houses left due", n)
	}

	// Run 5: a new snapshot for realm 11 is interrupted after its first chunk
	// (import backpressure), then resumed from the staged key without
	// refetching; realm 12 fails with HTTP 500 and does not stop realm 13.
	t2 := t1.Add(time.Hour)
	api.set("connected-realm/11/auctions", "dynamic", auctionDoc(250, 5000), t2)
	api.responses[dataURL("us", "dynamic", "connected-realm/12/auctions")] = blizzard.Response{Status: 500, Body: []byte(`{}`), Header: http.Header{}}
	api.set("connected-realm/13/auctions", "dynamic", auctionDoc(30, 6000), t2)
	d.Exec(t, `UPDATE marketlens_import.ingest_auction_cursor SET next_due='-infinity' WHERE house_id IN (11,12,13)`)
	chunks := 0
	w.Guard = func(context.Context) error {
		chunks++
		if chunks == 3 { // Process's own check, chunk 0, then refuse chunk 1
			return errors.New("feed backlog")
		}
		return nil
	}
	err = r.Auctions(ctx, sources, regions, 100)
	if !errors.Is(err, sched.ErrDeferred) {
		t.Fatalf("run 5: want ErrDeferred, got %v", err)
	}
	var pending string
	if err = d.Pool.QueryRow(ctx, `SELECT pending_key FROM marketlens_import.ingest_auction_cursor WHERE house_id=11`).Scan(&pending); err != nil {
		t.Fatal(err)
	}
	if n := auctionCount(t, d, `SELECT count(*) FROM marketlens_import.ingest_chunks WHERE submission_key=$1`, pending); n != 1 {
		t.Fatalf("interrupted import committed %d chunks, want 1", n)
	}
	fetched11 := api.count("connected-realm/11/auctions")
	w.Guard = nil
	err = r.Auctions(ctx, sources, regions, 100)
	if err == nil || !strings.Contains(err.Error(), "1 auction house(s) failed") {
		t.Fatalf("run 6: want one failed house, got %v", err)
	}
	if api.count("connected-realm/11/auctions") != fetched11 {
		t.Fatal("interrupted snapshot was fetched again instead of resumed")
	}
	if n := auctionCount(t, d, `SELECT count(*) FROM marketlens_import.ingest_chunks WHERE submission_key=$1`, pending); n != 4 {
		t.Fatalf("resumed import has %d chunks, want 4", n)
	}
	if n := auctionCount(t, d, `SELECT count(*) FROM marketlens_import.ingest_receipts WHERE submission_key=$1`, pending); n != 1 {
		t.Fatal("resumed import has no receipt")
	}
	if n := auctionCount(t, d, `SELECT count(*) FROM marketlens_import.local_auction_snapshots WHERE game='realm:us:retail:Realm 13' AND captured_at=$1`, t2.Unix()); n != 30 {
		t.Fatalf("realm 13 after a failing neighbour: %d rows", n)
	}
	var failures int
	var due time.Time
	if err = d.Pool.QueryRow(ctx, `SELECT failures,next_due FROM marketlens_import.ingest_auction_cursor WHERE house_id=12`).Scan(&failures, &due); err != nil || failures != 1 || !due.After(time.Now()) {
		t.Fatal(failures, due, err)
	}
	if n := auctionCount(t, d, `SELECT count(*) FROM marketlens_import.local_auction_snapshots WHERE game='realm:us:retail:Realm 11' AND captured_at=$1`, t2.Unix()); n != 250 {
		t.Fatalf("realm 11 new snapshot rows = %d", n)
	}
}
