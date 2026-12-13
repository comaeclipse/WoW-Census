package jobs

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"wowcensus.io/go-site/internal/ingest"
	"wowcensus.io/go-site/internal/ingest/auctions"
	"wowcensus.io/go-site/internal/ingest/blizzard"
	"wowcensus.io/go-site/internal/ingest/source"
	"wowcensus.io/go-site/internal/ingest/staging"
	"wowcensus.io/go-site/internal/worker/sched"
)

// Auction houses are imported from a durable cursor
// (marketlens_import.ingest_auction_cursor). A run refreshes stale house
// catalogs, then imports the most overdue houses until its time budget is
// spent; the next run continues from the cursor. Each house's snapshot is
// imported through the normal chunked plan (one short transaction per chunk),
// and the submission key is recorded first so an interrupted import resumes
// its remaining chunks instead of starting over.
const (
	auctionDueAfter     = 23 * time.Hour
	auctionCatalogEvery = 24 * time.Hour
	auctionMembersEvery = 7 * 24 * time.Hour
	auctionUnchanged    = 3 * time.Hour
	auctionPending      = 15 * time.Minute
	auctionMissing      = 24 * time.Hour
	// DefaultAuctionBudget bounds the house work one run starts; the job's own
	// 45-minute timeout stays the hard stop.
	DefaultAuctionBudget = 30 * time.Minute
	// A run never starts a house with less than this left before its deadline.
	auctionReserve = 5 * time.Minute
)

var errAuctionStop = errors.New("auction run budget reached")

type market struct {
	id      int64
	members []string
	path    string
}

type auctionHouse struct {
	source, region  string
	house           int64
	path            string
	members         []string
	pendingKey      *string
	pendingCaptured *int64
	lastModified    *string
	lastDigest      *string
	lastCaptured    *int64
	lastOK          *time.Time
	failures        int
}

func dataURL(region, namespace, path string) string {
	return "https://" + region + ".api.blizzard.com/data/wow/" + path + "?namespace=" + namespace + "-" + region + "&locale=en_US"
}

func auctionNamespace(src string) string {
	switch src {
	case "retail":
		return "dynamic"
	case "forever":
		return "dynamic-forever"
	}
	return "dynamic-classic"
}

// deferGuard evaluates the resource guards once. A refusal stops the run as
// deferred (retried in 30 s, not a failure); the cursor keeps all progress.
func (r *Runner) deferGuard(ctx context.Context) error {
	if err := r.check(ctx); err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return fmt.Errorf("%w: %v", sched.ErrDeferred, err)
	}
	return nil
}

// apiGet fetches without the blocking guard loop of r.get: auction runs check
// the guard per house and defer instead of spending their budget waiting.
func (r *Runner) apiGet(ctx context.Context, raw string) (blizzard.Response, error) {
	return r.API.Get(ctx, raw)
}

