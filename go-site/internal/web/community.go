package web

import (
	"bytes"
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"net/url"
	"strings"

	"wowcensus.io/go-site/internal/store"
)

// poll is /poll: GET returns the current poll's tally, POST option=<key> records a vote first.
func (s *Server) poll(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "private, no-store")
	w.Header().Set("Cloudflare-CDN-Cache-Control", "no-store")
	if r.Method != http.MethodGet && r.Method != http.MethodPost && r.Method != http.MethodHead {
		w.Header().Set("Allow", "GET, POST")
		pollJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "Method not allowed"})
		return
	}
	option := ""
	if r.Method == http.MethodPost {
		from := r.Header.Get("Origin")
		if from == "" {
			from = r.Referer()
		}
		u, err := url.Parse(from)
		if err != nil || u.Host == "" || !strings.EqualFold(u.Hostname(), strings.Split(r.Host, ":")[0]) {
			pollJSON(w, http.StatusForbidden, map[string]string{"error": "Votes must come from this site"})
			return
		}
		if option = r.PostFormValue("option"); option == "" {
			pollJSON(w, http.StatusBadRequest, map[string]string{"error": "Pick one of the answers"})
			return
		}
	}
	t, err := s.store.Vote(r.Context(), voterHash(r), option)
	switch {
	case errors.Is(err, store.ErrBadOption):
		pollJSON(w, http.StatusBadRequest, map[string]string{"error": "Pick one of the answers"})
	case err != nil:
		log.Printf("poll: %v", err)
		pollJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "The poll is unavailable right now"})
	default:
		pollJSON(w, http.StatusOK, t)
	}
}

// pollJSON writes a reply the way poll.php's json_encode does: compact, slashes and Unicode unescaped.
func pollJSON(w http.ResponseWriter, code int, v any) {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(v)
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(code)
	_, _ = w.Write(bytes.TrimRight(b.Bytes(), "\n"))
}
