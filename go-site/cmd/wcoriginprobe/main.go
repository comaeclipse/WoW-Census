// wcoriginprobe measures uncached production handlers through loopback only.
// It starts no warmers, invalidation drainer, schema installer or scheduler.
package main

import (
	"context"
	"log"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"syscall"
	"time"
	"wowcensus.io/go-site/internal/cache"
	"wowcensus.io/go-site/internal/config"
	"wowcensus.io/go-site/internal/store"
	"wowcensus.io/go-site/internal/web"
)

func bounded(raw string) string {
	if raw == "" {
		return raw
	}
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "postgres" && u.Scheme != "postgresql") {
		log.Fatal("probe requires PostgreSQL URL configuration")
	}
	q := u.Query()
	q.Set("pool_max_conns", "1")
	q.Set("pool_min_conns", "0")
	q.Set("default_transaction_read_only", "on")
	u.RawQuery = q.Encode()
	return u.String()
}

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	cfg := config.Load()
	st, err := store.Open(ctx, bounded(cfg.DatabaseURL), bounded(cfg.SiteDBURL))
	if err != nil {
		log.Fatal("probe database setup failed")
	}
	defer st.Close()
	if err = st.Ping(ctx); err != nil {
		log.Fatal("probe database unavailable")
	}
	web.SetItemIconDir(cfg.ItemIconDir)
	srv, err := web.New(st, cache.New("", 0, 0, 1<<20, 1), web.Options{PublicDir: cfg.PublicDir, IconDir: cfg.IconDir})
	if err != nil {
		log.Fatal(err)
	}
	hs := &http.Server{Addr: "127.0.0.1:18090", Handler: srv.Handler(), ReadHeaderTimeout: 3 * time.Second, WriteTimeout: 15 * time.Second, IdleTimeout: 10 * time.Second}
	go func() {
		<-ctx.Done()
		shutdown, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		hs.Shutdown(shutdown)
	}()
	log.Print("uncached read-only origin probe: 1 data + 1 site connection; no background consumers")
	if err = hs.ListenAndServe(); err != nil && err != http.ErrServerClosed {
		log.Fatal(err)
	}
}
