// Package config reads the server settings from the environment.
package config

import (
	"os"
	"strconv"
	"time"
)

type Config struct {
	Addr        string        // listen address
	DatabaseURL string        // PostgreSQL DSN (pgx)
	SiteDBURL   string        // the site's own writable database; empty: DatabaseURL
	RedisURL    string        // redis://host:port/db; empty leaves Redis off (the in-process cache still runs)
	CacheTTL    time.Duration // how long a cached page model is fresh
	CacheStale  time.Duration // how much longer it may be served while a background refresh runs
	CacheBytes  int           // bound on the in-process cache
	DBLoads     int           // concurrent page loads that may hit PostgreSQL
	IPRate      float64       // tokens per second on dynamic URLs
	IPBurst     float64       // burst of that bucket
	PublicDir   string        // the PHP site's public/ folder: /wow2008/ skin assets, favicons, the 404 murloc
	IconDir     string        // game icons served at /assets/images/ (production: assets/wow.zamimg.com/images)
	ItemIconDir string        // item id -> icon name caches (tools/item-icons/*.json)
}

func Load() Config {
	ttl, err := time.ParseDuration(env("WC_CACHE_TTL", "5m"))
	if err != nil {
		ttl = 5 * time.Minute
	}
	stale, err := time.ParseDuration(env("WC_CACHE_STALE", "720h"))
	if err != nil {
		stale = 720 * time.Hour
	}
	addr := env("WC_ADDR", "127.0.0.1:8090")
	if port := os.Getenv("PORT"); port != "" && os.Getenv("WC_ADDR") == "" {
		addr = "127.0.0.1:" + port // PaaS / preview convention
	}
	return Config{
		Addr:        addr,
		SiteDBURL:   env("WC_SITE_DATABASE_URL", ""),
		DatabaseURL: env("WC_DATABASE_URL", "postgres://postgres@127.0.0.1:5434/wowcensus_demo?search_path=wowcensus"),
		RedisURL:    env("WC_REDIS_URL", ""),
		CacheTTL:    ttl,
		CacheStale:  stale,
		CacheBytes:  envInt("WC_CACHE_BYTES", 64<<20),
		DBLoads:     envInt("WC_DB_LOADS", 8),
		IPRate:      envFloat("WC_IP_RATE", 5),
		IPBurst:     envFloat("WC_IP_BURST", 30),
		PublicDir:   envDir("WC_PUBLIC_DIR", "laragon-php/public"),
		IconDir:     envDir("WC_ICON_DIR", "assets/wow.zamimg.com/images"),
		ItemIconDir: envDir("WC_ITEM_ICON_DIR", "tools/item-icons"),
	}
}

func envInt(key string, def int) int {
	v, ok := os.LookupEnv(key)
	if !ok || v == "" {
		return def
	}
	n, err := strconv.Atoi(v)
	if err != nil || n < 0 {
		return def
	}
	return n
}

func envFloat(key string, def float64) float64 {
	v, ok := os.LookupEnv(key)
	if !ok || v == "" {
		return def
	}
	n, err := strconv.ParseFloat(v, 64)
	if err != nil || n < 0 {
		return def
	}
	return n
}

func env(key, def string) string {
	if v, ok := os.LookupEnv(key); ok {
		return v
	}
	return def
}

// envDir reads a folder setting; unset, it looks for the repo-relative path from the repo root or go-site/.
func envDir(key, repoPath string) string {
	if v, ok := os.LookupEnv(key); ok {
		return v
	}
	for _, d := range []string{repoPath, "../" + repoPath} {
		if st, err := os.Stat(d); err == nil && st.IsDir() {
			return d
		}
	}
	return "../" + repoPath
}
