package ingest_test

import (
	"context"
	"errors"
	"testing"

	"wowcensus.io/go-site/internal/ingest"
	"wowcensus.io/go-site/internal/ingest/staging"
)

func TestPermanentSourceErrorRetainedWithoutAcknowledgement(t *testing.T) {
	d, w, in := setup(t)
	calls := 0
	w.Adapters[in.Kind] = func(context.Context, staging.Submission) (ingest.Apply, error) {
		calls++
		return nil, ingest.Permanent("missing source region")
	}
	if err := w.Process(context.Background(), in.Key()); err == nil {
		t.Fatal("invalid source imported")
	}
	for range 3 {
		if err := w.Process(context.Background(), in.Key()); !errors.Is(err, ingest.ErrQuarantined) {
			t.Fatalf("quarantine: %v", err)
		}
	}
	if calls != 1 {
		t.Fatalf("reparsed quarantined payload %d times", calls)
	}
	count(t, d, "marketlens_import.ingest_alert", 1)
	count(t, d, "marketlens_import.ingest_receipts", 0)
	count(t, d, "marketlens_import.ingest_acknowledgements", 0)
	if _, err := w.Spool.Read(in.Key()); err != nil {
		t.Fatal("lost retained source", err)
	}
	// An explicit operator release permits retry; ordinary passage of time does not.
	d.Exec(t, `UPDATE marketlens_import.ingest_retry SET quarantined_at=NULL,not_before=now()-interval '1 second'`)
	w.Adapters[in.Kind] = adapter(nil)
	if err := w.Process(context.Background(), in.Key()); err != nil {
		t.Fatal(err)
	}
	count(t, d, "marketlens_import.ingest_alert", 0)
	count(t, d, "marketlens_import.ingest_receipts", 1)
}
