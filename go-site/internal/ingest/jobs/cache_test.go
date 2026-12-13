package jobs

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"
	"wowcensus.io/go-site/internal/testkit"
)

type cacheHTTP func(*http.Request) (*http.Response, error)

func (f cacheHTTP) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestCensusPublication(t *testing.T) {
	d := testkit.New(t)
	ctx := context.Background()
	check := func(n int) {
		t.Helper()
		var got int
		if e := d.Pool.QueryRow(ctx, "select count(*) from marketlens_import.hourly_armory_cache").Scan(&got); e != nil || got != n {
			t.Fatal(got, n, e)
		}
	}
	d.Exec(t, `BEGIN; INSERT INTO wc.serve_page VALUES('census:forever','{"Stamp":1}',now()); ROLLBACK`)
	check(0)
	d.Exec(t, `INSERT INTO wc.serve_page VALUES ('census:forever','{"Stamp":1}',now()),
 ('realms:classic-progression','{"Rows":[{"path":"/tbc/realms/us/example"},{"path":"//bad"}]}',now()),
 ('guilds:mop-classic','{}',now()),('combos:classic-beta','{}',now()),('ah:classic','{}',now());
 INSERT INTO wc.home_activity_stats VALUES ('forever',1,1,0,'{1}',1,now());
 INSERT INTO wc.serve_zone VALUES('classic','test','zone',1,1,1);`)
	check(10)
	calls := 0
	c := CacheRefresher{Origin: "http://127.0.0.1", Token: "t", Zone: "z", HTTP: &http.Client{Transport: cacheHTTP(func(r *http.Request) (*http.Response, error) {
		calls++
		body := "https://wowcensus.io" + r.URL.Path
		if r.URL.Host == "api.cloudflare.com" {
			var req struct{ Files []string }
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil || len(req.Files) != 10 {
				t.Fatal(err, req)
			}
			for _, u := range req.Files {
				if !censusRoute.MatchString(strings.TrimPrefix(u, "https://wowcensus.io")) {
					t.Fatal(u)
				}
			}
			body = `{"success":true}`
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body)), Header: http.Header{}}, nil
	})}}
	run := func(want int64) {
		t.Helper()
		if n, e := c.Run(ctx, d.Pool); e != nil || n != want {
			t.Fatal(n, e)
		}
	}
	run(0)
	d.Exec(t, "UPDATE marketlens_import.hourly_armory_cache SET queued_at=now()-interval '1 minute'")
	run(0)
	if calls != 0 {
		t.Fatal("purge before web drain")
	}
	d.Exec(t, "DELETE FROM wc.page_invalidation WHERE scope='census_publish'")
	run(10)
	if calls != 8 {
		t.Fatal(calls)
	}
	d.Exec(t, `UPDATE wc.serve_page SET body='{"Stamp":2}' WHERE key='census:forever';
 UPDATE wc.home_activity_stats SET calculated_at=now();`)
	check(0)
	d.Exec(t, `UPDATE wc.serve_page SET body='{"Rows":[]}' WHERE key='realms:classic-progression';
 DELETE FROM wc.serve_zone;`)
	check(4)
}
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
