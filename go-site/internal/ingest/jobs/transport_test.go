package jobs

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"
	"wowcensus.io/go-site/internal/ingest"
	"wowcensus.io/go-site/internal/ingest/companion"
	"wowcensus.io/go-site/internal/ingest/staging"
	"wowcensus.io/go-site/internal/testkit"
	"wowcensus.io/go-site/internal/worker/sched"
)

func TestTransportJobsDisabledAckGatePruneAndSubscriberGuard(t *testing.T) {
	d := testkit.New(t)
	ctx := context.Background()
	spool, e := staging.Open(t.TempDir())
	if e != nil {
		t.Fatal(e)
	}
	calls := 0
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		json.NewEncoder(w).Encode(map[string]any{"receipts": []any{}})
	}))
	defer api.Close()
	s := Schedule{Worker: &ingest.Worker{Pool: d.Pool, Spool: spool}, Companion: func() (*companion.Client, error) { return &companion.Client{API: api.URL, Token: "test"}, nil }, Limit: 20}
	jobs := s.Jobs()
	lookup := map[string]sched.Job{}
	names := make([]string, 0, len(jobs))
	for _, j := range jobs {
		lookup[j.Name] = j
		names = append(names, j.Name)
	}
	var disabled int
	if e = d.Pool.QueryRow(ctx, `SELECT count(*) FROM wc.job WHERE owner='codex' AND enabled=false AND name=ANY($1)`, names).Scan(&disabled); e != nil || disabled != len(jobs) {
		t.Fatal(disabled, e)
	}
	if n, e := lookup["companion_pull"].Run(ctx, d.Pool); e != nil || n != 0 || calls != 2 {
		t.Fatal(n, calls, e)
	}
	if _, e := lookup["companion_ack"].Run(ctx, d.Pool); e == nil || calls != 2 {
		t.Fatal("ungated acknowledgement", calls, e)
	}
	in := staging.Submission{Source: "companion", ID: "retention", Edition: "retail", Kind: "fixture", Payload: []byte("source")}
	key, e := spool.Put(in)
	if e != nil {
		t.Fatal(e)
	}
	if e = spool.Finish(key); e != nil {
		t.Fatal(e)
	}
	old := time.Now().Add(-15 * 24 * time.Hour)
	if e = os.Chtimes(filepath.Join(spool.Root, "done", key+".json"), old, old); e != nil {
		t.Fatal(e)
	}
	d.Exec(t, `INSERT INTO marketlens_import.ingest_receipts(submission_key,source,source_receipt_id,source_game,adapter,content_sha256,rows_changed,imported_at) VALUES($1,'companion','retention','retail','fixture',$2,0,$3)`, key, in.Digest(), old)
	d.Exec(t, `INSERT INTO marketlens_import.ingest_acknowledgements(submission_key,source,source_receipt_id) VALUES($1,'companion','retention')`, key)
	if n, e := lookup["ingest_prune"].Run(ctx, d.Pool); e != nil || n != 0 {
		t.Fatal("pruned before remote ack", n, e)
	}
	d.Exec(t, `UPDATE marketlens_import.ingest_acknowledgements SET sent_at=now() WHERE submission_key=$1`, key)
	if n, e := lookup["ingest_prune"].Run(ctx, d.Pool); e != nil || n != 1 {
		t.Fatal(n, e)
	}
	if _, e = spool.ReadDone(key); !os.IsNotExist(e) {
		t.Fatal("committed archive retained", e)
	}
	// A subscriber refusal must run before any external call, irrespective of enabled flags.
	d.Exec(t, `CREATE OR REPLACE FUNCTION marketlens_import.ingest_assert_single_writer() RETURNS void LANGUAGE plpgsql AS $$BEGIN RAISE EXCEPTION 'subscriber active';END$$`)
	if _, e := lookup["companion_pull"].Run(ctx, d.Pool); e == nil || calls != 2 {
		t.Fatal("subscriber wrote or fetched", calls, e)
	}
}
