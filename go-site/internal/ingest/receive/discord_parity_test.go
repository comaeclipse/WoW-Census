package receive

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestDiscordPHPResponseBytes(t *testing.T) {
	s := server(t)
	pub, priv, e := ed25519.GenerateKey(rand.Reader)
	if e != nil {
		t.Fatal(e)
	}
	s.DiscordPublicKey = pub
	for _, c := range []struct {
		raw, want string
		status    int
	}{
		{`{"type":1}`, `{"type":1}`, 200},
		{`{"type":2,"data":{"name":"other"}}`, `{"type":4,"data":{"content":"Unknown command.","flags":64}}`, 200},
		{`{"id":"bytes","type":2,"application_id":"app","token":"token","data":{"name":"submit"}}`, `{"type":5,"data":{"flags":64}}`, 200},
		{`{`, "", 400},
	} {
		w := httptest.NewRecorder()
		s.ServeHTTP(w, signed(t, priv, []byte(c.raw), time.Now().Add(-time.Hour).Unix()))
		if w.Code != c.status || w.Body.String() != c.want {
			t.Fatal(w.Code, w.Body.String(), c.want)
		}
	}
	r := signed(t, priv, []byte(`{"type":1}`), time.Now().Unix())
	r.Header.Set("X-Signature-Ed25519", strings.Repeat("00", 64))
	w := httptest.NewRecorder()
	s.ServeHTTP(w, r)
	if w.Code != 401 || w.Body.String() != "invalid request signature" {
		t.Fatal(w.Code, w.Body.String())
	}
}
func TestDiscordPHPSubmissionReplies(t *testing.T) {
	s := server(t)
	raw := []byte(`{"id":"msg","type":2,"application_id":"app","token":"token","user":{"id":"user"},"data":{"name":"submit","options":[{"name":"file","value":"1"}],"resolved":{"attachments":{"1":{"filename":"WoWCensus.lua","size":27,"url":"https://cdn.discordapp.com/attachments/file"}}}}}`)
	var in Interaction
	if e := json.Unmarshal(raw, &in); e != nil {
		t.Fatal(e)
	}
	s.Client = &http.Client{Transport: transport(func(r *http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: 200, Header: http.Header{}, Body: io.NopCloser(strings.NewReader("WoWCensusDB = { realms = {} }"))}, nil
	})}
	// ds_submit() on the same bytes in laragon-php/src/discord-interactions.php.
	expected := "Received `WoWCensus.lua` (0.0 KB, MD5 `dfe75e00d8364f71c6ccd80c7eb7c2eb`).\nThanks for contributing to WoWCensus!"
	got, e := s.submitDiscord(context.Background(), in)
	if e != nil || got != expected {
		t.Fatal(got, e)
	}
	got, e = s.submitDiscord(context.Background(), in)
	if e != nil || got != "Already have `WoWCensus.lua` (MD5 `dfe75e00d8364f71c6ccd80c7eb7c2eb`)." {
		t.Fatal(got, e)
	}
	in.Data.Options = nil
	got, e = s.submitDiscord(context.Background(), in)
	if e != nil || got != "Attach your save file to /submit." {
		t.Fatal(got, e)
	}
}
