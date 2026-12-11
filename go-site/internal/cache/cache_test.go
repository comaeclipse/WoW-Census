package cache

import (
	"context"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestCacheHitAndSingleflight(t *testing.T) {
	c := New("", time.Hour, time.Hour, 1<<20, 4)
	var calls atomic.Int32
	load := func(context.Context) (string, error) {
		calls.Add(1)
		time.Sleep(30 * time.Millisecond)
		return "page", nil
	}
	var wg sync.WaitGroup
	for i := 0; i < 12; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			var got string
			if _, err := Get(context.Background(), c, "k", &got, load); err != nil || got != "page" {
				t.Errorf("get %q %v", got, err)
			}
		}()
	}
	wg.Wait()
	if calls.Load() != 1 {
		t.Fatalf("loads %d, want 1", calls.Load())
	}
	var got string
	hit, err := Get(context.Background(), c, "k", &got, load)
	if err != nil || !hit || got != "page" {
		t.Fatalf("second get hit=%v got=%q err=%v", hit, got, err)
	}
	if calls.Load() != 1 {
		t.Fatalf("loads after hit %d", calls.Load())
	}
}

func TestCacheStaleRefresh(t *testing.T) {
	c := New("", -time.Second, time.Hour, 1<<20, 4)
	var calls atomic.Int32
	load := func(context.Context) (string, error) {
		n := calls.Add(1)
		if n == 1 {
			return "old", nil
		}
		return "new", nil
	}
	var got string
	if _, err := Get(context.Background(), c, "k", &got, load); err != nil || got != "old" {
		t.Fatal(err, got)
	}
	hit, err := Get(context.Background(), c, "k", &got, load)
	if err != nil || !hit || got != "old" {
		t.Fatalf("stale hit=%v got=%q err=%v", hit, got, err)
	}
	deadline := time.Now().Add(time.Second)
	for calls.Load() < 2 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if calls.Load() != 2 {
		t.Fatalf("refresh loads %d, want 2", calls.Load())
	}
}

func TestCacheEvictsByBytes(t *testing.T) {
	c := New("", time.Hour, time.Hour, 400, 4)
	big := strings.Repeat("x", 180)
	var calls atomic.Int32
	get := func(key string) {
		t.Helper()
		var got string
		_, err := Get(context.Background(), c, key, &got, func(context.Context) (string, error) {
			calls.Add(1)
			return big, nil
		})
		if err != nil || got != big {
			t.Fatalf("%s: %v %q", key, err, got)
		}
	}
	get("a")
	get("b")
	get("c")
	before := calls.Load()
	get("a")
	if calls.Load() == before {
		t.Fatal("oldest entry was still cached after the budget filled")
	}
}

func TestCacheBusyServesLastCopy(t *testing.T) {
	c := New("", -time.Second, 0, 1<<20, 1)
	var got string
	if _, err := Get(context.Background(), c, "a", &got, func(context.Context) (string, error) { return "kept", nil }); err != nil {
		t.Fatal(err)
	}
	started := make(chan struct{})
	release := make(chan struct{})
	go func() {
		_, _ = Get(context.Background(), c, "b", new(string), func(context.Context) (string, error) {
			close(started)
			<-release
			return "b", nil
		})
	}()
	<-started
	hit, err := Get(context.Background(), c, "a", &got, func(context.Context) (string, error) {
		t.Error("reloaded a while the only slot was taken")
		return "nope", nil
	})
	var other string
	_, busy := Get(context.Background(), c, "c", &other, func(context.Context) (string, error) { return "c", nil })
	close(release)
	if err != nil || !hit || got != "kept" {
		t.Fatalf("expired copy hit=%v got=%q err=%v", hit, got, err)
	}
	if !errors.Is(busy, ErrBusy) {
		t.Fatalf("uncached miss err %v, want ErrBusy", busy)
	}
}
