package jobs

import (
	"context"
	"github.com/jackc/pgx/v5"
	"testing"
	"wowcensus.io/go-site/internal/ingest"
	"wowcensus.io/go-site/internal/ingest/staging"
	"wowcensus.io/go-site/internal/testkit"
)

func TestProducerDoesNotFailWhenDrainOwnsStagedImport(t *testing.T) {
	d := testkit.New(t)
	spool, err := staging.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	in := staging.Submission{Source: "fixture", ID: "producer-and-drain", Edition: "retail", Kind: "fixture", Payload: []byte("facts")}
	if _, err = spool.Put(in); err != nil {
		t.Fatal(err)
	}
	entered, release := make(chan struct{}), make(chan struct{})
	worker := &ingest.Worker{Pool: d.Pool, Spool: spool, Adapters: map[string]ingest.Prepare{"fixture": func(context.Context, staging.Submission) (ingest.Apply, error) {
		return func(context.Context, pgx.Tx) (int64, error) { close(entered); <-release; return 1, nil }, nil
	}}}
	result := make(chan error, 1)
	go func() { result <- worker.Process(context.Background(), in.Key()) }()
	<-entered
	runner := &Runner{Worker: worker}
	err = runner.processStaged(context.Background(), in.Key())
	close(release)
	if err != nil {
		t.Fatal("producer failed on ordinary import ownership", err)
	}
	if err = <-result; err != nil {
		t.Fatal(err)
	}
	if runner.Rows != 0 {
		t.Fatal("producer counted an uncommitted receipt", runner.Rows)
	}
	var n int
	if err = d.Pool.QueryRow(context.Background(), `SELECT count(*) FROM marketlens_import.ingest_receipts`).Scan(&n); err != nil || n != 1 {
		t.Fatal(n, err)
	}
}
