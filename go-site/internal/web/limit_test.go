package web

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"wowcensus.io/go-site/internal/cache"
)

func TestDynamicRequestSkipsStatic(t *testing.T) {
	js := httptest.NewRequest(http.MethodGet, "/wow2008/site.js?v=87", nil)
	if dynamicRequest(js) {
		t.Fatal("versioned script was treated as dynamic")
	}
	page := httptest.NewRequest(http.MethodGet, "/forever/talents?x=1", nil)
	if !dynamicRequest(page) {
		t.Fatal("page query string was not dynamic")
	}
}

func TestTokenBucket(t *testing.T) {
	now := time.Unix(1_700_000_000, 0)
	l := newIPLimiter(1, 2)
	l.now = func() time.Time { return now }
	if _, ok := l.allow("203.0.113.4"); !ok {
		t.Fatal("first")
	}
	if _, ok := l.allow("203.0.113.4"); !ok {
		t.Fatal("second")
	}
	if retry, ok := l.allow("203.0.113.4"); ok || retry < 1 {
		t.Fatalf("burst retry=%d ok=%v", retry, ok)
	}
	if _, ok := l.allow("203.0.113.5"); !ok {
		t.Fatal("other ip")
	}
	now = now.Add(time.Second)
	if _, ok := l.allow("203.0.113.4"); !ok {
		t.Fatal("refill")
	}
}

func TestSpoofedCloudflareIP(t *testing.T) {
	spoof := httptest.NewRequest(http.MethodGet, "/forever/talents", nil)
	spoof.RemoteAddr = "203.0.113.9:443"
	spoof.Header.Set("CF-Connecting-IP", "198.51.100.7")
	spoof.Header.Set("X-Forwarded-For", "192.0.2.1")
	if got := clientIP(spoof); got != "203.0.113.9" {
		t.Fatalf("spoofed header used as the key: %s", got)
	}
	edge := httptest.NewRequest(http.MethodGet, "/forever/talents", nil)
	edge.RemoteAddr = "104.16.1.9:443"
	edge.Header.Set("CF-Connecting-IP", "198.51.100.7")
	if got := clientIP(edge); got != "198.51.100.7" {
		t.Fatalf("cloudflare peer ignored CF-Connecting-IP: %s", got)
	}
}

func TestMissChargesHitDoesNot(t *testing.T) {
	l := newIPLimiter(1, 1)
	s := &Server{limit: l, cache: cache.New("", time.Hour, 0, 1<<20, 4), mux: http.NewServeMux(), pubDir: "does-not-exist"}
	loads := 0
	page := func(key string) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			_, err := cached(s, w, r, key, func(context.Context) (string, error) {
				loads++
				return "ok", nil
			})
			if err != nil {
				s.fail(w, r, err)
				return
			}
			w.WriteHeader(http.StatusNoContent)
		}
	}
	s.mux.HandleFunc("GET /forever/talents", page("talents"))
	s.mux.HandleFunc("GET /forever/gear", page("gear"))
	h := s.Handler()
	one := func(path, cf string) int {
		t.Helper()
		req := httptest.NewRequest(http.MethodGet, path, nil)
		req.RemoteAddr = "203.0.113.9:1234"
		if cf != "" {
			req.Header.Set("CF-Connecting-IP", cf)
		}
		rr := httptest.NewRecorder()
		h.ServeHTTP(rr, req)
		return rr.Code
	}
	if code := one("/forever/talents", "198.51.100.1"); code != http.StatusNoContent || loads != 1 {
		t.Fatalf("miss code=%d loads=%d", code, loads)
	}
	if code := one("/forever/talents", "198.51.100.2"); code != http.StatusNoContent || loads != 1 {
		t.Fatalf("hit code=%d loads=%d", code, loads)
	}
	if code := one("/forever/gear", "198.51.100.3"); code != http.StatusTooManyRequests || loads != 1 {
		t.Fatalf("second miss code=%d loads=%d", code, loads)
	}
	for i := 0; i < 5; i++ {
		if code := one("/wow2008/site.js?v=87", ""); code == http.StatusTooManyRequests {
			t.Fatalf("static asset limited")
		}
	}
}
