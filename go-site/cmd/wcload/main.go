// Command wcload simulates a crawler against a running WoWCensus server.
// It fetches the home page, follows same-host links, and mixes in missing URLs
// and cache-busting query strings. It prints status counts and latency.
//
//	wcload -base http://127.0.0.1:8090 -c 8 -n 200
package main

import (
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

func main() {
	base := flag.String("base", "http://127.0.0.1:8090", "server origin")
	concurrency := flag.Int("c", 8, "concurrent fetches")
	n := flag.Int("n", 200, "requests to make")
	timeout := flag.Duration("timeout", 10*time.Second, "per-request timeout")
	flag.Parse()
	if *concurrency < 1 || *n < 1 {
		fmt.Fprintln(os.Stderr, "wcload: -c and -n must be at least 1")
		os.Exit(2)
	}
	origin, err := url.Parse(*base)
	if err != nil || origin.Host == "" || (origin.Scheme != "http" && origin.Scheme != "https") {
		fmt.Fprintf(os.Stderr, "wcload: bad -base %q\n", *base)
		os.Exit(2)
	}
	client := &http.Client{Timeout: *timeout, CheckRedirect: func(req *http.Request, via []*http.Request) error {
		if len(via) > 5 {
			return fmt.Errorf("too many redirects")
		}
		return nil
	}}

	seeds := []string{"/", "/forever/", "/forever/talents", "/forever/gear", "/forever/guilds", "/forever/paladin/", "/forever/human/",
		"/retail/", "/retail/talents", "/retail/gear", "/retail/guilds", "/retail/paladin/", "/retail/human/",
		"/classic/", "/classic/talents", "/classic/warrior/", "/classic/human/", "/classic/guilds",
		"/tbc/", "/tbc/talents", "/tbc/paladin/", "/tbc/human/", "/tbc/guilds",
		"/sod/", "/hardcore/", "/mop/", "/no-such-page", "/forever/character/1", "/forever/item/1",
		"/?wc=1", "/forever/talents?page=2"}
	var paths []string
	seen := map[string]bool{}
	add := func(raw string) {
		if len(paths) >= *n {
			return
		}
		u, err := origin.Parse(raw)
		if err != nil || u.Host != origin.Host || (u.Scheme != "http" && u.Scheme != "https") {
			return
		}
		u.Fragment = ""
		key := u.RequestURI()
		if seen[key] {
			return
		}
		seen[key] = true
		paths = append(paths, key)
	}
	for _, s := range seeds {
		add(s)
	}
	if resp, err := client.Get(origin.String()); err == nil {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		resp.Body.Close()
		for _, href := range extractLinks(body) {
			add(href)
		}
	}
	// A second pass: the first fetched page's links, then one more hop from
	// the first handful, capped by -n. Keeps the crawl on this host.
	if len(paths) > 0 {
		hop := paths
		if len(hop) > 20 {
			hop = hop[:20]
		}
		for _, p := range hop {
			if len(paths) >= *n {
				break
			}
			resp, err := client.Get(origin.Scheme + "://" + origin.Host + p)
			if err != nil {
				continue
			}
			body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
			resp.Body.Close()
			for _, href := range extractLinks(body) {
				add(href)
			}
		}
	}
	if len(paths) == 0 {
		fmt.Fprintln(os.Stderr, "wcload: no urls")
		os.Exit(1)
	}
	unique := append([]string(nil), paths...)
	for len(paths) < *n {
		paths = append(paths, unique...)
	}
	paths = paths[:*n]

	type result struct {
		url   string
		code  int
		lat   time.Duration
		err   bool
		cache string
		db    time.Duration
	}
	jobs := make(chan string)
	results := make(chan result, len(paths))
	var wg sync.WaitGroup
	workers := *concurrency
	if workers > len(paths) {
		workers = len(paths)
	}
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for p := range jobs {
				start := time.Now()
				resp, err := client.Get(origin.Scheme + "://" + origin.Host + p)
				d := time.Since(start)
				if err != nil {
					results <- result{lat: d, err: true}
					continue
				}
				io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<20))
				resp.Body.Close()
				results <- result{url: p, code: resp.StatusCode, lat: d, cache: resp.Header.Get("X-Cache"), db: dbTime(resp)}
			}
		}()
	}
	for _, p := range paths {
		jobs <- p
	}
	close(jobs)
	wg.Wait()
	close(results)

	var all, uncached, cached, db []time.Duration
	status := map[int]int{}
	cacheHit, cacheMiss, errs := 0, 0, 0
	var rows []result
	for r := range results {
		all = append(all, r.lat)
		rows = append(rows, r)
		if r.err {
			errs++
			continue
		}
		status[r.code]++
		switch {
		case strings.Contains(r.cache, "MISS"):
			cacheMiss++
			uncached = append(uncached, r.lat)
			if r.db > 0 {
				db = append(db, r.db)
			}
		case strings.Contains(r.cache, "HIT"):
			cacheHit++
			cached = append(cached, r.lat)
		}
	}
	sort.Slice(all, func(i, j int) bool { return all[i] < all[j] })
	fmt.Printf("requests %d  errors %d  cache hit %d  miss %d\n", len(all), errs, cacheHit, cacheMiss)
	var codes []int
	for code := range status {
		codes = append(codes, code)
	}
	sort.Ints(codes)
	for _, code := range codes {
		fmt.Printf("  %d  %d\n", code, status[code])
	}
	printLat := func(name string, lat []time.Duration) {
		if len(lat) == 0 {
			fmt.Printf("%s p50 —  p99 —\n", name)
			return
		}
		sort.Slice(lat, func(i, j int) bool { return lat[i] < lat[j] })
		fmt.Printf("%s p50 %s  p99 %s  max %s\n", name,
			lat[len(lat)/2].Round(time.Millisecond), lat[pct(lat, 0.99)].Round(time.Millisecond), lat[len(lat)-1].Round(time.Millisecond))
	}
	printLat("uncached", uncached)
	printLat("cached  ", cached)
	printLat("db      ", db)
	sort.Slice(rows, func(i, j int) bool { return rows[i].lat > rows[j].lat })
	fmt.Println("slowest")
	nSlow := 10
	if len(rows) < nSlow {
		nSlow = len(rows)
	}
	for _, r := range rows[:nSlow] {
		fmt.Printf("  %s  %d  %s\n", r.lat.Round(time.Millisecond), r.code, r.url)
	}
}

func dbTime(resp *http.Response) time.Duration {
	var sum time.Duration
	for _, v := range resp.Header.Values("X-DB-Ms") {
		ms, err := strconv.Atoi(v)
		if err != nil {
			continue
		}
		sum += time.Duration(ms) * time.Millisecond
	}
	return sum
}

func pct(lat []time.Duration, p float64) int {
	i := int(p * float64(len(lat)-1))
	if i < 0 {
		return 0
	}
	if i >= len(lat) {
		return len(lat) - 1
	}
	return i
}

var reHref = regexp.MustCompile(`(?i)\shref="([^"]+)"`)

func extractLinks(body []byte) []string {
	ms := reHref.FindAllSubmatch(body, -1)
	out := make([]string, 0, len(ms))
	for _, m := range ms {
		href := string(m[1])
		if href == "" || strings.HasPrefix(href, "#") || strings.HasPrefix(strings.ToLower(href), "mailto:") {
			continue
		}
		out = append(out, href)
	}
	return out
}
