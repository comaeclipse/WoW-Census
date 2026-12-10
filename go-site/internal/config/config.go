// Package config reads the server settings from the environment.
package config

import (
	"os"
	"time"
)

type Config struct {
	Addr        string        // listen address
	DatabaseURL string        // PostgreSQL DSN (pgx)
	SiteDBURL   string        // the site's own writable database; empty: DatabaseURL
	RedisURL    string        // redis://host:port/db; empty disables the cache
	CacheTTL    time.Duration // how long a cached page model is fresh
	CacheStale  time.Duration // how much longer it may be served while a background refresh runs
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
		RedisURL:    env("WC_REDIS_URL", "redis://127.0.0.1:6380/0"),
		CacheTTL:    ttl,
		CacheStale:  stale,
		PublicDir:   envDir("WC_PUBLIC_DIR", "laragon-php/public"),
		IconDir:     envDir("WC_ICON_DIR", "assets/wow.zamimg.com/images"),
		ItemIconDir: envDir("WC_ITEM_ICON_DIR", "tools/item-icons"),
	}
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
