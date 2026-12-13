package ingest_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"wowcensus.io/go-site/internal/ingest"
	"wowcensus.io/go-site/internal/ingest/staging"
	"wowcensus.io/go-site/internal/testkit"
	"wowcensus.io/go-site/internal/worker/feed"
)

func setup(t *testing.T) (*testkit.DB, *ingest.Worker, staging.Submission) {
	t.Helper()
	d := testkit.New(t)
	d.Exec(t, `CREATE TABLE import_fixture(id text PRIMARY KEY,value text NOT NULL);
	 INSERT INTO wc.feed_consumer(name,owner,kinds) VALUES('import-test','codex','{character}');
	 DELETE FROM wc.feed_consumer WHERE name <> 'import-test';`)
	s, err := staging.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	in := staging.Submission{Source: "companion", ID: "receipt-1", Edition: "test", Kind: "fixture", Payload: []byte("value")}
	if _, err = s.Put(in); err != nil {
		t.Fatal(err)
	}
	w := &ingest.Worker{Pool: d.Pool, Spool: s, Adapters: map[string]ingest.Prepare{}}
	return d, w, in
}

func TestCompressedArchivePreservesCommittedReceiptAndAcknowledgement(t *testing.T) {
	d, w, in := setup(t)
	in.Payload = bytes.Repeat([]byte("retained original\n"), 1000)
	in.ID = "compressed-archive"
	if _, err := w.Spool.Put(in); err != nil {
		t.Fatal(err)
	}
	w.Adapters[in.Kind] = adapter(nil)
	ctx := context.Background()
	if err := w.Process(ctx, in.Key()); err != nil {
		t.Fatal(err)
	}
	if old, new, err := w.Spool.CompressDone(in.Key(), in.Digest()); err != nil || old <= new {
		t.Fatal(old, new, err)
	}
	if _, err := w.Spool.Put(in); err != nil {
		t.Fatal("committed duplicate", err)
	}
	w.Adapters[in.Kind] = func(context.Context, staging.Submission) (ingest.Apply, error) {
		t.Error("duplicate reparsed")
		return nil, errors.New("unexpected replay")
	}
	if err := w.Process(ctx, in.Key()); err != nil {
		t.Fatal(err)
	}
	count(t, d, "marketlens_import.ingest_receipts", 1)
	count(t, d, "marketlens_import.ingest_acknowledgements", 1)
	count(t, d, "import_fixture", 1)
}

func TestInternalSourceKeepsReceiptWithoutRemoteAcknowledgement(t *testing.T) {
	d, w, in := setup(t)
	in.Source, in.ID = "hourly-armory", "internal-1"
	if _, err := w.Spool.Put(in); err != nil {
		t.Fatal(err)
	}
	w.Adapters[in.Kind] = adapter(nil)
	ctx := context.Background()
	if err := w.Process(ctx, in.Key()); err != nil {
		t.Fatal(err)
	}
	count(t, d, "marketlens_import.ingest_receipts", 1)
	count(t, d, "marketlens_import.ingest_acknowledgements", 0)
	count(t, d, "import_fixture", 1)
	if _, err := w.Spool.Put(in); err != nil {
		t.Fatal("committed duplicate", err)
	}
	w.Adapters[in.Kind] = func(context.Context, staging.Submission) (ingest.Apply, error) {
		t.Error("duplicate reparsed")
		return nil, errors.New("unexpected replay")
	}
	if err := w.Process(ctx, in.Key()); err != nil {
		t.Fatal(err)
	}
	count(t, d, "marketlens_import.ingest_receipts", 1)
	count(t, d, "marketlens_import.ingest_acknowledgements", 0)
}

