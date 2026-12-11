// Package receive implements database-free upload and signed Discord acceptance.
// Files are unclassified source submissions until a separate importer validates
// their collection identity. Receiving a file never marks it imported.
package receive

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path"
	"strings"
	"sync"
	"time"

	"golang.org/x/crypto/bcrypt"
	"wowcensus.io/go-site/internal/ingest/staging"
)

const MaxFile = 25 << 20

type Server struct {
	Files            *staging.Spool
	Events           *staging.Spool
	PasswordHash     string
	SessionKey       []byte // persistent secret; restarting must not mint a new key
	DiscordPublicKey ed25519.PublicKey
	Client           *http.Client
	Guard            func() error
	mu               sync.Mutex
	failures         map[string][]time.Time
	Slots            chan struct{}
	discordRetry     map[string]time.Time
}

func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "private, no-store")
	w.Header().Set("Cloudflare-CDN-Cache-Control", "no-store")
	w.Header().Set("X-Accel-Expires", "0")
	w.Header().Set("X-Frame-Options", "DENY")
	w.Header().Set("Referrer-Policy", "no-referrer")
	if s.Slots != nil {
		select {
		case s.Slots <- struct{}{}:
			defer func() { <-s.Slots }()
		default:
			w.Header().Set("Retry-After", "5")
			http.Error(w, "busy", http.StatusServiceUnavailable)
			return
		}
	}
	switch r.URL.Path {
	case "/upload/":
		http.Redirect(w, r, "/upload", http.StatusMovedPermanently)
	case "/upload":
		s.upload(w, r)
	case "/discord/interactions":
		s.discord(w, r)
	default:
		http.NotFound(w, r)
	}
}

type session struct {
	Nonce   string `json:"n"`
	Expires int64  `json:"e"`
	Auth    bool   `json:"a"`
}

func (s *Server) sign(b []byte) []byte {
	h := hmac.New(sha256.New, s.SessionKey)
	h.Write(b)
	return h.Sum(nil)
}
func (s *Server) session(w http.ResponseWriter, r *http.Request) session {
	var sess session
	if c, err := r.Cookie("wci_upload"); err == nil {
		parts := strings.Split(c.Value, ".")
		if len(parts) == 2 {
			b, e1 := base64.RawURLEncoding.DecodeString(parts[0])
			sig, e2 := base64.RawURLEncoding.DecodeString(parts[1])
			if e1 == nil && e2 == nil && hmac.Equal(sig, s.sign(b)) && json.Unmarshal(b, &sess) == nil && sess.Expires > time.Now().Unix() {
				return sess
			}
		}
	}
	b := make([]byte, 24)
	if _, err := rand.Read(b); err != nil {
		return session{}
	}
	sess = session{Nonce: hex.EncodeToString(b), Expires: time.Now().Add(12 * time.Hour).Unix()}
	s.setSession(w, r, sess)
	return sess
}
func (s *Server) setSession(w http.ResponseWriter, r *http.Request, sess session) {
	b, _ := json.Marshal(sess)
	value := base64.RawURLEncoding.EncodeToString(b) + "." + base64.RawURLEncoding.EncodeToString(s.sign(b))
	host := r.Host
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	loopback := host == "localhost" || host == "127.0.0.1" || host == "::1"
	// Public traffic can arrive over HTTP from the local TLS terminator. Keep
	// public cookies Secure without trusting client-supplied proxy headers.
	http.SetCookie(w, &http.Cookie{Name: "wci_upload", Value: value, Path: "/upload", HttpOnly: true, Secure: r.TLS != nil || !loopback, SameSite: http.SameSiteStrictMode, MaxAge: 12 * 3600})
}

