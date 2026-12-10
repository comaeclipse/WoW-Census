// Command wowcensus serves the WoWCensus site from PostgreSQL with a Redis cache.
package main

import (
	"context"
	"errors"
	"log"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"wowcensus.io/go-site/internal/cache"
	"wowcensus.io/go-site/internal/config"
	"wowcensus.io/go-site/internal/store"
	"wowcensus.io/go-site/internal/web"
)

func main() {
	cfg := config.Load()
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	st, err := store.Open(ctx, cfg.DatabaseURL, cfg.SiteDBURL)
	if err != nil {
		log.Fatalf("postgres: %v", err)
	}
	defer st.Close()
	if err := st.Ping(ctx); err != nil {
		log.Fatalf("postgres: %v", err)
	}
	if err := st.EnsureSiteTables(ctx); err != nil {
		log.Printf("site tables: %v", err)
	}
	c := cache.New(cfg.RedisURL, cfg.CacheTTL, cfg.CacheStale)
	log.Printf("redis: %s", c.Ping(ctx))

	web.SetItemIconDir(cfg.ItemIconDir)
	srv, err := web.New(st, c, web.Options{PublicDir: cfg.PublicDir, IconDir: cfg.IconDir})
	if err != nil {
		log.Fatalf("templates: %v", err)
	}
	hs := &http.Server{Addr: cfg.Addr, Handler: srv.Handler(), ReadHeaderTimeout: 10 * time.Second,
		WriteTimeout: 60 * time.Second, IdleTimeout: 120 * time.Second}
	go func() {
		<-ctx.Done()
		shut, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		hs.Shutdown(shut)
	}()
	log.Printf("listening on http://%s", cfg.Addr)
	if err := hs.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		log.Fatal(err)
	}
}
