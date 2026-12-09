// Package cache is a cache-aside layer over Redis. Values are JSON. When Redis is down or not
// configured every call simply runs the loader, so the site keeps working without it.
package cache

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"sync/atomic"
	"time"

	"github.com/redis/go-redis/v9"
)

const prefix = "wc:v1:"

type Cache struct {
	rdb          *redis.Client
	ttl          time.Duration
	Hits, Misses atomic.Int64
}

func New(url string, ttl time.Duration) *Cache {
	c := &Cache{ttl: ttl}
	if url == "" {
		return c
	}
	opt, err := redis.ParseURL(url)
	if err != nil {
		log.Printf("cache: bad WC_REDIS_URL, running without Redis: %v", err)
		return c
	}
	opt.DialTimeout, opt.ReadTimeout, opt.WriteTimeout = 300*time.Millisecond, 300*time.Millisecond, 300*time.Millisecond
	c.rdb = redis.NewClient(opt)
	return c
}

// Ping reports whether Redis answers ("disabled" when it is not configured).
func (c *Cache) Ping(ctx context.Context) string {
	if c.rdb == nil {
		return "disabled"
	}
	if err := c.rdb.Ping(ctx).Err(); err != nil {
		return "down: " + err.Error()
	}
	return "ok"
}

// Get fills dst from Redis under key, or runs load, stores its result and fills dst from it.
// It returns true on a cache hit.
func Get[T any](ctx context.Context, c *Cache, key string, dst *T, load func(context.Context) (T, error)) (bool, error) {
	if c.rdb != nil {
		raw, err := c.rdb.Get(ctx, prefix+key).Bytes()
		if err == nil && json.Unmarshal(raw, dst) == nil {
			c.Hits.Add(1)
			return true, nil
		}
		if err != nil && !errors.Is(err, redis.Nil) {
			log.Printf("cache: get %s: %v", key, err)
		}
	}
	c.Misses.Add(1)
	v, err := load(ctx)
	if err != nil {
		return false, err
	}
	*dst = v
	if c.rdb != nil {
		if raw, err := json.Marshal(v); err == nil {
			if err := c.rdb.Set(ctx, prefix+key, raw, c.ttl).Err(); err != nil {
				log.Printf("cache: set %s: %v", key, err)
			}
		}
	}
	return false, nil
}

// Flush drops every cached page model (after an import or a view refresh).
func (c *Cache) Flush(ctx context.Context) (int, error) {
	if c.rdb == nil {
		return 0, nil
	}
	n := 0
	iter := c.rdb.Scan(ctx, 0, prefix+"*", 500).Iterator()
	for iter.Next(ctx) {
		if err := c.rdb.Del(ctx, iter.Val()).Err(); err == nil {
			n++
		}
	}
	return n, iter.Err()
}
