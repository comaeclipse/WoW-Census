package companion

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"wowcensus.io/go-site/internal/ingest/staging"
)

// TestRecoverTrial places the blank buckets of a spool's finished submissions
// against a real database in a read-only transaction and prints where each
// went. Set WC_RECOVER_DB and WC_RECOVER_SPOOL to run it.
func TestRecoverTrial(t *testing.T) {
	dsn, root := os.Getenv("WC_RECOVER_DB"), os.Getenv("WC_RECOVER_SPOOL")
	if dsn == "" || root == "" {
		t.Skip("WC_RECOVER_DB and WC_RECOVER_SPOOL not set")
	}
	ctx := context.Background()
	sp, err := staging.Open(root)
	if err != nil {
		t.Fatal(err)
	}
	conn, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(ctx)
	files, _ := filepath.Glob(filepath.Join(root, "done", "*.json"))
	for _, f := range files {
		key := strings.TrimSuffix(filepath.Base(f), ".json")
		in, err := sp.ReadDone(key)
		if err != nil {
			t.Fatal(err)
		}
		buckets, err := Decode(in.Payload, in.Edition)
		if err != nil {
			t.Logf("%s: %v", key[:8], err)
			continue
		}
		for i := range buckets {
			b := &buckets[i]
			if !b.Blank {
				continue
			}
			tx, err := conn.BeginTx(ctx, pgx.TxOptions{AccessMode: pgx.ReadOnly})
			if err != nil {
				t.Fatal(err)
			}
			parts, unplaced, err := recoverForever(ctx, tx, b)
			tx.Rollback(ctx)
			if err != nil {
				t.Fatal(err)
			}
			for _, p := range parts {
				t.Logf("%s %s -> %s (%d characters)", key[:8], b.Key, p.Key, len(p.Characters))
			}
			if len(parts) == 0 || unplaced > 0 {
				t.Logf("%s %s: %d session(s) unplaced", key[:8], b.Key, unplaced)
			}
		}
	}
}
