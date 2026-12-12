// Command wowcensus serves the WoWCensus site from PostgreSQL. Pages are cached
// in memory; set WC_REDIS_URL to add Redis.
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
	"wowcensus.io/go-site/internal/telemetry"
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
	if err := telemetry.Start(ctx, st.PoolStats); err != nil {
		log.Fatalf("metrics: %v", err)
	}
	if err := st.Ping(ctx); err != nil {
		log.Fatalf("postgres: %v", err)
	}
	if err := st.EnsureSiteTables(ctx); err != nil {
		log.Printf("site tables: %v", err)
	}
	c := cache.New(cfg.RedisURL, cfg.CacheTTL, cfg.CacheStale, cfg.CacheBytes, cfg.DBLoads)
	log.Printf("cache: %d MiB in memory, %d db loads, redis %s", cfg.CacheBytes>>20, cfg.DBLoads, c.Ping(ctx))
	go func() {
		t := time.NewTicker(time.Second)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				keys, err := st.DrainInvalidations(ctx)
				if err != nil {
					if ctx.Err() != nil {
						return
					}
					log.Printf("cache: invalidate: %v", err)
					continue
				}
				c.Evict(ctx, keys...)
			}
		}
	}()

	web.SetItemIconDir(cfg.ItemIconDir)
	srv, err := web.New(st, c, web.Options{PublicDir: cfg.PublicDir, IconDir: cfg.IconDir, IPRate: cfg.IPRate, IPBurst: cfg.IPBurst})
	if err != nil {
		log.Fatalf("templates: %v", err)
	}
	go srv.RefreshServePages(ctx)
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