func TestHTTPAcceptanceThenAsynchronousImportAsIngestRole(t *testing.T) {
	d, w, in := setup(t)
	d.Exec(t, `GRANT SELECT,INSERT,UPDATE,DELETE ON import_fixture TO wc_ingest`)
	cfg, err := pgxpool.ParseConfig(d.URL)
	if err != nil {
		t.Fatal(err)
	}
	cfg.ConnConfig.User = "wc_ingest"
	cfg.ConnConfig.Password = ""
	cfg.MaxConns = 4
	pool, err := pgxpool.NewWithConfig(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	w.Pool = pool
	w.Adapters[in.Kind] = adapter(nil)
	// Submit a second payload using the real database-free acceptance handler.
	in.ID = "http-receipt"
	b, err := json.Marshal(in)
	if err != nil {
		t.Fatal(err)
	}
	r := httptest.NewRequest(http.MethodPost, "/v1/submissions", bytes.NewReader(b))
	r.Header.Set("Authorization", "Bearer test")
	response := httptest.NewRecorder()
	staging.Handler{Spool: w.Spool, Token: "test"}.ServeHTTP(response, r)
	if response.Code != http.StatusAccepted {
		t.Fatal(response.Code, response.Body.String())
	}
	count(t, d, "marketlens_import.ingest_receipts", 0)
	ctx, cancel := context.WithCancel(context.Background())
	ended := make(chan error, 1)
	go func() { ended <- w.Run(ctx) }()
	defer func() {
		cancel()
		if err := <-ended; err != nil && !errors.Is(err, context.Canceled) {
			t.Error(err)
		}
	}()
	deadline := time.NewTimer(5 * time.Second)
	defer deadline.Stop()
	tick := time.NewTicker(20 * time.Millisecond)
	defer tick.Stop()
	for {
		var n int
		if err = pool.QueryRow(context.Background(), `SELECT count(*) FROM marketlens_import.ingest_receipts`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		if n == 2 {
			break
		}
		select {
		case <-deadline.C:
			t.Fatal("asynchronous imports did not commit")
		case <-tick.C:
		}
	}
	count(t, d, "import_fixture", 1)
	count(t, d, "wc.feed_pending", 1)
	count(t, d, "marketlens_import.ingest_acknowledgements", 2)
}

func adapter(fail func() error) ingest.Prepare {
	return func(_ context.Context, in staging.Submission) (ingest.Apply, error) {
		return func(ctx context.Context, tx pgx.Tx) (int64, error) {
			tag, err := tx.Exec(ctx, `INSERT INTO import_fixture VALUES($1,$2) ON CONFLICT(id) DO UPDATE SET value=excluded.value WHERE import_fixture.value IS DISTINCT FROM excluded.value`, "1", string(in.Payload))
			if err != nil {
				return 0, err
			}
			if tag.RowsAffected() > 0 {
				if err = feed.Emit(ctx, tx, "character", in.Edition, []string{"1"}); err != nil {
					return 0, err
				}
			}
			if fail != nil {
				if err = fail(); err != nil {
					return 0, err
				}
			}
			return tag.RowsAffected(), nil
		}, nil
	}
}

func count(t *testing.T, d *testkit.DB, table string, want int) {
	t.Helper()
	var n int
	if err := d.Pool.QueryRow(context.Background(), "SELECT count(*) FROM "+table).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != want {
		t.Fatalf("%s count=%d want=%d", table, n, want)
	}
}

func TestCrashRollsBackDataFeedAndReceipt(t *testing.T) {
	d, w, in := setup(t)
	w.Adapters[in.Kind] = adapter(func() error { return errors.New("crash midway") })
	if err := w.Process(context.Background(), in.Key()); err == nil {
		t.Fatal("expected failure")
	}
	for _, table := range []string{"import_fixture", "wc.feed_pending", "marketlens_import.ingest_receipts", "marketlens_import.ingest_acknowledgements"} {
		count(t, d, table, 0)
	}
	if _, err := w.Spool.Read(in.Key()); err != nil {
		t.Fatal("failed submission lost:", err)
	}
	count(t, d, "marketlens_import.ingest_retry", 1)
	if err := w.Process(context.Background(), in.Key()); !errors.Is(err, ingest.ErrDeferred) {
		t.Fatalf("backoff=%v", err)
	}
	d.Exec(t, `UPDATE marketlens_import.ingest_retry SET not_before=now()-interval '1 second'`)
	w.Adapters[in.Kind] = adapter(nil)
	if err := w.Process(context.Background(), in.Key()); err != nil {
		t.Fatal(err)
	}
	for _, table := range []string{"import_fixture", "wc.feed_pending", "marketlens_import.ingest_receipts", "marketlens_import.ingest_acknowledgements"} {
		count(t, d, table, 1)
	}
	count(t, d, "marketlens_import.ingest_retry", 0)
}

func TestSimultaneousDuplicateImports(t *testing.T) {
	d, w, in := setup(t)
	w.Adapters[in.Kind] = adapter(nil)
	// Two independently accepted receipts containing the same facts are also
	// idempotent at the authoritative row guard, not just the receipt lock.
	other := in
	other.ID = "receipt-2"
	if _, err := w.Spool.Put(other); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	for _, key := range []string{in.Key(), other.Key()} {
		wg.Go(func() {
			if err := w.Process(context.Background(), key); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	count(t, d, "import_fixture", 1)
	count(t, d, "wc.feed_pending", 1)
	count(t, d, "marketlens_import.ingest_receipts", 2)
	count(t, d, "marketlens_import.ingest_acknowledgements", 2)
	var version int64
	if err := d.Pool.QueryRow(context.Background(), `SELECT version FROM wc.feed_pending`).Scan(&version); err != nil {
		t.Fatal(err)
	}
	if version != 1 {
		t.Fatalf("unchanged duplicate emitted version %d", version)
	}
}

func TestSameReceiptImportsSerialize(t *testing.T) {
	d, w, in := setup(t)
	entered, release := make(chan struct{}), make(chan struct{})
	w.Adapters[in.Kind] = adapter(func() error { close(entered); <-release; return nil })
	first := make(chan error, 1)
	go func() { first <- w.Process(context.Background(), in.Key()) }()
	select {
	case <-entered:
	case err := <-first:
		t.Fatalf("first import failed before apply: %v", err)
	}
	err := w.Process(context.Background(), in.Key())
	close(release)
	if !errors.Is(err, ingest.ErrBusy) {
		t.Errorf("concurrent same receipt=%v", err)
	}
	if err = <-first; err != nil {
		t.Fatal(err)
	}
	count(t, d, "marketlens_import.ingest_receipts", 1)
	count(t, d, "marketlens_import.ingest_acknowledgements", 1)
	count(t, d, "wc.feed_pending", 1)
}

func TestChunkCrashKeepsCheckpointWithoutFileAcknowledgement(t *testing.T) {
	d, w, in := setup(t)
	in.Kind = "chunk-test"
	if _, err := w.Spool.Put(in); err == nil {
		t.Fatal("changed adapter under same receipt must conflict")
	}
	in.ID = "chunked-receipt"
	if _, err := w.Spool.Put(in); err != nil {
		t.Fatal(err)
	}
	fail := true
	firstRuns := 0
	w.Plans = map[string]ingest.PreparePlan{in.Kind: func(context.Context, staging.Submission) ([]ingest.Apply, error) {
		return []ingest.Apply{
			func(ctx context.Context, tx pgx.Tx) (int64, error) {
				firstRuns++
				_, err := tx.Exec(ctx, `INSERT INTO import_fixture VALUES('chunk1','one')`)
				return 1, err
			},
			func(ctx context.Context, tx pgx.Tx) (int64, error) {
				if fail {
					return 0, errors.New("crash between chunks")
				}
				_, err := tx.Exec(ctx, `INSERT INTO import_fixture VALUES('chunk2','two')`)
				return 1, err
			},
		}, nil
	}}
	if err := w.Process(context.Background(), in.Key()); err == nil {
		t.Fatal("expected crash")
	}
	count(t, d, "import_fixture", 1)
	count(t, d, "marketlens_import.ingest_chunks", 1)
	count(t, d, "marketlens_import.ingest_receipts", 0)
	count(t, d, "marketlens_import.ingest_acknowledgements", 0)
	d.Exec(t, `UPDATE marketlens_import.ingest_retry SET not_before=now()-interval '1 second'`)
	fail = false
	if err := w.Process(context.Background(), in.Key()); err != nil {
		t.Fatal(err)
	}
	if firstRuns != 1 {
		t.Fatalf("completed chunk reapplied %d times", firstRuns)
	}
	count(t, d, "import_fixture", 2)
	count(t, d, "marketlens_import.ingest_receipts", 1)
	count(t, d, "marketlens_import.ingest_acknowledgements", 1)
}

func TestCommittedReceiptSurvivesMissingSpoolFinish(t *testing.T) {
	d, w, in := setup(t)
	w.Adapters[in.Kind] = adapter(nil)
	// Force finishing to fail after DB commit by making the done directory
	// unavailable. A restarted worker must use the receipt and not reapply.
	root := w.Spool.Root
	if err := os.Remove(filepath.Join(root, "done")); err != nil {
		t.Fatal(err)
	}
	if err := w.Process(context.Background(), in.Key()); err == nil {
		t.Fatal("expected finish failure")
	}
	count(t, d, "marketlens_import.ingest_receipts", 1)
	var err error
	w.Spool, err = staging.Open(root)
	if err != nil {
		t.Fatal(err)
	}
	d.Exec(t, `UPDATE marketlens_import.ingest_retry SET not_before=now()-interval '1 second'`)
	w.Adapters[in.Kind] = adapter(func() error { return errors.New("receipt must prevent reapply") })
	if err = w.Process(context.Background(), in.Key()); err != nil {
		t.Fatal(err)
	}
	count(t, d, "marketlens_import.ingest_receipts", 1)
}

func TestResumeLargeSaveChecksCommittedChunks(t *testing.T) {
	d, w, in := setup(t)
	in.ID = "resume-large"
	in.Payload = bytes.Repeat([]byte("x"), 13243507)
	if _, err := w.Spool.Put(in); err != nil {
		t.Fatal(err)
	}
	d.Exec(t, `INSERT INTO marketlens_import.ingest_chunks(submission_key,chunk_index,content_sha256,rows_changed,committed_at,plan_version)
 SELECT $1,i,$2,1,now(),2 FROM generate_series(0,153)i`, in.Key(), in.Digest())
	w.Plans = map[string]ingest.PreparePlan{in.Kind: func(context.Context, staging.Submission) ([]ingest.Apply, error) {
		p := make([]ingest.Apply, 155)
		for i := range p {
			p[i] = func(context.Context, pgx.Tx) (int64, error) {
				if i != 154 {
					t.Fatalf("replayed committed chunk %d", i)
				}
				return 1, nil
			}
		}
		return p, nil
	}}
	d.Exec(t, `UPDATE marketlens_import.ingest_chunks SET content_sha256=repeat('f',64) WHERE submission_key=$1 AND chunk_index=1`, in.Key())
	if err := w.Process(context.Background(), in.Key()); !errors.Is(err, staging.ErrConflict) {
		t.Fatal("accepted conflicting hash", err)
	}
	count(t, d, "marketlens_import.ingest_receipts", 0)
	d.Exec(t, `UPDATE marketlens_import.ingest_chunks SET content_sha256=$2 WHERE submission_key=$1 AND chunk_index=1`, in.Key(), in.Digest())
	d.Exec(t, `DELETE FROM marketlens_import.ingest_retry WHERE submission_key=$1`, in.Key())
	start := time.Now()
	if err := w.Process(context.Background(), in.Key()); err != nil {
		t.Fatal(err)
	}
	t.Logf("154 prior checkpoints plus one new chunk: %s", time.Since(start))
	count(t, d, "marketlens_import.ingest_chunks", 155)
	count(t, d, "marketlens_import.ingest_receipts", 1)
	count(t, d, "marketlens_import.ingest_acknowledgements", 1)
}
