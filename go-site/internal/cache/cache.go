// Package cache is a cache-aside layer over Redis. Values are JSON. When Redis is down or not
// configured every call simply runs the loader, so the site keeps working without it.
//
// It behaves like live's nginx page cache (fastcgi_cache_valid 1h, use_stale updating,
// background_update, cache_lock): an entry is fresh for ttl; after that it is still served for up
// to stale more while one background load replaces it, and concurrent misses on one key share a
// single load instead of each querying the database.
package cache

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"sync"
	"sync/atomic"
	"time"

	"github.com/redis/go-redis/v9"
	"golang.org/x/sync/singleflight"
)

const prefix = "wc:v2:"

// loadTimeout bounds one load; it runs detached from the request so a closed tab can't cancel it.
const loadTimeout = 5 * time.Minute

type Cache struct {
	rdb                     *redis.Client
	ttl, stale              time.Duration
	group                   singleflight.Group
	refreshing              sync.Map      // key -> struct{}: background refreshes in flight
	slots                   chan struct{} // caps background refreshes, so a cold sweep can't swamp the replica
	Hits, Stale, Misses     atomic.Int64
	Refreshes, RefreshFails atomic.Int64
}

type entry struct {
	At int64           `json:"t"` // unix seconds the value was loaded
	V  json.RawMessage `json:"v"`
}

// New makes the cache. ttl is how long an entry is fresh; stale is how much longer it may be served
// while a refresh runs (0: never serve stale).
func New(url string, ttl, stale time.Duration) *Cache {
	c := &Cache{ttl: ttl, stale: stale, slots: make(chan struct{}, 2)}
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
// It returns true when dst came from the cache (fresh or stale).
func Get[T any](ctx context.Context, c *Cache, key string, dst *T, load func(context.Context) (T, error)) (bool, error) {
	run := func() ([]byte, error) {
		lctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), loadTimeout)
		defer cancel()
		v, err := load(lctx)
		if err != nil {
			return nil, err
		}
		raw, err := json.Marshal(v)
		if err != nil {
			return nil, err
		}
		c.store(key, raw)
		return raw, nil
	}
	if c.rdb != nil {
		if e, ok := c.lookup(ctx, key); ok && json.Unmarshal(e.V, dst) == nil {
			age := time.Since(time.Unix(e.At, 0))
			if age < c.ttl {
				c.Hits.Add(1)
				return true, nil
			}
			c.Stale.Add(1)
			c.refresh(key, run)
			return true, nil
		}
	}
	c.Misses.Add(1)
	raw, err, _ := c.group.Do(key, func() (any, error) { return run() })
	if err != nil {
		return false, err
	}
	return false, json.Unmarshal(raw.([]byte), dst)
}

func (c *Cache) lookup(ctx context.Context, key string) (entry, bool) {
	var e entry
	raw, err := c.rdb.Get(ctx, prefix+key).Bytes()
	if err != nil {
		if !errors.Is(err, redis.Nil) {
			log.Printf("cache: get %s: %v", key, err)
		}
		return e, false
	}
	return e, json.Unmarshal(raw, &e) == nil && e.At > 0
}

func (c *Cache) store(key string, v []byte) {
	if c.rdb == nil {
		return
	}
	raw, err := json.Marshal(entry{At: time.Now().Unix(), V: v})
	if err != nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if err := c.rdb.Set(ctx, prefix+key, raw, c.ttl+c.stale).Err(); err != nil {
		log.Printf("cache: set %s: %v", key, err)
	}
}

// refresh reloads key in the background unless a refresh of it is already running. When every
// slot is busy it skips; the next stale hit tries again.
func (c *Cache) refresh(key string, run func() ([]byte, error)) {
	if _, busy := c.refreshing.LoadOrStore(key, struct{}{}); busy {
		return
	}
	select {
	case c.slots <- struct{}{}:
	default:
		c.refreshing.Delete(key)
		return
	}
	go func() {
		defer func() {
			if p := recover(); p != nil {
				c.RefreshFails.Add(1)
				log.Printf("cache: refresh %s panicked: %v", key, p)
			}
			<-c.slots
			c.refreshing.Delete(key)
		}()
		start := time.Now()
		if _, err, _ := c.group.Do(key, func() (any, error) { return run() }); err != nil {
			c.RefreshFails.Add(1)
			log.Printf("cache: refresh %s failed after %s (serving the stale copy): %v", key, time.Since(start).Round(time.Millisecond), err)
			return
		}
		c.Refreshes.Add(1)
	}()
}

// Flush drops every cached page model (after an import or a view refresh).
func (c *Cache) Flush(ctx context.Context) (int, error) {
	if c.rdb == nil {
		return 0, nil
	}
	n := 0
	iter := c.rdb.Scan(ctx, 0, prefix+"*", 500).Iterator()
	for key := range iter.Vals(ctx) {
		if err := c.rdb.Del(ctx, key).Err(); err == nil {
			n++
		}
	}
	return n, iter.Err()
}
