// Package blizzard provides bounded, region-aware OAuth requests for native
// ingestion jobs. No token, credential, signed URL or response body is logged.
package blizzard

import (
	"bytes"
	"context"
	"encoding/json"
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

type Credential struct{ ID, Secret, Region string }
type slot struct {
	Credential
	token         string
	expires, next time.Time
	mu            sync.Mutex
}
type Response struct {
	Status int
	Body   json.RawMessage
	Header http.Header
}
type Client struct {
	HTTP                 *http.Client
	Rate                 float64
	BridgeURL, BridgeKey string
	Sleep                func(context.Context, time.Duration) error
	mu                   sync.Mutex
	slots                []*slot
	cursor               int
	bridgeNext           time.Time
}

func New(credentials []Credential, rate float64) (*Client, error) {
	if rate <= 0 || rate > 100 {
		return nil, fmt.Errorf("blizzard rate must be in (0,100]")
	}
	if len(credentials) == 0 {
		return nil, fmt.Errorf("blizzard credentials are required")
	}
	c := &Client{Rate: rate}
	for _, v := range credentials {
		if v.ID == "" || v.Secret == "" {
			return nil, fmt.Errorf("incomplete Blizzard credential")
		}
		c.slots = append(c.slots, &slot{Credential: v})
	}
	return c, nil
}

func CredentialsFromEnv() []Credential {
	names := []string{"BLIZZARD_CLIENT_ID"}
	var extra []string
	pattern := regexp.MustCompile(`^BLIZZARD_CLIENT_ID_(?:[0-9]+|(?:US|EU|KR|TW)(?:_[0-9]+)?)$`)
	for _, entry := range os.Environ() {
		key, _, _ := strings.Cut(entry, "=")
		if pattern.MatchString(key) {
			extra = append(extra, key)
		}
	}
	sort.Strings(extra)
	names = append(names, extra...)
	var out []Credential
	seen := map[string]bool{}
	add := func(id, secret, region string) {
		if id != "" && secret != "" && !seen[id] {
			seen[id] = true
			out = append(out, Credential{id, secret, region})
		}
	}
	for _, key := range names {
		region := ""
		for _, r := range []string{"US", "EU", "KR", "TW"} {
			if strings.HasPrefix(key, "BLIZZARD_CLIENT_ID_"+r) {
				region = strings.ToLower(r)
			}
		}
		add(os.Getenv(key), os.Getenv(strings.Replace(key, "CLIENT_ID", "CLIENT_SECRET", 1)), region)
	}
	for _, pair := range strings.FieldsFunc(os.Getenv("BLIZZARD_API_KEYS"), func(r rune) bool { return r == ',' || r == ';' || r == '\n' }) {
		id, secret, ok := strings.Cut(strings.TrimSpace(pair), ":")
		if ok {
			add(id, secret, "")
		}
	}
	return out
}

func (c *Client) wait(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return ctx.Err()
	}
	if c.Sleep != nil {
		return c.Sleep(ctx, d)
	}
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}
func (c *Client) http() *http.Client {
	if c.HTTP != nil {
		return c.HTTP
	}
	return &http.Client{Timeout: 90 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
}
func (c *Client) acquire(ctx context.Context, region string) (*slot, error) {
	c.mu.Lock()
	var selected *slot
	for offset := range len(c.slots) {
		i := (c.cursor + offset) % len(c.slots)
		s := c.slots[i]
		if s.Region == "" || s.Region == region {
			selected = s
			c.cursor = (i + 1) % len(c.slots)
			break
		}
	}
	if selected == nil {
		c.mu.Unlock()
		return nil, fmt.Errorf("no Blizzard credential for region %s", region)
	}
	now := time.Now()
	due := selected.next
	if due.Before(now) {
		due = now
	}
	selected.next = due.Add(time.Duration(float64(time.Second) / c.Rate))
	c.mu.Unlock()
	return selected, c.wait(ctx, time.Until(due))
}
func (c *Client) token(ctx context.Context, s *slot) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.token != "" && time.Now().Before(s.expires) {
		return s.token, nil
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "https://oauth.battle.net/token", strings.NewReader("grant_type=client_credentials"))
	if err != nil {
		return "", err
	}
	req.SetBasicAuth(s.ID, s.Secret)
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, err := c.http().Do(req)
	if err != nil {
		return "", fmt.Errorf("blizzard OAuth transport failed")
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	if err != nil {
		return "", err
	}
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("blizzard OAuth status %d", resp.StatusCode)
	}
	var in struct {
		Token   string `json:"access_token"`
		Expires int64  `json:"expires_in"`
	}
	if json.Unmarshal(b, &in) != nil || in.Token == "" {
		return "", fmt.Errorf("invalid Blizzard OAuth response")
	}
	if in.Expires <= 30 {
		in.Expires = 60
	}
	s.token = in.Token
	s.expires = time.Now().Add(time.Duration(in.Expires-30) * time.Second)
	return s.token, nil
}
func retryDelay(h http.Header, attempt int) time.Duration {
	if raw := h.Get("Retry-After"); raw != "" {
		if n, err := strconv.Atoi(raw); err == nil && n >= 0 {
			return time.Duration(n) * time.Second
		}
		if at, err := http.ParseTime(raw); err == nil && at.After(time.Now()) {
			return time.Until(at)
		}
	}
	return time.Duration(1<<attempt) * time.Second
}

