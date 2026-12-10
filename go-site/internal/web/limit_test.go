package web

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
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

func TestDynamicLimit(t *testing.T) {
	l := newIPLimiter(1, 1)
	s := &Server{limit: l, mux: http.NewServeMux(), pubDir: "does-not-exist"}
	s.mux.HandleFunc("GET /forever/character/{id}", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	})
	s.mux.HandleFunc("GET /forever/talents", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	})
	h := s.Handler()
	one := func(path string) int {
		t.Helper()
		req := httptest.NewRequest(http.MethodGet, path, nil)
		req.RemoteAddr = "198.51.100.8:1234"
		rr := httptest.NewRecorder()
		h.ServeHTTP(rr, req)
		return rr.Code
	}
	if code := one("/forever/talents"); code != http.StatusNoContent {
		t.Fatalf("census page %d", code)
	}
	if code := one("/forever/talents"); code != http.StatusNoContent {
		t.Fatalf("census page again %d", code)
	}
	if code := one("/forever/character/1"); code != http.StatusNoContent {
		t.Fatalf("character %d", code)
	}
	rr := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/forever/character/2", nil)
	req.RemoteAddr = "198.51.100.8:1234"
	h.ServeHTTP(rr, req)
	if rr.Code != http.StatusTooManyRequests || rr.Header().Get("Retry-After") == "" {
		t.Fatalf("character again %d retry %q", rr.Code, rr.Header().Get("Retry-After"))
	}
	if code := one("/forever/talents?x=1"); code != http.StatusTooManyRequests {
		t.Fatalf("query string %d", code)
	}
}
