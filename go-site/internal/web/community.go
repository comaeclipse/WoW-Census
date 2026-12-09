package web

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"

	"wowcensus.io/go-site/internal/store"
)

// visitorIP is the client address: Cloudflare's header when present, else the socket peer.
func visitorIP(r *http.Request) string {
	if ip := strings.TrimSpace(r.Header.Get("CF-Connecting-IP")); ip != "" {
		return ip
	}
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}

// voterHash keys a vote to the visitor without keeping the raw address.
func voterHash(r *http.Request) string {
	key := os.Getenv("WC_VOTER_KEY")
	if key == "" {
		key = "wowcensus-demo"
	}
	m := hmac.New(sha256.New, []byte(key))
	m.Write([]byte(visitorIP(r)))
	return hex.EncodeToString(m.Sum(nil))
}

// poll is /poll: GET returns the current poll's tally, POST option=<key> records a vote first.
func (s *Server) poll(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "private, no-store")
	option := ""
	if r.Method == http.MethodPost {
		from := r.Header.Get("Origin")
		if from == "" {
			from = r.Referer()
		}
		u, err := url.Parse(from)
		if err != nil || u.Host == "" || !strings.EqualFold(u.Hostname(), strings.Split(r.Host, ":")[0]) {
			writeJSON(w, http.StatusForbidden, map[string]string{"error": "Votes must come from this site"})
			return
		}
		if option = r.PostFormValue("option"); option == "" {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "Pick one of the answers"})
			return
		}
	}
	t, err := s.store.Vote(r.Context(), voterHash(r), option)
	switch {
	case errors.Is(err, store.ErrBadOption):
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "Pick one of the answers"})
	case err != nil:
		log.Printf("poll: %v", err)
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "The poll is unavailable right now"})
	default:
		writeJSON(w, http.StatusOK, t)
	}
}

// shoutbox is a read-only stand-in for the shoutbox page: the front page's widget reads its
// #shoutbox-recent lines. Posting and moderation are not ported yet, so it is empty.
func (s *Server) shoutbox(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "private, no-store")
	w.Write([]byte(`<!doctype html><title>Shoutbox – WoWCensus</title><div id="shoutbox-recent"></div>`))
}
