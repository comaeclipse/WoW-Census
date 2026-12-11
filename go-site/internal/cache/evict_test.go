package cache

import (
	"context"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
)

func TestEvictDropsRedisKey(t *testing.T) {
	mr := miniredis.RunT(t)
	c := New("redis://"+mr.Addr(), time.Hour, 0, 0, 0)
	ctx := context.Background()
	loads := 0
	var v string
	if _, err := Get(ctx, c, "skin:itempage:classic:1", &v, func(context.Context) (string, error) {
		loads++
		return "page", nil
	}); err != nil {
		t.Fatal(err)
	}
	if !mr.Exists(prefix + "skin:itempage:classic:1") {
		t.Fatal("redis key was not stored")
	}
	c.Evict(ctx, "skin:itempage:classic:1")
	if mr.Exists(prefix + "skin:itempage:classic:1") {
		t.Fatal("redis key survived eviction")
	}
	if _, err := Get(ctx, c, "skin:itempage:classic:1", &v, func(context.Context) (string, error) {
		loads++
		return "again", nil
	}); err != nil {
		t.Fatal(err)
	}
	if loads != 2 || v != "again" {
		t.Fatalf("loads %d value %q", loads, v)
	}
}