// houseList returns the markets currently listed for one source and region.
// Connected-realm members are not fetched here; auctionMembers does that in
// bounded steps.
func (r *Runner) houseList(ctx context.Context, sourceGame, region string, limit int) ([]market, error) {
	if sourceGame == "forever" {
		for ruleset := 1; ruleset <= 5; ruleset++ {
			resp, err := r.apiGet(ctx, dataURL(region, "dynamic-forever", fmt.Sprintf("ruleset/%d/auctions/", ruleset)))
			if err != nil {
				return nil, err
			}
			if resp.Status == 403 || resp.Status == 404 {
				continue
			}
			if resp.Status != 200 {
				return nil, fmt.Errorf("auction catalog HTTP %d", resp.Status)
			}
			body, err := source.Object(resp.Body)
			if err != nil {
				return nil, err
			}
			houses := source.Array(body["auctions"])
			if len(houses) == 0 {
				continue
			}
			var out []market
			for _, v := range houses {
				id := source.Int(source.Map(v)["id"])
				var known bool
				if err = r.Worker.Pool.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM marketlens_import.forever_auction_houses WHERE house_id=$1)`, id).Scan(&known); err != nil {
					return nil, err
				}
				if known {
					out = append(out, market{id: id, members: []string{}, path: fmt.Sprintf("ruleset/%d/auctions/%d", ruleset, id)})
				}
				if len(out) >= limit {
					break
				}
			}
			return out, nil
		}
		return nil, nil
	}
	var out []market
	if sourceGame == "retail" {
		out = append(out, market{0, []string{"Region-wide commodities"}, "auctions/commodities"})
		if len(out) >= limit {
			return out, nil
		}
	}
	resp, err := r.apiGet(ctx, dataURL(region, auctionNamespace(sourceGame), "connected-realm/index"))
	if err != nil {
		return nil, err
	}
	if resp.Status != 200 {
		return nil, fmt.Errorf("connected realm index HTTP %d", resp.Status)
	}
	body, err := source.Object(resp.Body)
	if err != nil {
		return nil, err
	}
	for _, value := range source.Array(body["connected_realms"]) {
		if len(out) >= limit {
			break
		}
		href := source.Text(source.Map(value)["href"])
		path, _, _ := strings.Cut(href, "?")
		parts := strings.Split(strings.TrimRight(path, "/"), "/")
		id, err := strconv.ParseInt(parts[len(parts)-1], 10, 64)
		if err != nil {
			return nil, fmt.Errorf("invalid connected realm id")
		}
		out = append(out, market{id: id, path: fmt.Sprintf("connected-realm/%d/auctions", id)})
	}
	return out, nil
}

// auctionCatalog refreshes one source/region's house list at most once a day.
// Member names of connected realms are fetched for new houses and re-checked
// weekly, one house per step, so an interrupted refresh resumes.
func (r *Runner) auctionCatalog(ctx context.Context, src, region string, limit int, more func() bool) error {
	var fresh bool
	if err := r.Worker.Pool.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM marketlens_import.ingest_auction_catalog WHERE source_game=$1 AND region=$2 AND refreshed_at>now()-$3::interval)`, src, region, auctionCatalogEvery.String()).Scan(&fresh); err != nil {
		return err
	}
	if fresh {
		return nil
	}
	houses, err := r.houseList(ctx, src, region, limit)
	if err != nil {
		return err
	}
	ids := make([]int64, len(houses))
	paths := make([]string, len(houses))
	for i, h := range houses {
		ids[i], paths[i] = h.id, h.path
	}
	if _, err = r.Worker.Pool.Exec(ctx, `INSERT INTO marketlens_import.ingest_auction_cursor AS c(source_game,region,house_id,path,members)
	 SELECT $1,$2,h.id,h.path,CASE WHEN $1='forever' THEN '{}'::text[] WHEN h.id=0 THEN ARRAY['Region-wide commodities'] END
	 FROM unnest($3::bigint[],$4::text[]) h(id,path)
	 ON CONFLICT(source_game,region,house_id) DO UPDATE SET path=excluded.path,retired=false
	 WHERE (c.path,c.retired) IS DISTINCT FROM (excluded.path,false)`, src, region, ids, paths); err != nil {
		return err
	}
	if _, err = r.Worker.Pool.Exec(ctx, `UPDATE marketlens_import.ingest_auction_cursor SET retired=NOT (house_id=ANY($3))
	 WHERE source_game=$1 AND region=$2 AND retired IS DISTINCT FROM NOT (house_id=ANY($3))`, src, region, ids); err != nil {
		return err
	}
	if src != "forever" {
		for more() {
			if err = r.deferGuard(ctx); err != nil {
				return err
			}
			var id int64
			err = r.Worker.Pool.QueryRow(ctx, `SELECT house_id FROM marketlens_import.ingest_auction_cursor
			 WHERE source_game=$1 AND region=$2 AND NOT retired AND house_id<>0
			   AND (members IS NULL OR members_checked_at IS NULL OR members_checked_at<now()-$3::interval)
			 ORDER BY members IS NOT NULL,house_id LIMIT 1`, src, region, auctionMembersEvery.String()).Scan(&id)
			if errors.Is(err, pgx.ErrNoRows) {
				break
			}
			if err != nil {
				return err
			}
			names, err := r.realmMembers(ctx, src, region, id)
			if err != nil {
				return err
			}
			if _, err = r.Worker.Pool.Exec(ctx, `UPDATE marketlens_import.ingest_auction_cursor SET members=$4,members_checked_at=now()
			 WHERE source_game=$1 AND region=$2 AND house_id=$3`, src, region, id, names); err != nil {
				return err
			}
		}
		if !more() {
			return errAuctionStop
		}
	}
	_, err = r.Worker.Pool.Exec(ctx, `INSERT INTO marketlens_import.ingest_auction_catalog(source_game,region,refreshed_at) VALUES($1,$2,now())
	 ON CONFLICT(source_game,region) DO UPDATE SET refreshed_at=excluded.refreshed_at,last_error=NULL`, src, region)
	return err
}

func (r *Runner) realmMembers(ctx context.Context, src, region string, id int64) ([]string, error) {
	group, err := r.apiGet(ctx, dataURL(region, auctionNamespace(src), "connected-realm/"+strconv.FormatInt(id, 10)))
	if err != nil {
		return nil, err
	}
	if group.Status != 200 {
		return nil, fmt.Errorf("connected realm %d HTTP %d", id, group.Status)
	}
	doc, err := source.Object(group.Body)
	if err != nil {
		return nil, err
	}
	var names []string
	for _, v := range source.Array(doc["realms"]) {
		if name := source.Text(source.Map(v)["name"]); name != "" {
			names = append(names, name)
		}
	}
	if len(names) == 0 {
		return nil, fmt.Errorf("connected realm %d has no named members", id)
	}
	return names, nil
}

// Auctions imports due auction houses for the given editions and regions within
// the run budget. Progress lives in ingest_auction_cursor, so a run stopped by
// its budget, a guard or a timeout continues where it left off.
func (r *Runner) Auctions(ctx context.Context, sources, regions []string, limit int) error {
	if limit < 1 || limit > 10000 {
		return fmt.Errorf("auction market limit must be 1..10000")
	}
	for _, src := range sources {
		if src != "retail" && src != "mop-classic" && src != "forever" {
			return fmt.Errorf("unsupported auction edition")
		}
	}
	for _, region := range regions {
		switch region {
		case "us", "eu", "kr", "tw":
		default:
			return fmt.Errorf("unsupported auction region")
		}
	}
	if _, err := r.Worker.Pool.Exec(ctx, `SELECT marketlens_import.ingest_assert_single_writer()`); err != nil {
		return err
	}
	if err := r.deferGuard(ctx); err != nil {
		return err
	}
	budget := r.AuctionBudget
	if budget <= 0 {
		budget = DefaultAuctionBudget
	}
	started := time.Now()
	more := func() bool {
		if time.Since(started) >= budget || ctx.Err() != nil {
			return false
		}
		deadline, ok := ctx.Deadline()
		return !ok || time.Until(deadline) > auctionReserve
	}
	var failed []error
	for _, src := range sources {
		for _, region := range regions {
			if !more() {
				return nil
			}
			err := r.auctionCatalog(ctx, src, region, limit, more)
			if errors.Is(err, errAuctionStop) {
				return nil
			}
			if errors.Is(err, sched.ErrDeferred) || ctx.Err() != nil {
				return err
			}
			if err != nil {
				failed = append(failed, fmt.Errorf("%s %s catalog: %w", src, region, err))
				if _, e := r.Worker.Pool.Exec(ctx, `INSERT INTO marketlens_import.ingest_auction_catalog(source_game,region,last_error) VALUES($1,$2,$3)
				 ON CONFLICT(source_game,region) DO UPDATE SET last_error=excluded.last_error`, src, region, err.Error()); e != nil {
					return e
				}
			}
		}
	}
	visited := map[string]bool{}
	for more() {
		h, err := r.nextAuctionHouse(ctx, sources, regions)
		if errors.Is(err, pgx.ErrNoRows) {
			break
		}
		if err != nil {
			return err
		}
		id := h.source + ":" + h.region + ":" + strconv.FormatInt(h.house, 10)
		if visited[id] {
			break
		}
		visited[id] = true
		err = r.importAuctionHouse(ctx, h)
		if errors.Is(err, errAuctionStop) {
			break
		}
		if errors.Is(err, sched.ErrDeferred) || ctx.Err() != nil {
			return err
		}
		if err != nil {
			failed = append(failed, fmt.Errorf("%s: %w", id, err))
			if e := r.auctionFailure(ctx, h, err); e != nil {
				return e
			}
		}
	}
	if len(failed) > 0 {
		return fmt.Errorf("%d auction house(s) failed; first: %w", len(failed), failed[0])
	}
	return nil
}

func (r *Runner) nextAuctionHouse(ctx context.Context, sources, regions []string) (auctionHouse, error) {
	var h auctionHouse
	err := r.Worker.Pool.QueryRow(ctx, `SELECT source_game,region,house_id,path,members,pending_key,pending_captured,last_modified,last_digest,last_captured,last_ok_at,failures
	 FROM marketlens_import.ingest_auction_cursor
	 WHERE NOT retired AND next_due<=now() AND members IS NOT NULL AND source_game=ANY($1) AND region=ANY($2)
	 ORDER BY next_due,source_game,region,house_id LIMIT 1`, sources, regions).Scan(
		&h.source, &h.region, &h.house, &h.path, &h.members, &h.pendingKey, &h.pendingCaptured, &h.lastModified, &h.lastDigest, &h.lastCaptured, &h.lastOK, &h.failures)
	return h, err
}

func (r *Runner) auctionDone(ctx context.Context, h auctionHouse, captured int64, next time.Duration) error {
	_, err := r.Worker.Pool.Exec(ctx, `UPDATE marketlens_import.ingest_auction_cursor SET last_captured=$4,last_ok_at=now(),last_attempt_at=now(),
	 next_due=now()+$5::interval,pending_key=NULL,pending_captured=NULL,failures=0,last_error=NULL
	 WHERE source_game=$1 AND region=$2 AND house_id=$3`, h.source, h.region, h.house, captured, next.String())
	return err
}

func (r *Runner) auctionLater(ctx context.Context, h auctionHouse, next time.Duration, note *string) error {
	_, err := r.Worker.Pool.Exec(ctx, `UPDATE marketlens_import.ingest_auction_cursor SET last_attempt_at=now(),next_due=now()+$4::interval,last_error=$5
	 WHERE source_game=$1 AND region=$2 AND house_id=$3`, h.source, h.region, h.house, next.String(), note)
	return err
}

// auctionFailure backs a failing house off (15 min doubling, at most 6 h)
// without holding up the rest of the run.
func (r *Runner) auctionFailure(ctx context.Context, h auctionHouse, cause error) error {
	msg := cause.Error()
	if len(msg) > 1000 {
		msg = msg[:1000]
	}
	_, err := r.Worker.Pool.Exec(ctx, `UPDATE marketlens_import.ingest_auction_cursor SET last_attempt_at=now(),failures=failures+1,last_error=$4,
	 next_due=now()+make_interval(secs=>least(21600,900*power(2,least(failures,5)))::integer)
	 WHERE source_game=$1 AND region=$2 AND house_id=$3`, h.source, h.region, h.house, msg)
	return err
}

// runAuctionImport drives one staged snapshot through the chunked import and
// classifies the outcome. done reports a committed receipt.
func (r *Runner) runAuctionImport(ctx context.Context, h auctionHouse, key string, captured int64) (done bool, err error) {
	err = r.Worker.Process(ctx, key)
	var receipt bool
	if e := r.Worker.Pool.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM marketlens_import.ingest_receipts WHERE submission_key=$1)`, key).Scan(&receipt); e != nil {
		return false, e
	}
	if receipt {
		if e := r.countReceipt(ctx, key); e != nil {
			return false, e
		}
		return true, r.auctionDone(ctx, h, captured, auctionDueAfter)
	}
	switch {
	case err == nil:
		// The spool file is gone without a receipt; fetch again.
		_, e := r.Worker.Pool.Exec(ctx, `UPDATE marketlens_import.ingest_auction_cursor SET pending_key=NULL,pending_captured=NULL WHERE source_game=$1 AND region=$2 AND house_id=$3 AND pending_key=$4`, h.source, h.region, h.house, key)
		return false, e
	case errors.Is(err, ingest.ErrBackpressure):
		return false, fmt.Errorf("%w: %w", sched.ErrDeferred, err)
	case errors.Is(err, ingest.ErrYield):
		return false, errAuctionStop
	case errors.Is(err, ingest.ErrBusy), errors.Is(err, ingest.ErrDeferred):
		note := "import pending: " + err.Error()
		return false, r.auctionLater(ctx, h, auctionPending, &note)
	case errors.Is(err, ingest.ErrQuarantined):
		_, e := r.Worker.Pool.Exec(ctx, `UPDATE marketlens_import.ingest_auction_cursor SET pending_key=NULL,pending_captured=NULL WHERE source_game=$1 AND region=$2 AND house_id=$3 AND pending_key=$4`, h.source, h.region, h.house, key)
		if e != nil {
			return false, e
		}
		return false, fmt.Errorf("snapshot %s quarantined", key)
	}
	return false, err
}

func (r *Runner) importAuctionHouse(ctx context.Context, h auctionHouse) error {
	if err := r.deferGuard(ctx); err != nil {
		return err
	}
	// Resume an interrupted import first: committed chunks are skipped.
	if h.pendingKey != nil {
		captured := int64(0)
		if h.pendingCaptured != nil {
			captured = *h.pendingCaptured
		}
		done, err := r.runAuctionImport(ctx, h, *h.pendingKey, captured)
		if done || err != nil {
			return err
		}
		var still bool
		if err = r.Worker.Pool.QueryRow(ctx, `SELECT pending_key IS NOT NULL FROM marketlens_import.ingest_auction_cursor WHERE source_game=$1 AND region=$2 AND house_id=$3`, h.source, h.region, h.house).Scan(&still); err != nil || still {
			return err
		}
		h.pendingKey, h.pendingCaptured = nil, nil
	}
	src, region := h.source, h.region
	cap := auctions.Capture{Source: src, Region: region, House: h.house, Members: h.members, Names: map[int64]string{}, Metadata: map[int64]auctions.Metadata{}}
	ns := auctionNamespace(src)
	paths := []string{h.path}
	if src == "forever" {
		cap.Members = nil
		paths = append(paths, h.path+"/commodities")
		var faction string
		if err := r.Worker.Pool.QueryRow(ctx, `SELECT faction FROM marketlens_import.forever_auction_houses WHERE house_id=$1`, h.house).Scan(&faction); err != nil {
			return err
		}
		var key string
		err := r.Worker.Pool.QueryRow(ctx, `SELECT market FROM marketlens_import.forever_auction_house_markets WHERE region=$1 AND house_id=$2`, region, h.house).Scan(&key)
		if err == nil {
			cap.Game = "realm:" + key
			cap.Mapped = true
		} else if errors.Is(err, pgx.ErrNoRows) {
			cap.Source = "forever-unmapped"
			cap.Game = fmt.Sprintf("house:%s:%d-%s", region, h.house, faction)
		} else {
			return err
		}
	} else {
		if len(h.members) == 0 {
			return fmt.Errorf("connected realm members unknown")
		}
		cap.Game = "realm:" + region + ":" + src + ":" + h.members[0]
	}
	var imported int64
	if err := r.Worker.Pool.QueryRow(ctx, `SELECT coalesce(max(last_captured),0) FROM marketlens_import.ingest_auction_state WHERE source_game=$1 AND game=$2`, cap.Source, cap.Game).Scan(&imported); err != nil {
		return err
	}
	// First visit by the cursor: a snapshot imported within the day (by the
	// previous job version or a manual run) counts as this house's import.
	if h.lastOK == nil && imported > 0 {
		if age := time.Since(time.Unix(imported, 0)); age < auctionDueAfter {
			return r.auctionDone(ctx, h, imported, auctionDueAfter-age)
		}
	}
	modified := make([]string, 0, len(paths))
	hasher := sha256.New()
	for _, path := range paths {
		resp, err := r.apiGet(ctx, dataURL(region, ns, path))
		if err != nil {
			return err
		}
		if resp.Status == 403 || resp.Status == 404 {
			note := fmt.Sprintf("no snapshot: HTTP %d", resp.Status)
			return r.auctionLater(ctx, h, auctionMissing, &note)
		}
		if resp.Status != 200 {
			return fmt.Errorf("auction snapshot HTTP %d", resp.Status)
		}
		cap.Responses = append(cap.Responses, auctions.Response{Body: resp.Body, LastModified: resp.Header.Get("Last-Modified")})
		modified = append(modified, resp.Header.Get("Last-Modified"))
		sum := sha256.Sum256(resp.Body)
		hasher.Write(sum[:])
	}
	digest := hex.EncodeToString(hasher.Sum(nil))
	lastModified := strings.Join(modified, "|")
	captured := int64(0)
	for _, m := range modified {
		at, err := http.ParseTime(m)
		if err != nil {
			return fmt.Errorf("auction Last-Modified is required")
		}
		if captured == 0 || at.Unix() < captured {
			captured = at.Unix()
		}
	}
	// The same snapshot as last time, or one already imported: nothing to
	// write. Look again later for the next snapshot.
	unchanged := h.lastDigest != nil && *h.lastDigest == digest && h.lastCaptured != nil
	if imported >= captured || unchanged {
		if _, err := r.Worker.Pool.Exec(ctx, `UPDATE marketlens_import.ingest_auction_cursor SET last_modified=$4,last_digest=$5
		 WHERE source_game=$1 AND region=$2 AND house_id=$3 AND (last_modified,last_digest) IS DISTINCT FROM ($4,$5)`, h.source, h.region, h.house, lastModified, digest); err != nil {
			return err
		}
		last := imported
		if h.lastCaptured != nil {
			last = max(last, *h.lastCaptured)
		}
		wait := auctionUnchanged
		if age := time.Since(time.Unix(last, 0)); last > 0 && age < auctionDueAfter-auctionUnchanged {
			wait = auctionDueAfter - age
		}
		return r.auctionDone(ctx, h, last, wait)
	}
	key, err := r.stageAuctionCapture(ctx, &cap)
	if err != nil {
		return err
	}
	// Record the staged key before importing so an interrupted run resumes it.
	if _, err = r.Worker.Pool.Exec(ctx, `UPDATE marketlens_import.ingest_auction_cursor SET pending_key=$4,pending_captured=$5,last_modified=$6,last_digest=$7,last_attempt_at=now()
	 WHERE source_game=$1 AND region=$2 AND house_id=$3`, h.source, h.region, h.house, key, captured, lastModified, digest); err != nil {
		return err
	}
	_, err = r.runAuctionImport(ctx, h, key, captured)
	return err
}

func auctionNamesPublished(ctx context.Context, q interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}) (bool, error) {
	var exists bool
	if err := q.QueryRow(ctx, `SELECT to_regprocedure('wc.item_name_published()') IS NOT NULL`).Scan(&exists); err != nil {
		return false, err
	}
	if !exists {
		return false, nil
	}
	var pub bool
	err := q.QueryRow(ctx, `SELECT wc.item_name_published()`).Scan(&pub)
	return pub, err
}

// stageAuctionCapture resolves item names for the incoming ids, keeps large
// API bodies in the document archive and writes the capture to the spool.
func (r *Runner) stageAuctionCapture(ctx context.Context, cap *auctions.Capture) (string, error) {
	src := cap.Source
	if src == "forever-unmapped" {
		src = "forever"
	}
	ids := map[int64]bool{}
	for _, response := range cap.Responses {
		doc, err := source.Object(response.Body)
		if err != nil {
			return "", err
		}
		for _, v := range source.Array(doc["auctions"]) {
			id := source.Int(source.Map(source.Map(v)["item"])["id"])
			if id > 0 {
				ids[id] = true
			}
		}
	}
	// Names are resolved by incoming ids only. Until the dictionary is
	// published, this is the previous newest-snapshot lookup, so a partial
	// dictionary cannot change what an import stores. After publication the
	// dictionary is the only lookup. Unknown names stay explicit item:<id>.
	itemIDs := make([]int64, 0, len(ids))
	for id := range ids {
		itemIDs = append(itemIDs, id)
	}
	published, err := auctionNamesPublished(ctx, r.Worker.Pool)
	if err != nil {
		return "", err
	}
	for start := 0; start < len(itemIDs); start += 500 {
		end := min(start+500, len(itemIDs))
		var rows pgx.Rows
		if published {
			rows, err = r.Worker.Pool.Query(ctx, `SELECT item_id, name FROM wc_serve.item_name
			 WHERE source_game=$1 AND locale='en_US' AND item_id = ANY($2::bigint[])`, src, itemIDs[start:end])
		} else {
			rows, err = r.Worker.Pool.Query(ctx, `SELECT i.item_id,n.name
			 FROM unnest($2::bigint[]) i(item_id) CROSS JOIN LATERAL (
			  SELECT name FROM marketlens_import.local_auction_snapshots
			  WHERE source_game=$1 AND item_id=i.item_id AND name NOT LIKE 'item:%'
			  ORDER BY captured_at DESC LIMIT 1) n`, src, itemIDs[start:end])
		}
		if err != nil {
			var pe *pgconn.PgError
			if published && errors.As(err, &pe) && (pe.Code == "42P01" || pe.Code == "42703") {
				published = false
				rows, err = r.Worker.Pool.Query(ctx, `SELECT i.item_id,n.name
				 FROM unnest($2::bigint[]) i(item_id) CROSS JOIN LATERAL (
				  SELECT name FROM marketlens_import.local_auction_snapshots
				  WHERE source_game=$1 AND item_id=i.item_id AND name NOT LIKE 'item:%'
				  ORDER BY captured_at DESC LIMIT 1) n`, src, itemIDs[start:end])
			}
			if err != nil {
				return "", err
			}
		}
		for rows.Next() {
			var id int64
			var name string
			if err = rows.Scan(&id, &name); err != nil {
				rows.Close()
				return "", err
			}
			cap.Names[id] = name
		}
		err = rows.Err()
		rows.Close()
		if err != nil {
			return "", err
		}
	}
	var hasItems bool
	if err := r.Worker.Pool.QueryRow(ctx, `SELECT to_regclass('marketlens_import.items') IS NOT NULL`).Scan(&hasItems); err != nil {
		return "", err
	}
	if cap.Mapped && hasItems {
		for start := 0; start < len(itemIDs); start += 500 {
			end := min(start+500, len(itemIDs))
			rows, err := r.Worker.Pool.Query(ctx, `SELECT id,name,cat,src,crafter FROM marketlens_import.items WHERE game=$1 AND id=ANY($2)`, cap.Game, itemIDs[start:end])
			if err != nil {
				return "", err
			}
			for rows.Next() {
				var id int64
				var name string
				var meta auctions.Metadata
				if err = rows.Scan(&id, &name, &meta.Category, &meta.Source, &meta.Crafter); err != nil {
					rows.Close()
					return "", err
				}
				cap.Metadata[id] = meta
				if cap.Names[id] == "" {
					cap.Names[id] = name
				}
			}
			err = rows.Err()
			rows.Close()
			if err != nil {
				return "", err
			}
		}
	}
	b, err := json.Marshal(cap)
	if err != nil {
		return "", err
	}
	if len(b) > staging.MaxPayload {
		archive, err := staging.Open(r.Worker.Spool.Root + "/api-documents")
		if err != nil {
			return "", err
		}
		for i, response := range cap.Responses {
			hash := staging.Hash(response.Body)
			key, err := archive.Put(staging.Submission{Source: "Blizzard:" + src + ":" + cap.Region, ID: hash, Edition: src, Kind: "raw_api_document_v1", Payload: response.Body})
			if err != nil {
				return "", err
			}
			cap.Responses[i].ArchiveKey = key
			cap.Responses[i].SHA256 = hash
			cap.Responses[i].Body = nil
		}
		b, err = json.Marshal(cap)
		if err != nil {
			return "", err
		}
	}
	in := staging.Submission{Source: "daily-auctions", ID: cap.Source + ":" + cap.Region + ":" + strconv.FormatInt(cap.House, 10) + ":" + r.now().Format("20060102T150405.000000000Z"), Edition: cap.Source, Kind: auctions.Kind, Payload: b}
	return r.Worker.Spool.Put(in)
}
