// Package alerts sends durable, bounded incident digests through Resend.
package alerts

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

type Sender struct {
	Pool             *pgxpool.Pool
	APIKey, From, To string
	Client           *http.Client
	endpoint         string // Tests use an isolated HTTP fixture; production is fixed HTTPS.
}

type message struct {
	From    string   `json:"from"`
	To      []string `json:"to"`
	Subject string   `json:"subject"`
	Text    string   `json:"text"`
}

// Once sends at most one digest of 50 new incidents, or retries one previously
// frozen payload. No database connection/transaction is retained during HTTP.
// The provider's 24h idempotency window covers ordinary crash/retry ambiguity;
// a crash left unresolved beyond that window can result in a duplicate email.
func (s *Sender) Once(ctx context.Context) (bool, error) {
	if s.APIKey == "" || s.From == "" || s.To == "" {
		return false, fmt.Errorf("alerts: Resend key, sender and recipient required")
	}
	var id int64
	var attempts int
	var body []byte
	err := pgx.BeginFunc(ctx, s.Pool, func(tx pgx.Tx) error {
		// Retain accepted notifications for 30 days, pruning a bounded number.
		if _, err := tx.Exec(ctx, `DELETE FROM wc.alert_delivery WHERE id IN (SELECT id FROM wc.alert_delivery WHERE accepted_at<now()-interval '30 days' ORDER BY id LIMIT 200)`); err != nil {
			return err
		}
		// Short allocation lock prevents concurrent timer runs forming separate
		// digests from the same events. It is released before the HTTP request.
		if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended('wc:alert_delivery',0))`); err != nil {
			return err
		}
		err := tx.QueryRow(ctx, `SELECT id,payload,attempts FROM wc.alert_delivery WHERE accepted_at IS NULL AND quarantined_at IS NULL AND next_at<=now() AND (lease_until IS NULL OR lease_until<now()) ORDER BY next_at,id LIMIT 1 FOR UPDATE`).Scan(&id, &body, &attempts)
		if err == pgx.ErrNoRows {
			rows, err := tx.Query(ctx, `SELECT id,created_at,source,entity,summary FROM wc.alert_event WHERE delivery_id IS NULL ORDER BY id LIMIT 50 FOR UPDATE`)
			if err != nil {
				return err
			}
			var ids []int64
			var text strings.Builder
			text.WriteString("WoWCensus production incident digest\n\n")
			for rows.Next() {
				var eid int64
				var at time.Time
				var source, entity, summary string
				if err = rows.Scan(&eid, &at, &source, &entity, &summary); err != nil {
					rows.Close()
					return err
				}
				ids = append(ids, eid)
				fmt.Fprintf(&text, "%s UTC | %s | %s\n%s\n\n", at.UTC().Format("2006-01-02 15:04:05"), source, entity, summary)
			}
			rows.Close()
			if err = rows.Err(); err != nil {
				return err
			}
			if len(ids) == 0 {
				return nil
			}
			body, err = json.Marshal(message{s.From, []string{s.To}, fmt.Sprintf("[WoWCensus production] %d failure alert(s)", len(ids)), text.String()})
			if err != nil {
				return err
			}
			if err = tx.QueryRow(ctx, `INSERT INTO wc.alert_delivery(payload) VALUES($1) RETURNING id,payload`, body).Scan(&id, &body); err != nil {
				return err
			}
			if _, err = tx.Exec(ctx, `UPDATE wc.alert_event SET delivery_id=$1 WHERE id=ANY($2)`, id, ids); err != nil {
				return err
			}
		} else if err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `UPDATE wc.alert_delivery SET attempts=attempts+1,lease_until=now()+interval '2 minutes' WHERE id=$1`, id)
		return err
	})
	if err != nil || id == 0 {
		return false, err
	}
	endpoint := s.endpoint
	if endpoint == "" {
		endpoint = "https://api.resend.com/emails"
	}
	sendCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(sendCtx, http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		return false, err
	}
	req.Header.Set("Authorization", "Bearer "+s.APIKey)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Idempotency-Key", fmt.Sprintf("wowcensus-production-alert/%d", id))
	client := s.Client
	if client == nil {
		client = &http.Client{Timeout: 15 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	}
	resp, sendErr := client.Do(req)
	status := 0
	provider := ""
	permanent := false
	delay := retryDelay(attempts)
	if sendErr == nil {
		status = resp.StatusCode
		data, readErr := io.ReadAll(io.LimitReader(resp.Body, 65536))
		_ = resp.Body.Close()
		if readErr == nil && status >= 200 && status < 300 {
			var result struct {
				ID string `json:"id"`
			}
			if json.Unmarshal(data, &result) == nil {
				provider = result.ID
			}
		}
		if n, err := strconv.Atoi(resp.Header.Get("Retry-After")); err == nil && n > 0 {
			delay = max(delay, min(time.Duration(n)*time.Second, 24*time.Hour))
		}
		// Authentication/sender configuration failures remain retryable after a
		// long delay. Malformed payloads are quarantined for explicit inspection.
		if status == 401 || status == 403 {
			delay = 6 * time.Hour
		}
		permanent = status >= 400 && status < 500 && status != 401 && status != 403 && status != 408 && status != 409 && status != 429
	}
	// Do not store provider bodies, API keys, network errors, or source payloads.
	// A fresh context persists the result even if the caller was cancelled.
	saveCtx, saveCancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer saveCancel()
	if provider != "" {
		_, err = s.Pool.Exec(saveCtx, `UPDATE wc.alert_delivery SET accepted_at=now(),provider_id=$2,lease_until=NULL,last_error=NULL WHERE id=$1`, id, provider)
		return true, err
	}
	_, err = s.Pool.Exec(saveCtx, `UPDATE wc.alert_delivery SET lease_until=NULL,next_at=now()+$2::interval,quarantined_at=CASE WHEN $3 THEN now() END,last_error=$4 WHERE id=$1`, id, delay.String(), permanent, fmt.Sprintf("Resend request not accepted (HTTP %d); attempt %d", status, attempts+1))
	if err != nil {
		return false, err
	}
	return false, fmt.Errorf("alerts: delivery %d not accepted (HTTP %d, quarantined=%t)", id, status, permanent)
}

func retryDelay(attempts int) time.Duration {
	return min(time.Minute*time.Duration(1<<min(max(attempts, 0), 9)), 6*time.Hour)
}
