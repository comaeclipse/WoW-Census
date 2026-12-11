package web

import (
	"context"
	_ "embed"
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

//go:embed cloudflare-ips.txt
var cloudflareIPList string

// cloudflareRanges is Cloudflare's published edge list. CF-Connecting-IP is
// the visitor only when the TCP peer is inside one of these networks.
var cloudflareRanges = parseCIDRs(cloudflareIPList)

func parseCIDRs(list string) []*net.IPNet {
	var out []*net.IPNet
	for _, line := range strings.Split(list, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		_, n, err := net.ParseCIDR(line)
		if err != nil {
			continue
		}
		out = append(out, n)
	}
	return out
}

func cloudflarePeer(ip net.IP) bool {
	for _, n := range cloudflareRanges {
		if n.Contains(ip) {
			return true
		}
	}
	return false
}

// clientIP is the visitor for the rate limit. CF-Connecting-IP counts only
// when the TCP peer is Cloudflare; anything else, including a spoofed header,
// stays on RemoteAddr.
func clientIP(r *http.Request) string {
	peer := remoteIP(r)
	cf := strings.TrimSpace(r.Header.Get("CF-Connecting-IP"))
	if ip := net.ParseIP(cf); ip != nil {
		if p := net.ParseIP(peer); p != nil && cloudflarePeer(p) {
			return ip.String()
		}
	}
	return peer
}

func remoteIP(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}

// rateLimitError is a cache-miss load the token bucket refused.
type rateLimitError struct{ retry int }

func (e *rateLimitError) Error() string { return "rate limit" }

// requestPayer charges one token for a database load. Static files are never charged.
type requestPayer struct {
	s *Server
	r *http.Request
}

func (p requestPayer) Pay(context.Context) error {
	if p.s == nil || p.s.limit == nil || p.r == nil || staticAsset(p.r.URL.Path) {
		return nil
	}
	retry, ok := p.s.limit.allow(clientIP(p.r))
	if ok {
		return nil
	}
	return &rateLimitError{retry: retry}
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
