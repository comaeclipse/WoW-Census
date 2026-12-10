package staging

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"testing"
)

func example() Submission {
	return Submission{Source: "companion", ID: "receipt/with/path", Edition: "classic_beta", Kind: "pending_adapter", Payload: []byte("save")}
}

func TestConcurrentDurableAcceptance(t *testing.T) {
	s, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	in := example()
	var wg sync.WaitGroup
	errs := make(chan error, 12)
	for range 12 {
		wg.Go(func() { _, err := s.Put(in); errs <- err })
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	// Reopening models process restart: no in-memory queue is necessary.
	s, err = Open(s.Root)
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	if err = s.Walk(func(key string) error {
		n++
		got, err := s.Read(key)
		if err == nil && got.Edition != in.Edition {
			t.Error("source edition changed")
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Fatalf("queued=%d", n)
	}
	other := in
	other.Payload = []byte("changed")
	if _, err = s.Put(other); !errors.Is(err, ErrConflict) {
		t.Fatalf("conflict=%v", err)
	}
	if err = s.Finish(in.Key()); err != nil {
		t.Fatal(err)
	}
	if _, err = s.Put(in); err != nil {
		t.Fatal(err)
	}
	if _, err = s.Put(other); !errors.Is(err, ErrConflict) {
		t.Fatalf("completed conflict=%v", err)
	}
	if _, err = s.Read(in.Key()); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("completed submission requeued: %v", err)
	}
}

func TestPartialFilesAndInvalidKeys(t *testing.T) {
	s, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(filepath.Join(s.Root, "pending", ".partial-test"), []byte("partial"), 0600); err != nil {
		t.Fatal(err)
	}
	if err = s.Walk(func(string) error { t.Fatal("partial file was exposed"); return nil }); err != nil {
		t.Fatal(err)
	}
	if _, err = s.Read("../../outside"); err == nil {
		t.Fatal("accepted unsafe key")
	}
	if _, err = s.Put(Submission{}); err == nil {
		t.Fatal("accepted empty submission")
	}
}

func TestCompletionCannotAcceptReusedReceiptWithDifferentContents(t *testing.T) {
	s, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	in := example()
	if _, err = s.Put(in); err != nil {
		t.Fatal(err)
	}
	other := in
	other.Payload = []byte("different")
	var wg sync.WaitGroup
	wg.Go(func() {
		if err := s.Finish(in.Key()); err != nil {
			t.Error(err)
		}
	})
	for range 12 {
		wg.Go(func() {
			if _, err := s.Put(other); !errors.Is(err, ErrConflict) {
				t.Errorf("conflicting receipt accepted during completion: %v", err)
			}
		})
	}
	wg.Wait()
}

func TestHTTPOnlyAcknowledgesDurableAcceptance(t *testing.T) {
	s, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	h := Handler{Spool: s, Token: "test-token"}
	request := func(token string, in Submission) *httptest.ResponseRecorder {
		b, err := json.Marshal(in)
		if err != nil {
			t.Fatal(err)
		}
		r := httptest.NewRequest("POST", "/v1/submissions", bytes.NewReader(b))
		r.Header.Set("Authorization", "Bearer "+token)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w
	}
	if w := request("wrong", example()); w.Code != 401 {
		t.Fatal(w.Code)
	}
	if w := request("test-token", example()); w.Code != http.StatusAccepted || !bytes.Contains(w.Body.Bytes(), []byte(`"accepted"`)) {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	if _, err = s.Read(example().Key()); err != nil {
		t.Fatal("accepted before persistence:", err)
	}
	other := example()
	other.Payload = []byte("different")
	if w := request("test-token", other); w.Code != 409 {
		t.Fatal(w.Code)
	}
	h.Guard = func() error { return errors.New("disk full") }
	if w := request("test-token", example()); w.Code != 503 || w.Header().Get("Retry-After") == "" {
		t.Fatal("missing backpressure response")
	}
}