func (s *Server) loginAllowed(ip string, failed bool) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.failures == nil {
		s.failures = map[string][]time.Time{}
	}
	now := time.Now()
	if len(s.failures) >= 4096 {
		for key, times := range s.failures {
			if len(times) == 0 || times[len(times)-1].Before(now.Add(-15*time.Minute)) {
				delete(s.failures, key)
			}
		}
	}
	if _, ok := s.failures[ip]; !ok && len(s.failures) >= 4096 {
		return false
	}
	var recent []time.Time
	for _, at := range s.failures[ip] {
		if at.After(now.Add(-15 * time.Minute)) {
			recent = append(recent, at)
		}
	}
	allowed := len(recent) < 8
	if failed && allowed {
		recent = append(recent, now)
	}
	s.failures[ip] = recent
	return allowed
}

func (s *Server) upload(w http.ResponseWriter, r *http.Request) {
	if s.PasswordHash == "" || len(s.SessionKey) < 32 {
		http.NotFound(w, r)
		return
	}
	if r.Method != http.MethodGet && r.Method != http.MethodPost {
		w.Header().Set("Allow", "GET, POST")
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	sess := s.session(w, r)
	if sess.Nonce == "" {
		http.Error(w, "session unavailable", http.StatusServiceUnavailable)
		return
	}
	if r.Method == http.MethodGet {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		if !sess.Auth {
			fmt.Fprintf(w, `<!doctype html><title>Lua file exchange</title><h1>Lua file exchange</h1><form method="post"><input type="hidden" name="action" value="login"><input type="hidden" name="csrf" value="%s"><label>Password <input type="password" name="password" required></label><button>Sign in</button></form>`, sess.Nonce)
		} else {
			fmt.Fprintf(w, `<!doctype html><title>Lua file exchange</title><h1>Lua file exchange</h1><p>Files are stored for later validation. Uploading does not import census data.</p><form method="post" enctype="multipart/form-data"><input type="hidden" name="action" value="upload"><input type="hidden" name="csrf" value="%s"><input type="file" name="files[]" accept=".lua" multiple required><button>Upload</button></form>`, sess.Nonce)
		}
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 32<<20)
	if strings.HasPrefix(r.Header.Get("Content-Type"), "multipart/form-data") {
		if err := r.ParseMultipartForm(1 << 20); err != nil {
			http.Error(w, "invalid or oversized upload", http.StatusBadRequest)
			return
		}
		defer r.MultipartForm.RemoveAll()
	} else if err := r.ParseForm(); err != nil {
		http.Error(w, "invalid form", http.StatusBadRequest)
		return
	}
	if !hmac.Equal([]byte(r.PostFormValue("csrf")), []byte(sess.Nonce)) {
		http.Error(w, "session expired", http.StatusForbidden)
		return
	}
	if r.PostFormValue("action") == "login" {
		ip, _, _ := net.SplitHostPort(r.RemoteAddr) // do not trust spoofable forwarded headers
		if !s.loginAllowed(ip, false) {
			http.Error(w, "too many attempts", http.StatusTooManyRequests)
			return
		}
		hash := strings.Replace(s.PasswordHash, "$2y$", "$2a$", 1)
		if bcrypt.CompareHashAndPassword([]byte(hash), []byte(r.PostFormValue("password"))) != nil {
			s.loginAllowed(ip, true)
			http.Error(w, "wrong password", http.StatusUnauthorized)
			return
		}
		b := make([]byte, 24)
		if _, err := rand.Read(b); err != nil {
			http.Error(w, "session unavailable", http.StatusServiceUnavailable)
			return
		}
		sess.Nonce = hex.EncodeToString(b)
		sess.Auth = true
		s.setSession(w, r, sess)
		http.Redirect(w, r, "/upload", http.StatusSeeOther)
		return
	}
	if !sess.Auth {
		http.Error(w, "sign in required", http.StatusUnauthorized)
		return
	}
	if r.PostFormValue("action") != "upload" {
		http.Error(w, "unsupported action", http.StatusBadRequest)
		return
	}
	if s.Guard != nil {
		if err := s.Guard(); err != nil {
			w.Header().Set("Retry-After", "30")
			http.Error(w, "storage unavailable", http.StatusServiceUnavailable)
			return
		}
	}
	if r.MultipartForm == nil || len(r.MultipartForm.File["files[]"]) == 0 {
		http.Error(w, "choose .lua files", http.StatusBadRequest)
		return
	}
	var accepted []string
	for _, f := range r.MultipartForm.File["files[]"] {
		if !safeLuaName(f.Filename) || f.Size < 1 || f.Size > MaxFile {
			http.Error(w, "only nonempty .lua files up to 25 MiB", http.StatusBadRequest)
			return
		}
		in, err := f.Open()
		if err != nil {
			http.Error(w, "cannot read upload", http.StatusBadRequest)
			return
		}
		b, err := io.ReadAll(io.LimitReader(in, MaxFile+1))
		in.Close()
		if err != nil || len(b) > MaxFile {
			http.Error(w, "cannot read upload", http.StatusBadRequest)
			return
		}
		if _, err = s.keep("upload", f.Filename, "", b); err != nil {
			http.Error(w, "cannot persist upload", http.StatusServiceUnavailable)
			return
		}
		accepted = append(accepted, f.Filename)
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(http.StatusAccepted)
	fmt.Fprintf(w, "<p>Stored for later validation: %s</p>", html.EscapeString(strings.Join(accepted, ", ")))
}

func safeLuaName(name string) bool {
	return len(name) > 0 && len(name) <= 180 && path.Base(strings.ReplaceAll(name, `\`, "/")) == name && strings.HasSuffix(strings.ToLower(name), ".lua") && !strings.ContainsAny(name, "\x00\r\n")
}
func (s *Server) keep(source, name, author string, b []byte) (string, error) {
	return s.Files.Put(staging.Submission{Source: source, ID: staging.Hash(append([]byte(name+"\x00"+author+"\x00"), b...)), Edition: "unclassified", Kind: "manual_file_v1", Filename: name, Author: author, Payload: b})
}

type Interaction struct {
	ID            string `json:"id"`
	Type          int    `json:"type"`
	ApplicationID string `json:"application_id"`
	Token         string `json:"token"`
	User          struct {
		ID       string `json:"id"`
		Username string `json:"username"`
	} `json:"user"`
	Member struct {
		User struct {
			ID       string `json:"id"`
			Username string `json:"username"`
		} `json:"user"`
	} `json:"member"`
	Data struct {
		Name    string `json:"name"`
		Options []struct {
			Name  string `json:"name"`
			Value string `json:"value"`
		} `json:"options"`
		Resolved struct {
			Attachments map[string]struct {
				Filename string `json:"filename"`
				Size     int64  `json:"size"`
				URL      string `json:"url"`
			} `json:"attachments"`
		} `json:"resolved"`
	} `json:"data"`
}

func jsonReply(w http.ResponseWriter, in any) {
	w.Header().Set("Content-Type", "application/json")
	switch v := in.(type) {
	case map[string]int:
		fmt.Fprintf(w, `{"type":%d}`, v["type"])
	case map[string]any:
		if v["type"] == 5 {
			io.WriteString(w, `{"type":5,"data":{"flags":64}}`)
		} else {
			io.WriteString(w, `{"type":4,"data":{"content":"Unknown command.","flags":64}}`)
		}
	}
}
func (s *Server) discord(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	if len(s.DiscordPublicKey) != ed25519.PublicKeySize {
		w.WriteHeader(http.StatusNotFound)
		return
	}
	raw, err := io.ReadAll(io.LimitReader(r.Body, (1<<20)+1))
	if err != nil || len(raw) > 1<<20 {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	ts := r.Header.Get("X-Signature-Timestamp")
	sig, sigErr := hex.DecodeString(r.Header.Get("X-Signature-Ed25519"))
	if ts == "" || sigErr != nil || len(sig) != ed25519.SignatureSize || !ed25519.Verify(s.DiscordPublicKey, append([]byte(ts), raw...), sig) {
		w.WriteHeader(http.StatusUnauthorized)
		io.WriteString(w, "invalid request signature")
		return
	}
	var in Interaction
	if json.Unmarshal(raw, &in) != nil {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	if in.Type == 1 {
		jsonReply(w, map[string]int{"type": 1})
		return
	}
	if in.Type != 2 || in.Data.Name != "submit" {
		jsonReply(w, map[string]any{"type": 4, "data": map[string]any{"content": "Unknown command.", "flags": 64}})
		return
	}
	eventID := in.ID
	if eventID == "" {
		eventID = staging.Hash(raw)
	}
	if s.Guard != nil {
		if err := s.Guard(); err != nil {
			http.Error(w, "storage unavailable", http.StatusServiceUnavailable)
			return
		}
	}
	if _, err = s.Events.Put(staging.Submission{Source: "discord", ID: eventID, Edition: "unclassified", Kind: "discord_event_v1", Payload: raw}); err != nil {
		http.Error(w, "cannot persist interaction", http.StatusServiceUnavailable)
		return
	}
	// Discord's deferred acknowledgement follows durable event storage; no
	// goroutine or database transaction is needed to preserve the submission.
	jsonReply(w, map[string]any{"type": 5, "data": map[string]int{"flags": 64}})
}

func (s *Server) client() *http.Client {
	if s.Client != nil {
		return s.Client
	}
	return &http.Client{Timeout: 60 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
}

// DrainDiscord downloads queued attachments outside HTTP request paths, stores
// the exact bytes, then sends the original interaction's completion response.
// A crash or request failure keeps the durable event for an idempotent retry.
func (s *Server) DrainDiscord(ctx context.Context) error {
	var first error
	err := s.Events.Walk(func(key string) error {
		s.mu.Lock()
		until := s.discordRetry[key]
		s.mu.Unlock()
		if time.Now().Before(until) {
			return ctx.Err()
		}
		err := s.processDiscord(ctx, key)
		if err != nil && ctx.Err() == nil {
			s.mu.Lock()
			if s.discordRetry == nil {
				s.discordRetry = map[string]time.Time{}
			}
			if len(s.discordRetry) < 65536 {
				s.discordRetry[key] = time.Now().Add(time.Minute)
			}
			s.mu.Unlock()
			if first == nil {
				first = fmt.Errorf("event %s retained: %w", key, err)
			}
		} else if err == nil {
			s.mu.Lock()
			delete(s.discordRetry, key)
			s.mu.Unlock()
		}
		return ctx.Err()
	})
	if err != nil {
		return err
	}
	return first
}

func (s *Server) processDiscord(ctx context.Context, key string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if s.Guard != nil {
		if err := s.Guard(); err != nil {
			return err
		}
	}
	event, err := s.Events.Read(key)
	if err != nil {
		return err
	}
	var in Interaction
	if err = json.Unmarshal(event.Payload, &in); err != nil {
		return err
	}
	replies, err := staging.Open(s.Events.Root + "/replies")
	if err != nil {
		return err
	}
	reply := staging.Submission{Source: "discord-reply", ID: event.ID, Edition: "unclassified", Kind: "discord_reply_v1"}
	saved, err := replies.Read(reply.Key())
	message := ""
	if err == nil {
		message = string(saved.Payload)
	} else {
		if !errors.Is(err, os.ErrNotExist) {
			return err
		}
		message, err = s.submitDiscord(ctx, in)
		if err != nil {
			return err
		}
		reply.Payload = []byte(message)
		if _, err = replies.Put(reply); err != nil {
			return err
		}
	}
	body := discordJSON(struct {
		Content string `json:"content"`
		Allowed struct {
			Parse []string `json:"parse"`
		} `json:"allowed_mentions"`
	}{Content: message, Allowed: struct {
		Parse []string `json:"parse"`
	}{Parse: []string{}}})
	req, err := http.NewRequestWithContext(ctx, http.MethodPatch, "https://discord.com/api/v10/webhooks/"+url.PathEscape(in.ApplicationID)+"/"+url.PathEscape(in.Token)+"/messages/@original", bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", "DiscordBot (https://wowcensus.io, 1.0)")
	resp, err := s.client().Do(req)
	if err != nil {
		return fmt.Errorf("discord completion request failed")
	}
	resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("discord completion response failed: %d", resp.StatusCode)
	}
	return s.Events.Finish(key)
}
