// wcalert sends at most one bounded incident digest per invocation.
package main

import (
	"context"
	"github.com/jackc/pgx/v5/pgxpool"
	"log"
	"os"
	"time"
	"wowcensus.io/go-site/internal/alerts"
)

func main() {
	ctx, cancel := context.WithTimeout(context.Background(), 40*time.Second)
	defer cancel()
	cfg, err := pgxpool.ParseConfig(os.Getenv("WC_ALERT_DATABASE_URL"))
	if err != nil {
		log.Fatal(err)
	}
	cfg.MaxConns = 1
	cfg.MinConns = 0
	cfg.ConnConfig.RuntimeParams["application_name"] = "wcalert"
	cfg.ConnConfig.RuntimeParams["statement_timeout"] = "5000"
	cfg.ConnConfig.RuntimeParams["lock_timeout"] = "1000"
	cfg.ConnConfig.RuntimeParams["role"] = "wc_maint"
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		log.Fatal(err)
	}
	defer pool.Close()
	s := alerts.Sender{Pool: pool, APIKey: os.Getenv("RESEND_API_KEY"), From: os.Getenv("WC_ALERT_FROM"), To: os.Getenv("WC_ALERT_TO")}
	accepted, err := s.Once(ctx)
	if err != nil {
		log.Fatal(err)
	}
	log.Printf("production failure digest accepted_by_provider=%t", accepted)
}
