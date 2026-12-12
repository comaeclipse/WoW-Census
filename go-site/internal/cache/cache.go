// Package cache is a cache-aside layer. The default store is a process-local LRU
// bounded by bytes. An entry is fresh for ttl; after that it is still served for
// up to stale while one background load replaces it. Concurrent misses on one
// key share a single load. Redis is optional and off unless a URL is set; when
// it is set it is a second tier behind the local LRU.
//
// A load takes one slot from a process-wide semaphore. When every slot is taken,
// a request that still has a copy is served that copy; a request with nothing
// stored gets ErrBusy so the caller can answer 503 and Retry-After.
package cache

import (
	"container/list"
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
const loadTimeout = 15 * time.Second

// RetryAfter is the Retry-After value, in seconds, for ErrBusy.
const RetryAfter = 2

// ErrBusy means every DB-load slot is taken and this key has no stored copy.
var ErrBusy = errors.New("cache: db load limit")

// LoadPayer is asked before a cache miss runs its database load.
// Cache hits and stale serves do not call it. A refusal skips the load.
type LoadPayer interface {
	Pay(context.Context) error
}

type payerKey struct{}

// WithPayer attaches the payer for loads started from this context.
func WithPayer(ctx context.Context, p LoadPayer) context.Context {
	if p == nil {
		return ctx
	}
	return context.WithValue(ctx, payerKey{}, p)
}

func pay(ctx context.Context) error {
	p, _ := ctx.Value(payerKey{}).(LoadPayer)
	if p == nil {
		return nil
	}
	return p.Pay(ctx)
}

const (
	defaultBytes  = 64 << 20
	defaultLoads  = 8
	entryOverhead = 64
)

type Cache struct {
	rdb                     *redis.Client
	ttl, stale              time.Duration
	group                   singleflight.Group
	refreshing              sync.Map
	slots                   chan struct{} // caps background refreshes
	loads                   chan struct{} // caps loads that hit the database
	maxBytes                int
	mu                      sync.Mutex
	index                   map[string]*memEntry
	order                   *list.List // front is newest
	used                    int
	Hits, Stale, Misses     atomic.Int64
	Refreshes, RefreshFails atomic.Int64
}

type memEntry struct {
	key  string
	val  []byte
	at   int64
	size int
	el   *list.Element
}

type entry struct {
	At int64           `json:"t"`
	V  json.RawMessage `json:"v"`
}

// New makes the cache. ttl is how long an entry is fresh; stale is how much longer it may be
// served while a refresh runs (0: a fresh entry expires immediately into a reload). maxBytes
// bounds the local LRU (0: 64 MiB). maxLoads bounds concurrent loads (0: 8). An empty url
// leaves Redis off.
func New(url string, ttl, stale time.Duration, maxBytes, maxLoads int) *Cache {
	if maxBytes <= 0 {
		maxBytes = defaultBytes
	}
	if maxLoads <= 0 {
		maxLoads = defaultLoads
	}
	c := &Cache{
		ttl: ttl, stale: stale, maxBytes: maxBytes,
		slots: make(chan struct{}, 2), loads: make(chan struct{}, maxLoads),
		index: map[string]*memEntry{}, order: list.New(),
	}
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

// Get fills dst from the cache under key, or runs load, stores its result and fills dst from it.
// It returns true when dst came from a stored copy (fresh, stale, or the last copy while loads were full).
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
	if raw, age, ok := c.memGet(key); ok {
		if age < c.ttl && json.Unmarshal(raw, dst) == nil {
			c.Hits.Add(1)
			return true, nil
		}
		if c.stale > 0 && age < c.ttl+c.stale && json.Unmarshal(raw, dst) == nil {
			c.Stale.Add(1)
			c.refresh(key, run)
			return true, nil
		}
	}
	if c.rdb != nil {
		if e, ok := c.lookup(ctx, key); ok {
			c.memPut(key, e.V, e.At)
			age := time.Since(time.Unix(e.At, 0))
			if age < c.ttl && json.Unmarshal(e.V, dst) == nil {
				c.Hits.Add(1)
				return true, nil
			}
			if c.stale > 0 && age < c.ttl+c.stale && json.Unmarshal(e.V, dst) == nil {
				c.Stale.Add(1)
				c.refresh(key, run)
				return true, nil
			}
		}
	}
	c.Misses.Add(1)
	raw, err, _ := c.group.Do(key, func() (any, error) {
		if !c.tryAcquire() {
			return nil, ErrBusy
		}
		defer c.release()
		if err := pay(ctx); err != nil {
			return nil, err
		}
		return run()
	})
	if err != nil {
		if errors.Is(err, ErrBusy) {
			if raw, _, ok := c.memGet(key); ok && json.Unmarshal(raw, dst) == nil {
				c.Stale.Add(1)
				return true, nil
			}
		}
		return false, err
	}
	return false, json.Unmarshal(raw.([]byte), dst)
}

func (c *Cache) tryAcquire() bool {
	select {
	case c.loads <- struct{}{}:
		return true
	default:
		return false
	}
}

func (c *Cache) release() { <-c.loads }

func (c *Cache) memGet(key string) ([]byte, time.Duration, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	e, ok := c.index[key]
	if !ok {
		return nil, 0, false
	}
	c.order.MoveToFront(e.el)
	return e.val, time.Since(time.Unix(e.at, 0)), true
}

func (c *Cache) memPut(key string, val []byte, at int64) {
	size := len(key) + len(val) + entryOverhead
	if size > c.maxBytes {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if e, ok := c.index[key]; ok {
		c.used += size - e.size
		e.val, e.at, e.size = val, at, size
		c.order.MoveToFront(e.el)
	} else {
		e := &memEntry{key: key, val: val, at: at, size: size}
		e.el = c.order.PushFront(e)
		c.index[key] = e
		c.used += size
	}
	for c.used > c.maxBytes && c.order.Len() > 1 {
		back := c.order.Back()
		old := back.Value.(*memEntry)
		if old.key == key {
			back = back.Prev()
			if back == nil {
				break
			}
			old = back.Value.(*memEntry)
		}
		c.order.Remove(old.el)
		delete(c.index, old.key)
		c.used -= old.size
	}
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
	now := time.Now().Unix()
	c.memPut(key, v, now)
	if c.rdb == nil {
		return
	}
	raw, err := json.Marshal(entry{At: now, V: v})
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
// refresh slot or load slot is busy it skips; the next stale hit tries again.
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
		if !c.tryAcquire() {
			return
		}
		defer c.release()
		start := time.Now()
		if _, err, _ := c.group.Do(key, func() (any, error) { return run() }); err != nil {
			c.RefreshFails.Add(1)
			log.Printf("cache: refresh %s failed after %s (serving the stale copy): %v", key, time.Since(start).Round(time.Millisecond), err)
			return
		}
		c.Refreshes.Add(1)
	}()
}

// Evict drops keys from the local LRU and from Redis. Missing keys are ignored.
// The stored Redis key is the wc:v2: prefix plus the page key.
func (c *Cache) Evict(ctx context.Context, keys ...string) {
	if len(keys) == 0 {
		return
	}
	c.mu.Lock()
	for _, key := range keys {
		e, ok := c.index[key]
		if !ok {
			continue
		}
		c.order.Remove(e.el)
		delete(c.index, key)
		c.used -= e.size
	}
	c.mu.Unlock()
	if c.rdb == nil {
		return
	}
	redisKeys := make([]string, len(keys))
	for i, key := range keys {
		redisKeys[i] = prefix + key
	}
	if err := c.rdb.Del(ctx, redisKeys...).Err(); err != nil {
		log.Printf("cache: evict: %v", err)
	}
}

// Flush drops every cached page model.
func (c *Cache) Flush(ctx context.Context) (int, error) {
	c.mu.Lock()
	n := len(c.index)
	c.index = map[string]*memEntry{}
	c.order.Init()
	c.used = 0
	c.mu.Unlock()
	if c.rdb == nil {
		return n, nil
	}
	iter := c.rdb.Scan(ctx, 0, prefix+"*", 500).Iterator()
	for key := range iter.Vals(ctx) {
		if err := c.rdb.Del(ctx, key).Err(); err == nil {
			n++
		}
	}
	return n, iter.Err()
}
