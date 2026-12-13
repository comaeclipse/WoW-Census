package jobs

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"github.com/jackc/pgx/v5/pgxpool"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"
)

type CacheRefresher struct {
	Origin, Host, Zone, Token string
	HTTP                      *http.Client
}

// Only published census routes may use the purge-only path. Individual
// realm pages use the same model as the index. Rendering them all would
// compete with ingestion. JSON has no HTML canonical link to validate.
var censusRoute = regexp.MustCompile(`^/(?:$|(?:forever|forever-beta|classic|tbc|mop|retail|hardcore|sod)/(?:census\.json|geography|guilds|combos|realms(?:/[a-z]+/(?:[a-zA-Z0-9_-]|%[89A-Fa-f][0-9A-Fa-f])+)?)?$)`)

func (c *CacheRefresher) Run(ctx context.Context, p *pgxpool.Pool) (int64, error) {
	u, e := url.Parse(c.Origin)
	if e != nil || u.User != nil || u.RawQuery != "" || u.Fragment != "" || (u.Hostname() != "127.0.0.1" && u.Hostname() != "localhost" && u.Hostname() != "::1") || (u.Scheme != "http" && u.Scheme != "https") {
		return 0, fmt.Errorf("cache origin must be an explicit loopback URL")
	}
	if c.Token == "" || c.Zone == "" {
		return 0, fmt.Errorf("cache refresh requires CF_ZONE_ID and CF_API_TOKEN")
	}
	host := c.Host
	if host == "" {
		host = "wowcensus.io"
	}
	if strings.ContainsAny(host, "/\r\n") {
		return 0, fmt.Errorf("invalid public cache host")
	}
	client := c.HTTP
	if client == nil {
		client = &http.Client{Timeout: 3 * time.Minute, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Minute)
	defer cancel()
	if _, e = p.Exec(ctx, `DELETE FROM marketlens_import.hourly_armory_cache WHERE queued_at<now()-interval '2 hours'`); e != nil {
		return 0, e
	}
	rows, e := p.Query(ctx, `SELECT path,queued_at FROM marketlens_import.hourly_armory_cache ORDER BY queued_at,path LIMIT 25`)
	if e != nil {
		return 0, e
	}
	type page struct {
		path string
		at   time.Time
	}
	pages := []page{}
	for rows.Next() {
		var v page
		if e = rows.Scan(&v.path, &v.at); e != nil {
			rows.Close()
			return 0, e
		}
		pages = append(pages, v)
	}
	e = rows.Err()
	rows.Close()
	if e != nil {
		return 0, e
	}
	refreshed := []page{}
	// Read after taking the queue snapshot. Wait for the one-second web
	// drain, including Redis eviction, before letting the edge refill.
	var pending bool
	for _, v := range pages {
		if censusRoute.MatchString(v.path) {
			if err := p.QueryRow(ctx, `SELECT EXISTS (SELECT FROM wc.page_invalidation WHERE scope='census_publish')`).Scan(&pending); err != nil {
				return 0, err
			}
			break
		}
	}
	var count int64
	for _, v := range pages {
		if !strings.HasPrefix(v.path, "/") || strings.HasPrefix(v.path, "//") || strings.ContainsAny(v.path, "?#\r\n") {
			return count, fmt.Errorf("invalid queued cache path")
		}
		if censusRoute.MatchString(v.path) {
			if pending || time.Since(v.at) < 10*time.Second {
				continue
			}
			if strings.Contains(v.path, "/realms/") || strings.HasSuffix(v.path, "/census.json") {
				refreshed = append(refreshed, v)
				continue
			}
		}
		req, e := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(c.Origin, "/")+v.path, nil)
		if e != nil {
			return count, e
		}
		req.Host = host
		req.Header.Set("X-WoWCensus-Refresh", "1")
		req.Header.Set("Accept", "text/html")
		resp, e := client.Do(req)
		if e != nil {
			continue
		}
		body, e := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
		resp.Body.Close()
		if e != nil {
			continue
		}
		if resp.StatusCode == 404 || resp.StatusCode == 410 {
			tag, e := p.Exec(ctx, `DELETE FROM marketlens_import.hourly_armory_cache WHERE path=$1 AND queued_at=$2`, v.path, v.at)
			if e != nil {
				return count, e
			}
			count += tag.RowsAffected()
			continue
		}
		if resp.StatusCode == 200 && bytes.Contains(body, []byte("https://"+host+v.path)) {
			refreshed = append(refreshed, v)
		}
	}
	if len(refreshed) == 0 {
		return count, nil
	}
	files := []string{}
	for _, v := range refreshed {
		files = append(files, "https://"+host+v.path)
	}
	body, _ := json.Marshal(map[string]any{"files": files})
	req, e := http.NewRequestWithContext(ctx, http.MethodPost, "https://api.cloudflare.com/client/v4/zones/"+url.PathEscape(c.Zone)+"/purge_cache", bytes.NewReader(body))
	if e != nil {
		return count, e
	}
	req.Header.Set("Authorization", "Bearer "+c.Token)
	req.Header.Set("Content-Type", "application/json")
	resp, e := client.Do(req)
	if e != nil {
		return count, fmt.Errorf("cache purge transport failed")
	}
	raw, e := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	resp.Body.Close()
	var result struct {
		Success bool `json:"success"`
	}
	if e != nil || resp.StatusCode < 200 || resp.StatusCode >= 300 || json.Unmarshal(raw, &result) != nil || !result.Success {
		return count, fmt.Errorf("cache purge failed")
	}
	for _, v := range refreshed {
		tag, e := p.Exec(ctx, `DELETE FROM marketlens_import.hourly_armory_cache WHERE path=$1 AND queued_at=$2`, v.path, v.at)
		if e != nil {
			return count, e
		}
		count += tag.RowsAffected()
	}
	return count, nil
}
