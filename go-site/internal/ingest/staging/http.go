package staging

import (
	"crypto/sha256"
	"crypto/subtle"
	"encoding/json"
	"io"
	"net/http"
)

// Handler is the machine-to-machine acceptance API. It has no database handle.
// The existing private Lua exchange and signed Discord protocol are separate
// adapters; this handler is not a replacement for their authentication.
type Handler struct {
	Spool *Spool
	Token string
	Guard func() error
	Slots chan struct{}
}

func (h Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if r.URL.Path != "/v1/submissions" {
		http.NotFound(w, r)
		return
	}
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", "POST")
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	want := sha256.Sum256([]byte("Bearer " + h.Token))
	got := sha256.Sum256([]byte(r.Header.Get("Authorization")))
	if h.Token == "" || subtle.ConstantTimeCompare(want[:], got[:]) != 1 {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	if h.Slots != nil {
		select {
		case h.Slots <- struct{}{}:
			defer func() { <-h.Slots }()
		default:
			w.Header().Set("Retry-After", "5")
			http.Error(w, "submission capacity temporarily full", http.StatusServiceUnavailable)
			return
		}
	}
	if h.Guard != nil {
		if err := h.Guard(); err != nil {
			w.Header().Set("Retry-After", "30")
			http.Error(w, "submission storage temporarily unavailable", http.StatusServiceUnavailable)
			return
		}
	}
	r.Body = http.MaxBytesReader(w, r.Body, MaxEnvelope)
	defer r.Body.Close()
	d := json.NewDecoder(r.Body)
	d.DisallowUnknownFields()
	var in Submission
	if err := d.Decode(&in); err != nil {
		http.Error(w, "invalid submission", http.StatusBadRequest)
		return
	}
	if err := d.Decode(new(any)); err != io.EOF {
		http.Error(w, "trailing submission data", http.StatusBadRequest)
		return
	}
	if err := in.Validate(); err != nil {
		http.Error(w, "invalid submission metadata or size", http.StatusBadRequest)
		return
	}
	key, err := h.Spool.Put(in)
	if err == ErrConflict {
		http.Error(w, "receipt id already has different contents", http.StatusConflict)
		return
	}
	if err != nil {
		w.Header().Set("Retry-After", "30")
		http.Error(w, "unable to persist submission", http.StatusServiceUnavailable)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusAccepted)
	_ = json.NewEncoder(w).Encode(map[string]string{"submission": key, "status": "accepted"})
}
