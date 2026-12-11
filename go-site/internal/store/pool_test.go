package store

import (
	"context"
	"testing"
)

func TestWebPoolCannotExpandPastServingBudget(t *testing.T) {
	p, err := openWebPool(context.Background(), "postgres://fixture@127.0.0.1:1/fixture?pool_max_conns=50&pool_min_conns=50", 4, "fixture-web")
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()
	cfg := p.Config()
	if cfg.MaxConns != 4 || cfg.MinConns > 4 {
		t.Fatal(cfg.MaxConns, cfg.MinConns)
	}
	if cfg.ConnConfig.RuntimeParams["statement_timeout"] != "10s" || cfg.ConnConfig.RuntimeParams["lock_timeout"] != "500ms" {
		t.Fatal("missing query budgets")
	}
}
