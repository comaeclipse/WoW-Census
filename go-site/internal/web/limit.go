package web

import (
	"math"
	"net"
	"net/http"
	"path"
	"strconv"
	"strings"
	"sync"
	"time"
)

// A token bucket per client IP for search and other dynamic URLs. Humans stay
// under it; a crawler that enumerates characters, items and cache-busting
// query strings does not.
type ipLimiter struct {
	rate, burst float64
	now         func() time.Time
	mu          sync.Mutex
	m           map[string]*ipTokens
}

type ipTokens struct {
	tokens float64
	last   time.Time
}

func newIPLimiter(rate, burst float64) *ipLimiter {
	if rate <= 0 {
		rate = 5
	}
	if burst <= 0 {
		burst = 30
	}
	return &ipLimiter{rate: rate, burst: burst, now: time.Now, m: map[string]*ipTokens{}}
}

// allow spends one token. retry is the Retry-After seconds when it returns false.
func (l *ipLimiter) allow(ip string) (retry int, ok bool) {
	now := l.now()
	l.mu.Lock()
	defer l.mu.Unlock()
	if len(l.m) > 8192 {
		cut := now.Add(-10 * time.Minute)
		for k, b := range l.m {
			if b.last.Before(cut) {
				delete(l.m, k)
			}
		}
	}
	b := l.m[ip]
	if b == nil {
		b = &ipTokens{tokens: l.burst, last: now}
		l.m[ip] = b
	} else {
		b.tokens += now.Sub(b.last).Seconds() * l.rate
		if b.tokens > l.burst {
			b.tokens = l.burst
		}
		b.last = now
	}
	if b.tokens < 1 {
		need := (1 - b.tokens) / l.rate
		return int(math.Ceil(need)), false
	}
	b.tokens--
	return 0, true
}

func clientIP(r *http.Request) string {
	if ip := strings.TrimSpace(r.Header.Get("CF-Connecting-IP")); ip != "" {
		return ip
	}
	if xff := r.Header.Get("X-Forwarded-For"); xff != "" {
		return strings.TrimSpace(strings.Split(xff, ",")[0])
	}
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}

// dynamicRequest is a search-style or high-cardinality URL: a page with a query
// string, or a character, item, spell, npc or guild page. Versioned static files
// (/wow2008/site.js?v=87) are not dynamic; limiting those blanks the page.
func dynamicRequest(r *http.Request) bool {
	p := r.URL.Path
	if staticAsset(p) {
		return false
	}
	if r.URL.RawQuery != "" {
		return true
	}
	for _, part := range []string{"/character/", "/item/", "/spell/", "/npc/", "/guilds/"} {
		if i := strings.Index(p, part); i >= 0 && len(p) > i+len(part) {
			return true
		}
	}
	return false
}

func staticAsset(p string) bool {
	switch strings.ToLower(path.Ext(p)) {
	case ".js", ".css", ".png", ".jpg", ".jpeg", ".webp", ".gif", ".svg", ".ico", ".woff", ".woff2", ".map":
		return true
	}
	return false
}

func tooMany(w http.ResponseWriter, retry int) {
	if retry < 1 {
		retry = 1
	}
	w.Header().Set("Retry-After", strconv.Itoa(retry))
	w.Header().Set("Cache-Control", "no-store")
	http.Error(w, "too many requests", http.StatusTooManyRequests)
}
