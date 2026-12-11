// Package raiderio implements the legacy discovery API's bounded HTTP policy.
package raiderio

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"
	"wowcensus.io/go-site/internal/ingest/blizzard"
)

type Client struct {
	Key   string
	HTTP  *http.Client
	Sleep func(context.Context, time.Duration) error
	mu    sync.Mutex
	next  time.Time
}

func (c *Client) wait(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return nil
	}
	if c.Sleep != nil {
		return c.Sleep(ctx, d)
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}
func (c *Client) Get(ctx context.Context, raw string) (blizzard.Response, error) {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.Host != "raider.io" || u.User != nil || !strings.HasPrefix(u.Path, "/api/v1/mythic-plus/") {
		return blizzard.Response{}, fmt.Errorf("invalid Raider.IO resource")
	}
	if c.Key == "" {
		return blizzard.Response{}, fmt.Errorf("raider.io API key required")
	}
	q := u.Query()
	q.Set("access_key", c.Key)
	u.RawQuery = q.Encode()
	client := c.HTTP
	if client == nil {
		client = &http.Client{Timeout: 20 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	}
	for attempt := 0; attempt < 3; attempt++ {
		c.mu.Lock()
		now := time.Now()
		at := c.next
		if at.Before(now) {
			at = now
		}
		c.next = at.Add(250 * time.Millisecond)
		c.mu.Unlock()
		if err = c.wait(ctx, time.Until(at)); err != nil {
			return blizzard.Response{}, err
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
		if err != nil {
			return blizzard.Response{}, fmt.Errorf("raider.io request failed")
		}
		req.Header.Set("User-Agent", "WoWCensus/1.0 character discovery")
		req.Header.Set("Accept", "application/json")
		resp, err := client.Do(req)
		if err != nil {
			if ctx.Err() != nil {
				return blizzard.Response{}, ctx.Err()
			}
			if err = c.wait(ctx, time.Second<<attempt); err != nil {
				return blizzard.Response{}, err
			}
			continue
		}
		body, e := io.ReadAll(io.LimitReader(resp.Body, (64<<20)+1))
		resp.Body.Close()
		if e != nil || len(body) > 64<<20 {
			return blizzard.Response{}, fmt.Errorf("raider.io response exceeds read budget")
		}
		if resp.StatusCode == 429 || resp.StatusCode == 500 || resp.StatusCode == 502 || resp.StatusCode == 503 || resp.StatusCode == 504 {
			delay := time.Second << attempt
			retry := resp.Header.Get("Retry-After")
			if n, e := strconv.ParseInt(retry, 10, 32); e == nil && n >= 0 {
				delay = time.Duration(n) * time.Second
			} else if t, e := http.ParseTime(retry); e == nil {
				delay = time.Until(t)
			}
			if delay > 120*time.Second {
				return blizzard.Response{}, fmt.Errorf("raider.io retry delay exceeds job budget")
			}
			if err = c.wait(ctx, delay); err != nil {
				return blizzard.Response{}, err
			}
			continue
		}
		return blizzard.Response{Status: resp.StatusCode, Body: body, Header: resp.Header.Clone()}, nil
	}
	return blizzard.Response{}, fmt.Errorf("raider.io request retry budget exhausted")
}
