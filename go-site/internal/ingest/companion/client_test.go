package companion

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"wowcensus.io/go-site/internal/ingest"
	"wowcensus.io/go-site/internal/ingest/bundle"
	"wowcensus.io/go-site/internal/ingest/staging"
	"wowcensus.io/go-site/internal/testkit"
)

func TestPullThenImportThenAcknowledgement(t *testing.T) {
	d := testkit.New(t)
	spool, err := staging.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	receipt := bundle.Receipt{ID: "remote-receipt", Edition: "retail", Kind: "wowcensus", SHA256: staging.Hash([]byte(sample))}
	var blob bytes.Buffer
	zw := zip.NewWriter(&blob)
	manifest, _ := json.Marshal(map[string]any{"edition": "retail", "kind": "wowcensus", "sha256": receipt.SHA256, "mode": "session"})
	for name, data := range map[string][]byte{"manifest.json": manifest, "WoWCensus.lua": []byte(sample)} {
		w, err := zw.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err = w.Write(data); err != nil {
			t.Fatal(err)
		}
	}
	if err = zw.Close(); err != nil {
		t.Fatal(err)
	}
	receipt.ZIPHash = staging.Hash(blob.Bytes())
	acks := 0
	corrupt := false
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer test" {
			t.Error("missing authorization")
		}
		switch r.URL.Path {
		case "/v1/ingest/pending":
			_ = json.NewEncoder(w).Encode(map[string]any{"receipts": []bundle.Receipt{receipt}})
		case "/v1/ingest/object/remote-receipt":
			b := blob.Bytes()
			if corrupt {
				b = []byte("corrupt")
			}
			_, _ = w.Write(b)
		case "/v1/ingest/ack":
			acks++
			var n int
			if err := d.Pool.QueryRow(context.Background(), `SELECT count(*) FROM marketlens_import.ingest_receipts`).Scan(&n); err != nil || n != 1 {
				t.Errorf("remote ack before import receipt: %d %v", n, err)
			}
			_ = json.NewEncoder(w).Encode(map[string]bool{"ok": true})
		default:
			http.NotFound(w, r)
		}
	}))
	defer api.Close()
	client := Client{API: api.URL, Token: "test"}
	keys, err := client.Pull(context.Background(), spool, 20)
	if err != nil {
		t.Fatal(err)
	}
	if len(keys) != 1 || acks != 0 {
		t.Fatal(keys, acks)
	}
	if err = client.DeliverAcknowledgements(context.Background(), d.Pool, 20); err != nil {
		t.Fatal(err)
	}
	if acks != 0 {
		t.Fatal("acknowledged staged upload")
	}
	worker := &ingest.Worker{Pool: d.Pool, Spool: spool, Plans: map[string]ingest.PreparePlan{Kind: Prepare}}
	if err = worker.Process(context.Background(), keys[0]); err != nil {
		t.Fatal(err)
	}
	if err = client.DeliverAcknowledgements(context.Background(), d.Pool, 20); err != nil {
		t.Fatal(err)
	}
	if err = client.DeliverAcknowledgements(context.Background(), d.Pool, 20); err != nil {
		t.Fatal(err)
	}
	if acks != 1 {
		t.Fatal("ack delivery not idempotent", acks)
	}
	corrupt = true
	if _, err = client.Pull(context.Background(), spool, 20); err == nil {
		t.Fatal("accepted corrupted bundle")
	}
	if acks != 1 {
		t.Fatal("corruption acknowledged")
	}
}
