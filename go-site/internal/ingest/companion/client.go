package companion

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"wowcensus.io/go-site/internal/ingest/bundle"
	"wowcensus.io/go-site/internal/ingest/staging"
)

type Client struct {
	API, Token string
	HTTP       *http.Client
	Guard      func() error
}

func (c *Client) call(ctx context.Context, method, path string, body any, limit int64) ([]byte, error) {
	u, err := url.Parse(c.API)
	if err != nil || u.User != nil || u.Host == "" || u.RawQuery != "" || u.Fragment != "" || (u.Scheme != "https" && (u.Scheme != "http" || (u.Hostname() != "127.0.0.1" && u.Hostname() != "localhost"))) {
		return nil, fmt.Errorf("invalid companion API URL")
	}
	if c.Token == "" {
		return nil, fmt.Errorf("companion ingest token is required")
	}
	var encoded []byte
	if body != nil {
		encoded, err = json.Marshal(body)
		if err != nil {
			return nil, err
		}
	}
	client := c.HTTP
	if client == nil {
		client = &http.Client{Timeout: 90 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	}
	for attempt := 0; attempt < 5; attempt++ {
		req, err := http.NewRequestWithContext(ctx, method, strings.TrimRight(c.API, "/")+path, bytes.NewReader(encoded))
		if err != nil {
			return nil, err
		}
		req.Header.Set("Authorization", "Bearer "+c.Token)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("User-Agent", "wowcensus-go-ingest")
		resp, err := client.Do(req)
		if err != nil {
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			return nil, fmt.Errorf("companion API transport failed")
		}
		data, readErr := io.ReadAll(io.LimitReader(resp.Body, limit+1))
		resp.Body.Close()
		if readErr != nil {
			return nil, readErr
		}
		if int64(len(data)) > limit {
			return nil, fmt.Errorf("companion API response exceeds limit")
		}
		if resp.StatusCode >= 200 && resp.StatusCode < 300 {
			return data, nil
		}
		if resp.StatusCode != http.StatusTooManyRequests && resp.StatusCode < 500 {
			return nil, fmt.Errorf("companion API status %d", resp.StatusCode)
		}
		wait := time.Duration(1<<attempt) * time.Second
		if value, err := strconv.Atoi(resp.Header.Get("Retry-After")); err == nil && value > 0 {
			wait = time.Duration(min(value, 60)) * time.Second
		}
		timer := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			timer.Stop()
			return nil, ctx.Err()
		case <-timer.C:
		}
	}
	return nil, fmt.Errorf("companion API retry budget exhausted")
}

// Pull downloads and verifies exact receipt bytes into durable staging. Nothing
// is acknowledged, failed remotely, pruned or imported by this operation.
func (c *Client) Pull(ctx context.Context, spool *staging.Spool, limit int) ([]string, error) {
	if limit < 1 || limit > 200 {
		return nil, fmt.Errorf("pull limit must be 1..200")
	}
	if c.Guard != nil {
		if err := c.Guard(); err != nil {
			return nil, err
		}
	}
	data, err := c.call(ctx, http.MethodGet, "/v1/ingest/pending?kind=wowcensus&limit="+strconv.Itoa(limit), nil, 1<<20)
	if err != nil {
		return nil, err
	}
	var pending struct {
		Receipts []bundle.Receipt `json:"receipts"`
	}
	if err = json.Unmarshal(data, &pending); err != nil {
		return nil, err
	}
	if len(pending.Receipts) > limit {
		return nil, fmt.Errorf("pending response exceeds requested limit")
	}
	var accepted []string
	for _, r := range pending.Receipts {
		if r.Kind != "" && r.Kind != "wowcensus" {
			continue
		}
		if r.ID == "" || len(r.ID) > 256 {
			return accepted, fmt.Errorf("invalid companion receipt id")
		}
		switch r.Edition {
		case "anniversary", "classic", "classic_era", "retail", "forever":
		default:
			return accepted, fmt.Errorf("unsupported companion client edition %q", r.Edition)
		}
		if c.Guard != nil {
			if err = c.Guard(); err != nil {
				return accepted, err
			}
		}
		blob, err := c.call(ctx, http.MethodGet, "/v1/ingest/object/"+url.PathEscape(r.ID), nil, bundle.MaxZIP)
		if err != nil {
			return accepted, err
		}
		validated, err := bundle.Check(r, blob, "WoWCensus.lua")
		if err != nil {
			return accepted, fmt.Errorf("receipt %s retained remotely: %w", r.ID, err)
		}
		in := staging.Submission{Source: "companion", ID: r.ID, Edition: r.Edition, Kind: Kind, Payload: validated.Payload, Filename: "WoWCensus.lua", Receipt: &r}
		key, err := spool.Put(in)
		if err != nil {
			return accepted, err
		}
		accepted = append(accepted, key)
	}
	return accepted, nil
}

// DeliverAcknowledgements is intentionally not called by the development CLI:
// local parity imports must not tell production players their files are live.
// The cutover scheduler can use it after the single-writer switch. Delivery is
// at-least-once; a crash after HTTP success safely repeats the idempotent ack.
func (c *Client) DeliverAcknowledgements(ctx context.Context, pool *pgxpool.Pool, limit int) error {
	if limit < 1 || limit > 200 {
		return fmt.Errorf("ack limit must be 1..200")
	}
	rows, err := pool.Query(ctx, `SELECT submission_key,source_receipt_id FROM marketlens_import.ingest_acknowledgements WHERE source='companion' AND sent_at IS NULL ORDER BY created_at,submission_key LIMIT $1`, limit)
	if err != nil {
		return err
	}
	type ack struct{ key, id string }
	var batch []ack
	for rows.Next() {
		var a ack
		if err = rows.Scan(&a.key, &a.id); err != nil {
			rows.Close()
			return err
		}
		batch = append(batch, a)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return err
	}
	for _, a := range batch {
		if _, err = c.call(ctx, http.MethodPost, "/v1/ingest/ack", map[string]any{"receiptId": a.id, "status": "imported", "detail": nil}, 64<<10); err != nil {
			return err
		}
		if _, err = pool.Exec(ctx, `UPDATE marketlens_import.ingest_acknowledgements SET sent_at=now() WHERE submission_key=$1 AND sent_at IS NULL`, a.key); err != nil {
			return err
		}
	}
	return nil
}