func (c *Client) Get(ctx context.Context, raw string) (Response, error) {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.User != nil || u.Port() != "" {
		return Response{}, fmt.Errorf("invalid Blizzard request URL")
	}
	region := strings.TrimSuffix(u.Hostname(), ".api.blizzard.com")
	switch region {
	case "us", "eu", "kr", "tw":
	default:
		return Response{}, fmt.Errorf("invalid Blizzard API region")
	}
	if c.BridgeURL != "" && (region == "us" || region == "eu") && bridgeable(u) {
		return c.bridge(ctx, raw)
	}
	for attempt := 0; attempt < 5; attempt++ {
		s, err := c.acquire(ctx, region)
		if err != nil {
			return Response{}, err
		}
		token, err := c.token(ctx, s)
		if err != nil {
			return Response{}, err
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, raw, nil)
		if err != nil {
			return Response{}, err
		}
		req.Header.Set("Authorization", "Bearer "+token)
		resp, err := c.http().Do(req)
		if err != nil {
			if ctx.Err() != nil {
				return Response{}, ctx.Err()
			}
			if err = c.wait(ctx, time.Duration(1<<attempt)*time.Second); err != nil {
				return Response{}, err
			}
			continue
		}
		b, err := io.ReadAll(io.LimitReader(resp.Body, (64<<20)+1))
		resp.Body.Close()
		if err != nil {
			return Response{}, err
		}
		if len(b) > 64<<20 {
			return Response{}, fmt.Errorf("blizzard response exceeds 64 MiB budget")
		}
		if resp.StatusCode == http.StatusUnauthorized {
			s.mu.Lock()
			if s.token == token {
				s.token = ""
			}
			s.mu.Unlock()
			continue
		}
		if resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode >= 500 {
			delay := retryDelay(resp.Header, attempt)
			c.mu.Lock()
			until := time.Now().Add(delay)
			if s.next.Before(until) {
				s.next = until
			}
			c.mu.Unlock()
			if err = c.wait(ctx, delay); err != nil {
				return Response{}, err
			}
			continue
		}
		return Response{resp.StatusCode, b, resp.Header.Clone()}, nil
	}
	return Response{}, fmt.Errorf("blizzard request retry budget exhausted")
}

func (c *Client) bridge(ctx context.Context, raw string) (Response, error) {
	u, err := url.Parse(c.BridgeURL)
	if err != nil || u.Host == "" || u.User != nil || (u.Scheme != "https" && (u.Scheme != "http" || u.Hostname() != "127.0.0.1")) || c.BridgeKey == "" {
		return Response{}, fmt.Errorf("invalid Armory bridge configuration")
	}
	body, _ := json.Marshal(map[string]string{"url": raw})
	for attempt := 0; attempt < 5; attempt++ {
		c.mu.Lock()
		due := c.bridgeNext
		if due.Before(time.Now()) {
			due = time.Now()
		}
		c.bridgeNext = due.Add(time.Duration(float64(time.Second) / c.Rate))
		c.mu.Unlock()
		if err = c.wait(ctx, time.Until(due)); err != nil {
			return Response{}, err
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(c.BridgeURL, "/")+"/internal/profile", bytes.NewReader(body))
		if err != nil {
			return Response{}, err
		}
		req.Header.Set("Authorization", "Bearer "+c.BridgeKey)
		req.Header.Set("Content-Type", "application/json")
		resp, err := c.http().Do(req)
		if err != nil {
			return Response{}, fmt.Errorf("armory bridge transport failed")
		}
		b, err := io.ReadAll(io.LimitReader(resp.Body, (64<<20)+1))
		resp.Body.Close()
		if err != nil {
			return Response{}, err
		}
		if len(b) > 64<<20 {
			return Response{}, fmt.Errorf("armory bridge response exceeds budget")
		}
		var in struct {
			Status int             `json:"status"`
			Body   json.RawMessage `json:"body"`
		}
		if json.Unmarshal(b, &in) != nil {
			return Response{}, fmt.Errorf("invalid Armory bridge response")
		}
		status := in.Status
		if resp.StatusCode != http.StatusOK {
			status = resp.StatusCode
		}
		if status == 429 || status >= 500 {
			if err = c.wait(ctx, retryDelay(resp.Header, attempt)); err != nil {
				return Response{}, err
			}
			continue
		}
		return Response{status, in.Body, resp.Header.Clone()}, nil
	}
	return Response{}, fmt.Errorf("armory bridge retry budget exhausted")
}

func bridgeable(u *url.URL) bool {
	return strings.HasPrefix(u.Path, "/profile/wow/character/") && strings.HasPrefix(u.Query().Get("namespace"), "profile")
}
