package companion

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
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
	return c.PullKind(ctx, spool, "wowcensus", limit)
}
func (c *Client) PullAll(ctx context.Context, spool *staging.Spool, limit int) ([]string, error) {
	var keys []string
	var errs []error
	for _, kind := range []string{"wowcensus", "addon"} {
		batch, e := c.PullKind(ctx, spool, kind, limit)
		keys = append(keys, batch...)
		if e != nil {
			errs = append(errs, e)
		}
	}
	return keys, errors.Join(errs...)
}
func (c *Client) PullKind(ctx context.Context, spool *staging.Spool, kind string, limit int) ([]string, error) {
	if limit < 1 || limit > 200 {
		return nil, fmt.Errorf("pull limit must be 1..200")
	}
	if c.Guard != nil {
		if err := c.Guard(); err != nil {
			return nil, err
		}
	}
	data, err := c.call(ctx, http.MethodGet, "/v1/ingest/pending?kind="+url.QueryEscape(kind)+"&limit="+strconv.Itoa(limit), nil, 1<<20)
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
	var problems []error
	for _, r := range pending.Receipts {
		key, err := func() (string, error) {
			if (kind == "addon" && r.Kind != "addon") || (kind == "wowcensus" && r.Kind != "" && r.Kind != "wowcensus") {
				return "", nil
			}
			if r.ID == "" || len(r.ID) > 256 {
				return "", fmt.Errorf("invalid companion receipt id")
			}
			switch r.Edition {
			case "anniversary", "classic", "classic_era", "retail", "forever":
			default:
				return "", fmt.Errorf("unsupported companion client edition %q", r.Edition)
			}
			if c.Guard != nil {
				if err = c.Guard(); err != nil {
					return "", err
				}
			}
			blob, err := c.call(ctx, http.MethodGet, "/v1/ingest/object/"+url.PathEscape(r.ID), nil, bundle.MaxZIP)
			if err != nil {
				return "", err
			}
			name, adapter := "WoWCensus.lua", Kind
			if kind == "addon" {
				names := map[string]string{"auctionator": "Auctionator.lua", "journalator": "Journalator.lua", "tsm": "TradeSkillMaster.lua", "dungeonjournal": "ForeverDungeonJournal.lua"}
				adapters := map[string]string{"auctionator": "auctionator_prices_v1", "journalator": "addon_ledger_v1", "tsm": "addon_ledger_v1", "dungeonjournal": "dungeon_sources_v1", "combatlog": "combatlog_v1"}
				name, adapter = names[r.Addon], adapters[r.Addon]
				if r.Addon == "combatlog" {
					z, e := zip.NewReader(bytes.NewReader(blob), int64(len(blob)))
					if e != nil {
						return "", e
					}
					for _, f := range z.File {
						if f.Name != "manifest.json" {
							if !regexp.MustCompile(`^WoWCombatLog[^/\\]*[.]txt$`).MatchString(f.Name) {
								return "", fmt.Errorf("invalid combat-log member")
							}
							name = f.Name
						}
					}
				}
				if name == "" || adapter == "" {
					return "", nil
				}
			}
			validated, err := bundle.Check(r, blob, name)
			if err != nil {
				return "", fmt.Errorf("receipt %s retained remotely: %w", r.ID, err)
			}
			edition := r.Edition
			if r.Addon == "combatlog" {
				if !bytes.Contains(validated.Payload[:min(4096, len(validated.Payload))], []byte("COMBAT_LOG_VERSION,")) {
					return "", fmt.Errorf("not a combat log")
				}
				for _, guid := range regexp.MustCompile(`Player-[0-9]+-[0-9A-Fa-f]+`).FindAll(validated.Payload, -1) {
					token := string(guid)
					if len(token) != 17 || !strings.HasPrefix(token, "Player-0-0000000") || !strings.ContainsRune("0123456789aAbBcCdD", rune(token[len(token)-1])) {
						return "", fmt.Errorf("combat log retains player identifiers")
					}
				}
			}
			region, account := validated.Manifest.Region, validated.Manifest.AccountID
			if region == "" {
				region = r.Region
			}
			if account == "" {
				account = validated.Manifest.SourceID
			}
			if account == "" {
				account = r.AccountID
			}
			uploaded := r.CreatedAt
			if uploaded == "" {
				uploaded = validated.Manifest.Uploaded
			}
			at, _ := time.Parse(time.RFC3339Nano, uploaded)
			in := staging.Submission{Source: "companion", ID: r.ID, Edition: edition, Kind: adapter, Payload: validated.Payload, Filename: name, Receipt: &r, Region: region, AccountID: account, UploadedAt: at}
			key, err := spool.Put(in)
			if err != nil {
				return "", err
			}
			return key, nil
		}()
		if err != nil {
			problems = append(problems, err)
			if ctx.Err() != nil {
				break
			}
			continue
		}
		if key != "" {
			accepted = append(accepted, key)
		}
	}
	return accepted, errors.Join(problems...)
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
