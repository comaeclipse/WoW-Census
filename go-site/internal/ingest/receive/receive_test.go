package receive

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/bcrypt"
	"wowcensus.io/go-site/internal/ingest/staging"
)

func server(t *testing.T) *Server {
	t.Helper()
	files, err := staging.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	events, err := staging.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	hash, err := bcrypt.GenerateFromPassword([]byte("password"), bcrypt.MinCost)
	if err != nil {
		t.Fatal(err)
	}
	return &Server{Files: files, Events: events, PasswordHash: string(hash), SessionKey: []byte(strings.Repeat("x", 32))}
}
func csrf(t *testing.T, b string) string {
	t.Helper()
	m := regexp.MustCompile(`name="csrf" value="([^"]+)"`).FindStringSubmatch(b)
	if len(m) != 2 {
		t.Fatal("missing CSRF", b)
	}
	return m[1]
}

func TestUploadAuthenticatesAndDurablyStoresOnly(t *testing.T) {
	s := server(t)
	get := httptest.NewRecorder()
	s.ServeHTTP(get, httptest.NewRequest(http.MethodGet, "/upload", nil))
	cookie := get.Result().Cookies()[0]
	nonce := csrf(t, get.Body.String())
	form := url.Values{"action": {"login"}, "csrf": {nonce}, "password": {"password"}}
	r := httptest.NewRequest(http.MethodPost, "/upload", strings.NewReader(form.Encode()))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	r.AddCookie(cookie)
	login := httptest.NewRecorder()
	s.ServeHTTP(login, r)
	if login.Code != http.StatusSeeOther {
		t.Fatal(login.Code, login.Body.String())
	}
	cookie = login.Result().Cookies()[0]
	page := httptest.NewRecorder()
	r = httptest.NewRequest(http.MethodGet, "/upload", nil)
	r.AddCookie(cookie)
	s.ServeHTTP(page, r)
	nonce = csrf(t, page.Body.String())
	var b bytes.Buffer
	w := multipart.NewWriter(&b)
	_ = w.WriteField("action", "upload")
	_ = w.WriteField("csrf", nonce)
	f, err := w.CreateFormFile("files[]", "WoWCensus.lua")
	if err != nil {
		t.Fatal(err)
	}
	payload := []byte("WoWCensusDB = { realms = {} }")
	if _, err = f.Write(payload); err != nil {
		t.Fatal(err)
	}
	w.Close()
	r = httptest.NewRequest(http.MethodPost, "/upload", &b)
	r.Header.Set("Content-Type", w.FormDataContentType())
	r.AddCookie(cookie)
	accepted := httptest.NewRecorder()
	s.ServeHTTP(accepted, r)
	if accepted.Code != http.StatusAccepted {
		t.Fatal(accepted.Code, accepted.Body.String())
	}
	n := 0
	if err = s.Files.Walk(func(key string) error {
		n++
		in, err := s.Files.Read(key)
		if err == nil && (!bytes.Equal(in.Payload, payload) || in.Edition != "unclassified" || in.Filename != "WoWCensus.lua") {
			t.Fatal(in)
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Fatalf("files=%d", n)
	}
	// No store, database, or identity resolver is constructed by this endpoint.
}

type transport func(*http.Request) (*http.Response, error)

func (f transport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }
func signed(t *testing.T, key ed25519.PrivateKey, b []byte, at int64) *http.Request {
	t.Helper()
	r := httptest.NewRequest(http.MethodPost, "/discord/interactions", bytes.NewReader(b))
	ts := strconv.FormatInt(at, 10)
	r.Header.Set("X-Signature-Timestamp", ts)
	r.Header.Set("X-Signature-Ed25519", hex.EncodeToString(ed25519.Sign(key, append([]byte(ts), b...))))
	return r
}

func TestDiscordPersistsBeforeDeferredAckAndResumesDownload(t *testing.T) {
	s := server(t)
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	s.DiscordPublicKey = pub
	b := []byte(`{"id":"42","type":2,"application_id":"app","token":"private-token","user":{"id":"player"},"data":{"name":"submit","options":[{"name":"file","value":"12"}],"resolved":{"attachments":{"12":{"filename":"WoWCensus.lua","size":31,"url":"https://cdn.discordapp.com/attachments/file"}}}}}`)
	w := httptest.NewRecorder()
	s.ServeHTTP(w, signed(t, priv, b, time.Now().Unix()))
	var response struct {
		Type int `json:"type"`
	}
	if err = json.Unmarshal(w.Body.Bytes(), &response); err != nil || response.Type != 5 {
		t.Fatal(w.Code, w.Body.String())
	}
	n := 0
	if err = s.Events.Walk(func(string) error { n++; return nil }); err != nil || n != 1 {
		t.Fatal("event not durable before ack", n, err)
	}
	// A new receiver shares only durable files, not a request goroutine.
	restarted := &Server{Files: s.Files, Events: s.Events}
	downloads, completions := 0, 0
	restarted.Client = &http.Client{Transport: transport(func(r *http.Request) (*http.Response, error) {
		body := ""
		if r.URL.Host == "cdn.discordapp.com" {
			downloads++
			body = "WoWCensusDB = { realms = {} }"
		} else if r.URL.Host == "discord.com" && r.Method == http.MethodPatch {
			completions++
		} else {
			t.Fatal("unexpected request", r.URL.Host)
		}
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(body)), Header: http.Header{}}, nil
	})}
	if err = restarted.DrainDiscord(context.Background()); err != nil {
		t.Fatal(err)
	}
	if downloads != 1 || completions != 1 {
		t.Fatal(downloads, completions)
	}
	n = 0
	_ = s.Files.Walk(func(key string) error {
		n++
		in, err := s.Files.Read(key)
		if in.Author != "player" || in.Kind != "manual_file_v1" {
			t.Fatal(in)
		}
		return err
	})
	if n != 1 {
		t.Fatal("attachment not stored")
	}
	w = httptest.NewRecorder()
	s.ServeHTTP(w, signed(t, priv, b, time.Now().Unix()))
	if err = restarted.DrainDiscord(context.Background()); err != nil {
		t.Fatal(err)
	}
	if downloads != 1 {
		t.Fatal("duplicate interaction downloaded again")
	}
}

func TestDiscordRejectsInvalidSignatureAndDoesNotAckFailedStorage(t *testing.T) {
	s := server(t)
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	s.DiscordPublicKey = pub
	b := []byte(`{"id":"42","type":2,"application_id":"app","token":"token","data":{"name":"submit"}}`)
	w := httptest.NewRecorder()
	request := signed(t, priv, b, time.Now().Unix())
	request.Header.Set("X-Signature-Ed25519", strings.Repeat("00", 64))
	s.ServeHTTP(w, request)
	if w.Code != http.StatusUnauthorized {
		t.Fatal(w.Code)
	}
	s.Events.Root += "/missing"
	w = httptest.NewRecorder()
	s.ServeHTTP(w, signed(t, priv, b, time.Now().Unix()))
	if w.Code != http.StatusServiceUnavailable {
		t.Fatal("acknowledged unpersisted event", w.Code)
	}
}
