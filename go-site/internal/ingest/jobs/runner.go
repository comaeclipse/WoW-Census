// Package jobs provides bounded local ingestion jobs. It fetches outside write
// transactions, durably stages every result and lets the normal import worker
// commit source rows, feed events and receipts together. No page rebuilds run.
package jobs

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"golang.org/x/text/cases"
	"net/url"
	"strings"
	"time"
	"wowcensus.io/go-site/internal/ingest"
	"wowcensus.io/go-site/internal/ingest/armory"
	"wowcensus.io/go-site/internal/ingest/blizzard"
	"wowcensus.io/go-site/internal/ingest/disk"
	"wowcensus.io/go-site/internal/ingest/source"
	"wowcensus.io/go-site/internal/ingest/staging"
)

type API interface {
	Get(context.Context, string) (blizzard.Response, error)
}
type Runner struct {
	Rows        int64
	Worker      *ingest.Worker
	API         API
	StoragePath string
	Guard       func(context.Context) error
	Sleep       func(context.Context, time.Duration) error
	Now         func() time.Time
	// AuctionBudget bounds the house work one daily_auctions run starts
	// (default DefaultAuctionBudget).
	AuctionBudget time.Duration
}

func (r *Runner) now() time.Time {
	if r.Now != nil {
		return r.Now().UTC()
	}
	return time.Now().UTC()
}
func (r *Runner) wait(ctx context.Context) error {
	if _, err := r.Worker.Pool.Exec(ctx, `SELECT marketlens_import.ingest_assert_single_writer()`); err != nil {
		return err
	}
	for {
		err := r.check(ctx)
		if err == nil {
			return nil
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if r.Sleep != nil {
			if err = r.Sleep(ctx, time.Second); err != nil {
				return err
			}
		} else {
			timer := time.NewTimer(time.Second)
			select {
			case <-ctx.Done():
				timer.Stop()
				return ctx.Err()
			case <-timer.C:
			}
		}
	}
}

// check evaluates the job guards once: disk headroom and ingest backpressure.
func (r *Runner) check(ctx context.Context) error {
	if r.Guard != nil {
		return r.Guard(ctx)
	}
	free, err := disk.Free(r.StoragePath)
	if err == nil && free < 12<<30 {
		err = fmt.Errorf("job disk guard: fewer than 12 GiB free")
	}
	if err == nil {
		err = ingest.Backpressure(ctx, r.Worker.Pool)
	}
	return err
}
func (r *Runner) get(ctx context.Context, raw string) (blizzard.Response, error) {
	if err := r.wait(ctx); err != nil {
		return blizzard.Response{}, err
	}
	return r.API.Get(ctx, raw)
}
func (r *Runner) store(ctx context.Context, result armory.Result) error {
	if err := r.wait(ctx); err != nil {
		return err
	}
	b, err := json.Marshal(result)
	if err != nil {
		return err
	}
	in := staging.Submission{Source: result.Job, ID: result.Source + ":" + result.Region + ":" + result.Realm + ":" + result.Name + ":" + result.FetchedAt.Format(time.RFC3339Nano), Edition: result.Source, Kind: armory.ResponseKind, Payload: b}
	key, err := r.Worker.Spool.Put(in)
	if err != nil {
		return err
	}
	return r.processStaged(ctx, key)
}

// A producer and the submission-drain job may meet the same durable file.
// Import ownership and retry deferral are normal asynchronous states, not API
// job failures. Only committed receipts contribute to Rows and acknowledgements.
func (r *Runner) processStaged(ctx context.Context, key string) error {
	err := r.Worker.Process(ctx, key)
	if errors.Is(err, ingest.ErrBusy) || errors.Is(err, ingest.ErrDeferred) || errors.Is(err, ingest.ErrYield) || errors.Is(err, ingest.ErrQuarantined) {
		return nil
	}
	if err != nil {
		return err
	}
	return r.countReceipt(ctx, key)
}

type Candidate struct {
	Source      string `json:"source"`
	Region      string `json:"region"`
	Realm       string `json:"realm"`
	Name        string `json:"name"`
	CharacterID int64  `json:"character_id"`
	Slug        string `json:"slug"`
}

func Slug(v string) string {
	return strings.Join(strings.Fields(strings.ReplaceAll(strings.ToLower(v), "'", "")), "-")
}
func RealmSlug(v string) string {
	return strings.Join(strings.Fields(strings.ReplaceAll(cases.Fold().String(v), "'", "")), "-")
}
func profileURL(c Candidate, endpoint string) string {
	ns := map[string]string{"retail": "profile", "mop-classic": "profile-classic", "classic-progression": "profile-classicann", "classic": "profile-classic1x", "sod": "profile-classic1x", "hardcore": "profile-classic1x", "forever": "profile-forever"}[c.Source]
	name := Slug(c.Name)
	route := url.PathEscape(RealmSlug(c.Realm)) + "/" + url.PathEscape(name)
	if c.Source == "forever" {
		slug := c.Slug
		if slug == "" {
			slug = strings.Join(strings.Fields(cases.Fold().String(c.Name)), "-")
		}
		route = url.PathEscape(slug)
	}
	if endpoint != "" {
		route += "/" + endpoint
	}
	return "https://" + c.Region + ".api.blizzard.com/profile/wow/character/" + route + "?namespace=" + ns + "-" + c.Region + "&locale=en_US"
}

func (r *Runner) FetchArmory(ctx context.Context, c Candidate, job string, runID int64) (armory.Result, error) {
	result := armory.Result{Source: c.Source, Region: c.Region, Realm: c.Realm, Name: c.Name, RealmSlug: RealmSlug(c.Realm), NameSlug: Slug(c.Name), Slug: c.Slug, Job: job, RunID: runID, CharacterID: c.CharacterID, Endpoints: map[string]json.RawMessage{}}
	if c.Source == "forever" && result.Slug == "" {
		result.Slug = strings.Join(strings.Fields(cases.Fold().String(c.Name)), "-")
	}
	response, err := r.get(ctx, profileURL(c, ""))
	if err != nil {
		return result, err
	}
	result.Status = response.Status
	result.FetchedAt = r.now()
	if result.Status != 200 {
		return result, nil
	}
	result.Profile = response.Body
	p, err := source.Object(response.Body)
	if err != nil {
		return result, err
	}
	matches := source.Int(p["id"]) > 0
	if c.Source == "forever" {
		full := source.Text(p["name_search"])
		if full == "" {
			full = source.Text(p["name"]) + " " + source.Text(p["surname"])
		}
		matches = matches && strings.EqualFold(strings.Join(strings.Fields(full), " "), c.Name)
		result.PublicID = armory.PublicID("forever", c.Region, "", strings.ToLower(strings.Join(strings.Fields(full), " ")))
	} else {
		matches = matches && strings.EqualFold(source.Text(p["name"]), c.Name) && source.Text(source.Map(p["realm"])["slug"]) == result.RealmSlug
		result.PublicID = armory.PublicID(c.Source, c.Region, c.Realm, cases.Fold().String(c.Name))
	}
	if job == "professions" {
		matches = matches && source.Int(p["id"]) == c.CharacterID
	}
	if !matches {
		result.Status = 409
		return result, nil
	}
	endpoints := []string{"equipment", "specializations", "character-media"}
	if job == "professions" {
		endpoints = []string{"professions"}
	}
	statuses := map[string]any{}
	for _, endpoint := range endpoints {
		resp, err := r.get(ctx, profileURL(c, endpoint))
		if err != nil {
			return result, err
		}
		if c.Source == "forever" {
			statuses[endpoint] = map[string]any{"status": resp.Status, "error": nil}
			if resp.Status != 200 {
				statuses[endpoint] = map[string]any{"status": resp.Status, "error": fmt.Sprintf("HTTP %d", resp.Status)}
			}
		} else {
			statuses[endpoint] = resp.Status
		}
		if resp.Status == 200 {
			key := endpoint
			if c.Source == "forever" {
				key = strings.ReplaceAll(endpoint, "-", "_")
			}
			result.Endpoints[key] = resp.Body
		}
		if job == "professions" && resp.Status != 200 {
			result.Status = resp.Status
		}
	}
	result.EndpointStatus, _ = json.Marshal(statuses)
	return result, nil
}

const selectHourly = `WITH scopes AS (SELECT source,region FROM unnest($1::text[]) s(source) CROSS JOIN unnest($2::text[]) r(region)), lanes AS (
 SELECT q.*,first_attempt,row_number() OVER(PARTITION BY q.source,q.region,first_attempt ORDER BY q.due_at,q.realm_key,q.name_key) region_rank
 FROM scopes s CROSS JOIN (VALUES(true),(false)) l(first_attempt) CROSS JOIN LATERAL (
 SELECT * FROM marketlens_import.hourly_armory_queue q WHERE (q.source,q.region)=(s.source,s.region)
 AND q.due_at>=CASE WHEN first_attempt THEN '-infinity'::timestamptz ELSE to_timestamp(0) END
 AND q.due_at<=CASE WHEN first_attempt THEN '-infinity'::timestamptz ELSE now() END
 ORDER BY q.due_at,q.realm_key,q.name_key LIMIT $3) q), ranked AS (
 SELECT *,row_number() OVER(PARTITION BY source,first_attempt ORDER BY region_rank,due_at,region) lane_rank FROM lanes), mixed AS (
 SELECT *,row_number() OVER(PARTITION BY source ORDER BY CASE WHEN first_attempt THEN lane_rank+(lane_rank-1)/3 ELSE lane_rank*4 END) edition_rank FROM ranked)
 SELECT source,region,realm,name FROM mixed ORDER BY edition_rank,due_at,source LIMIT $3`

func (r *Runner) Hourly(ctx context.Context, limit int) error {
	if limit < 1 || limit > 1000 {
		return fmt.Errorf("hourly limit must be 1..1000")
	}
	if err := r.wait(ctx); err != nil {
		return err
	}
	rows, err := r.Worker.Pool.Query(ctx, selectHourly, []string{"retail", "mop-classic", "classic-progression", "classic", "sod", "hardcore", "forever"}, []string{"us", "eu", "kr", "tw"}, limit)
	if err != nil {
		return err
	}
	var candidates []Candidate
	for rows.Next() {
		var c Candidate
		if err = rows.Scan(&c.Source, &c.Region, &c.Realm, &c.Name); err != nil {
			rows.Close()
			return err
		}
		candidates = append(candidates, c)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return err
	}
	return r.RefreshCandidates(ctx, candidates, "hourly-armory")
}

func (r *Runner) RefreshCandidates(ctx context.Context, candidates []Candidate, job string) error {
	if err := r.wait(ctx); err != nil {
		return err
	}
	if len(candidates) > 1000 {
		return fmt.Errorf("candidate budget exceeded")
	}
	var runID int64
	count := 0
	for _, c := range candidates {
		if c.Source == "forever" {
			count++
		}
	}
	if count > 0 {
		if err := r.Worker.Pool.QueryRow(ctx, `INSERT INTO marketlens_import.forever_armory_runs(requested,options) VALUES($1,$2) RETURNING run_id`, count, source.JSON(map[string]string{"source": job})).Scan(&runID); err != nil {
			return err
		}
	}
	succeeded, notFound, failed := 0, 0, 0
	for _, c := range candidates {
		result, err := r.FetchArmory(ctx, c, job, runID)
		if err != nil {
			return err
		}
		if err = r.store(ctx, result); err != nil {
			return err
		}
		if c.Source == "forever" {
			switch result.Status {
			case 200:
				succeeded++
			case 404:
				notFound++
			default:
				failed++
			}
		}
	}
	if runID > 0 {
		_, err := r.Worker.Pool.Exec(ctx, `UPDATE marketlens_import.forever_armory_runs SET finished_at=now(),fetched=$2,not_found=$3,failed=$4 WHERE run_id=$1`, runID, succeeded, notFound, failed)
		return err
	}
	return nil
}
