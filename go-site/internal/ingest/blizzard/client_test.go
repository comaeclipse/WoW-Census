package blizzard

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"
)

type roundTrip func(*http.Request) (*http.Response, error)

func (f roundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }
func TestOAuthRefreshAndRetryAfter(t *testing.T) {
	c, err := New([]Credential{{"id", "secret", "eu"}}, 8)
	if err != nil {
		t.Fatal(err)
	}
	tokens, requests := 0, 0
	waited := time.Duration(0)
	c.Sleep = func(_ context.Context, d time.Duration) error { waited += d; return nil }
	c.HTTP = &http.Client{Transport: roundTrip(func(r *http.Request) (*http.Response, error) {
		status := 200
		body := `{"id":1}`
		h := http.Header{}
		if r.URL.Host == "oauth.battle.net" {
			tokens++
			body = `{"access_token":"token","expires_in":3600}`
			if id, secret, ok := r.BasicAuth(); !ok || id != "id" || secret != "secret" {
				t.Error("missing OAuth basic auth")
			}
		} else {
			requests++
			if r.Header.Get("Authorization") != "Bearer token" {
				t.Error("missing bearer")
			}
			if requests == 1 {
				status = 401
			}
			if requests == 2 {
				status = 429
				h.Set("Retry-After", "2")
			}
		}
		return &http.Response{StatusCode: status, Header: h, Body: io.NopCloser(strings.NewReader(body))}, nil
	})}
	response, err := c.Get(context.Background(), "https://eu.api.blizzard.com/profile/wow/character/a/b?namespace=profile-eu")
	if err != nil {
		t.Fatal(err)
	}
	if response.Status != 200 || tokens != 2 || requests != 3 || waited < 2*time.Second {
		t.Fatal(response.Status, tokens, requests, waited)
	}
	if _, err = c.Get(context.Background(), "https://us.api.blizzard.com/data/wow/x"); err == nil {
		t.Fatal("regional credential used across regions")
	}
}
