package alerts

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"wowcensus.io/go-site/internal/testkit"
)

func TestDurableDigestRetryAndAcceptance(t *testing.T) {
	db := testkit.New(t)
	ctx := context.Background()
	db.Exec(t, `INSERT INTO wc.alert_event(source,entity,summary) VALUES('test','fixture','Clearly labeled local test')`)
	var calls int
	var firstBody, firstKey string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		body, _ := io.ReadAll(r.Body)
		if r.Header.Get("Authorization") != "Bearer fixture-secret" {
			t.Error("missing authorization")
		}
		if calls == 1 {
			firstBody = string(body)
			firstKey = r.Header.Get("Idempotency-Key")
			w.WriteHeader(503)
			return
		}
		if firstBody != string(body) || firstKey != r.Header.Get("Idempotency-Key") {
			t.Error("retry changed frozen body/key")
		}
		var msg message
		if err := json.Unmarshal(body, &msg); err != nil || msg.To[0] != "recipient@example.test" {
			t.Errorf("bad payload %s", body)
		}
		fmt.Fprint(w, `{"id":"fixture-provider-id"}`)
	}))
	defer server.Close()
	s := Sender{Pool: db.Pool, APIKey: "fixture-secret", From: "sender@example.test", To: "recipient@example.test", endpoint: server.URL}
	if ok, err := s.Once(ctx); err == nil || ok {
		t.Fatal("503 accepted", ok, err)
	}
	if ok, err := s.Once(ctx); err != nil || ok {
		t.Fatal("retried before due", ok, err)
	}
	// Adding more incidents cannot change the payload of an existing retry.
	db.Exec(t, `INSERT INTO wc.alert_event(source,entity,summary) VALUES('test','another','Later event'); UPDATE wc.alert_delivery SET next_at=now()-interval '1 second'`)
	if ok, err := s.Once(ctx); err != nil || !ok {
		t.Fatal(ok, err)
	}
	var pending, accepted int
	if err := db.Pool.QueryRow(ctx, `SELECT (SELECT count(*) FROM wc.alert_event WHERE delivery_id IS NULL),(SELECT count(*) FROM wc.alert_delivery WHERE accepted_at IS NOT NULL AND provider_id='fixture-provider-id')`).Scan(&pending, &accepted); err != nil || pending != 1 || accepted != 1 {
		t.Fatal(pending, accepted, err)
	}
	if calls != 2 {
		t.Fatal("calls", calls)
	}
}

func TestDigestBoundConcurrencyAndQuarantine(t *testing.T) {
	db := testkit.New(t)
	ctx := context.Background()
	db.Exec(t, `INSERT INTO wc.alert_event(source,entity,summary) SELECT 'test',i::text,'Fixture' FROM generate_series(1,101) i`)
	var mu sync.Mutex
	seen := map[string]bool{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		var msg message
		_ = json.Unmarshal(body, &msg)
		if n := strings.Count(msg.Text, "| test |"); n > 50 {
			t.Errorf("unbounded digest %d", n)
		}
		key := r.Header.Get("Idempotency-Key")
		mu.Lock()
		if seen[key] {
			t.Error("concurrent duplicate send")
		}
		seen[key] = true
		mu.Unlock()
		w.WriteHeader(422)
	}))
	defer server.Close()
	s := Sender{Pool: db.Pool, APIKey: "fixture-secret", From: "sender@example.test", To: "recipient@example.test", endpoint: server.URL}
	var wg sync.WaitGroup
	for i := 0; i < 3; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if ok, err := s.Once(ctx); ok || err == nil {
				t.Error("malformed message not quarantined")
			}
		}()
	}
	wg.Wait()
	var total int
	if err := db.Pool.QueryRow(ctx, `SELECT count(*) FROM wc.alert_delivery WHERE quarantined_at IS NOT NULL`).Scan(&total); err != nil || total != 3 {
		t.Fatal(total, err)
	}
	if ok, err := s.Once(ctx); ok || err != nil {
		t.Fatal("quarantine retried", ok, err)
	}
}

func TestIncidentSnapshotSurvivesResolution(t *testing.T) {
	db := testkit.New(t)
	ctx := context.Background()
	db.Exec(t, `INSERT INTO wc.job(name,area,owner) VALUES('alert-fixture','maintenance','codex'); INSERT INTO wc.job_alert(job,last_error,failures) VALUES('alert-fixture','sensitive-source-fixture',3); DELETE FROM wc.job_alert WHERE job='alert-fixture'`)
	var summary string
	if err := db.Pool.QueryRow(ctx, `SELECT summary FROM wc.alert_event WHERE entity='alert-fixture'`).Scan(&summary); err != nil || strings.Contains(summary, "sensitive-source-fixture") {
		t.Fatal(summary, err)
	}
}
