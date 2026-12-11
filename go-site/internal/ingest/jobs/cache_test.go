package jobs

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"
	"wowcensus.io/go-site/internal/testkit"
)

type cacheHTTP func(*http.Request) (*http.Response, error)

func (f cacheHTTP) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }
func TestCacheRefreshRetriesPurgeAndKeepsRacingQueueUpdate(t *testing.T) {
	d := testkit.New(t)
	ctx := context.Background()
	path := "/retail/character/123456789012/"
	at := time.Now().UTC()
	d.Exec(t, `INSERT INTO marketlens_import.hourly_armory_cache(path,queued_at) VALUES($1,$2)`, path, at)
	good, race := false, false
	c := CacheRefresher{Origin: "http://127.0.0.1:8080", Zone: "zone", Token: "token", HTTP: &http.Client{Transport: cacheHTTP(func(r *http.Request) (*http.Response, error) {
		status, body := 200, "https://wowcensus.io"+path
		if r.URL.Host == "api.cloudflare.com" {
			if r.Header.Get("Authorization") != "Bearer token" {
				t.Fatal("missing purge auth")
			}
			body = `{"success":true}`
			if !good {
				status = 500
				body = `{"success":false}`
			}
			if race {
				d.Exec(t, `UPDATE marketlens_import.hourly_armory_cache SET queued_at=$2 WHERE path=$1`, path, at.Add(time.Minute))
				race = false
			}
		} else if r.Header.Get("X-WoWCensus-Refresh") != "1" || r.Host != "wowcensus.io" {
			t.Fatal("missing legacy refresh headers")
		}
		return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader(body)), Header: http.Header{}}, nil
	})}}
	if _, e := c.Run(ctx, d.Pool); e == nil {
		t.Fatal("purge failure discarded")
	}
	good, race = true, true
	if n, e := c.Run(ctx, d.Pool); e != nil || n != 0 {
		t.Fatal("racing update lost", n, e)
	}
	if n, e := c.Run(ctx, d.Pool); e != nil || n != 1 {
		t.Fatal(n, e)
	}
}
