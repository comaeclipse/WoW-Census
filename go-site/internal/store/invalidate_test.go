package store

import (
	"context"
	"testing"

	"wowcensus.io/go-site/internal/testkit"
)

func TestDrainInvalidations(t *testing.T) {
	d := testkit.New(t)
	d.Exec(t, `INSERT INTO wc.page_invalidation (scope, key) VALUES ('page', 'skin:home'), ('guild', 'skin:guildsindex:classic')`)
	s := &Store{db: d.Pool, site: d.Pool}
	keys, err := s.DrainInvalidations(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(keys) != 2 {
		t.Fatalf("keys %v", keys)
	}
	var left int
	if err := d.Pool.QueryRow(context.Background(), `SELECT count(*) FROM wc.page_invalidation`).Scan(&left); err != nil || left != 0 {
		t.Fatalf("left %d (%v)", left, err)
	}
}
