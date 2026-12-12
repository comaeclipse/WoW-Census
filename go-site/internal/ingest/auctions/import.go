// Package auctions stores immutable API price observations and their received
// source documents. Current-item summaries/history/serving rows belong to Grok.
package auctions

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/jackc/pgx/v5"
	"math"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"
	"wowcensus.io/go-site/internal/ingest"
	"wowcensus.io/go-site/internal/ingest/source"
	"wowcensus.io/go-site/internal/ingest/staging"
	"wowcensus.io/go-site/internal/worker/feed"
)

const Kind = "auction_snapshot_v1"

// InlineDocuments is the most raw API JSON one capture stores inline in
// ingest_auction_documents. Parsing a larger body into jsonb inside the
// import's final chunk does not fit its 3.5 s statement budget (Forever
// house + commodities documents reach ~50 MB), so a larger capture stores a
// reference to its byte-exact spool submission and per-document hashes.
const InlineDocuments = 8 << 20

type documentRef struct {
	SHA256       string `json:"sha256"`
	Bytes        int    `json:"bytes"`
	LastModified string `json:"last_modified"`
}

// []byte deliberately uses base64 in the spool: RawMessage marshaling would
// compact JSON and change the original API bytes used by the legacy SHA ledger.
type Response struct {
	Body         []byte `json:"body"`
	LastModified string `json:"last_modified"`
	ArchiveKey   string `json:"archive_key,omitempty"`
	SHA256       string `json:"sha256,omitempty"`
}
type Metadata struct {
	Category *string `json:"category"`
	Source   *string `json:"source"`
	Crafter  *string `json:"crafter"`
}
type Capture struct {
	Source, Region, Game string
	House                int64
	Members              []string
	Mapped               bool
	Responses            []Response
	Names                map[int64]string
	Metadata             map[int64]Metadata
}
type price struct{ p, q int64 }
type point struct {
	id, q, n, value int64
	prices          []price
}
type row struct {
	Item struct {
		ID  int64 `json:"id"`
		Pet int64 `json:"pet_species_id"`
	} `json:"item"`
	Quantity int64  `json:"quantity"`
	Unit     *int64 `json:"unit_price"`
	Buyout   int64  `json:"buyout"`
	Bid      int64  `json:"bid"`
}

func add(a, b int64) (int64, error) {
	if b < 0 || a > math.MaxInt64-b {
		return 0, fmt.Errorf("auction quantity/value exceeds bigint")
	}
	return a + b, nil
}
func multiply(a, b int64) (int64, error) {
	if a < 0 || b < 0 || (b != 0 && a > math.MaxInt64/b) {
		return 0, fmt.Errorf("auction price exceeds bigint")
	}
	return a * b, nil
}
func median(prices []price) int64 {
	sort.Slice(prices, func(i, j int) bool { return prices[i].p < prices[j].p })
	total := int64(0)
	for _, p := range prices {
		total += p.q
	}
	at := int64(0)
	for _, p := range prices {
		at += p.q
		if at >= total/2+total%2 {
			return p.p
		}
	}
	return 0
}

func Prepare(_ context.Context, in staging.Submission) ([]ingest.Apply, error) {
	var c Capture
	if err := json.Unmarshal(in.Payload, &c); err != nil {
		return nil, err
	}
	if c.Source != in.Edition || c.Game == "" || c.Region == "" || len(c.Responses) == 0 || len(c.Responses) > 2 {
		return nil, fmt.Errorf("invalid auction capture metadata")
	}
	forever := strings.HasPrefix(c.Source, "forever")
	groups := map[int64]*point{}
	captured := int64(0)
	hasher := sha256.New()
	digest := ""
	var rawDocs []json.RawMessage
	var refs []documentRef
	rawBytes := 0
	for _, response := range c.Responses {
		stamp, err := http.ParseTime(response.LastModified)
		if err != nil {
			return nil, fmt.Errorf("auction Last-Modified is required")
		}
		at := stamp.Unix()
		if captured == 0 || at < captured {
			captured = at
		}
		h := sha256.Sum256(response.Body)
		hasher.Write(h[:])
		if !forever {
			digest = hex.EncodeToString(h[:])
		}
		rawDocs = append(rawDocs, json.RawMessage(response.Body))
		refs = append(refs, documentRef{SHA256: hex.EncodeToString(h[:]), Bytes: len(response.Body), LastModified: response.LastModified})
		rawBytes += len(response.Body)
		var body struct {
			Auctions []row `json:"auctions"`
		}
		if err = json.Unmarshal(response.Body, &body); err != nil {
			return nil, err
		}
		for _, a := range body.Auctions {
			if !forever && a.Item.Pet > 0 {
				continue
			}
			if a.Item.ID <= 0 || a.Quantity <= 0 {
				continue
			}
			total := a.Buyout
			if total == 0 && !forever {
				total = a.Bid
			}
			if a.Unit != nil && (!forever || *a.Unit != 0) {
				total, err = multiply(*a.Unit, a.Quantity)
				if err != nil {
					return nil, err
				}
			}
			unit := total / a.Quantity
			if forever && unit == 0 {
				continue
			}
			if forever {
				total, err = multiply(unit, a.Quantity)
				if err != nil {
					return nil, err
				}
			}
			p := groups[a.Item.ID]
			if p == nil {
				p = &point{id: a.Item.ID}
				groups[p.id] = p
			}
			p.q, err = add(p.q, a.Quantity)
			if err != nil {
				return nil, err
			}
			p.value, err = add(p.value, total)
			if err != nil {
				return nil, err
			}
			p.n++
			if unit > 0 {
				p.prices = append(p.prices, price{unit, a.Quantity})
			}
		}
	}
	if forever {
		digest = hex.EncodeToString(hasher.Sum(nil))
	}
	if captured <= 0 {
		return nil, fmt.Errorf("invalid auction snapshot timestamp")
	}
	ids := make([]int64, 0, len(groups))
	for id := range groups {
		ids = append(ids, id)
	}
	sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })
	captureID := digest + ":" + strconv.FormatInt(captured, 10)
	kind, bucket := "blizzard-retail-auctions", fmt.Sprintf("%s:%d", c.Region, c.House)
	if c.Source == "mop-classic" {
		kind = "blizzard-mop-auctions"
	} else if c.Source == "retail" && c.House == 0 {
		kind = "blizzard-retail-commodities"
	}
	if forever {
		kind = "blizzard-forever-auctions"
		bucket = fmt.Sprintf("api:%s:house-%d", c.Region, c.House)
	}
	lock := func(ctx context.Context, tx pgx.Tx) (bool, error) {
		if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1,0))`, "wcingest:auction:"+c.Source+":"+c.Game); err != nil {
			return false, err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO marketlens_import.ingest_auction_state(source_game,game) VALUES($1,$2) ON CONFLICT DO NOTHING`, c.Source, c.Game); err != nil {
			return false, err
		}
		var latest int64
		var active *string
		var lease *time.Time
		if err := tx.QueryRow(ctx, `SELECT last_captured,active_capture,lease_until FROM marketlens_import.ingest_auction_state WHERE source_game=$1 AND game=$2 FOR UPDATE`, c.Source, c.Game).Scan(&latest, &active, &lease); err != nil {
			return false, err
		}
		if latest >= captured {
			return false, nil
		}
		if active != nil && *active != captureID && lease != nil && lease.After(time.Now()) {
			return false, ingest.ErrBusy
		}
		if active == nil {
			if forever {
				var imported bool
				if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM marketlens_import.local_imports WHERE source_sha256=$1 AND kind=$2 AND bucket=$3)`, digest, kind, bucket).Scan(&imported); err != nil {
					return false, err
				}
				if imported {
					return false, nil
				}
			}
			var updated *string
			err := tx.QueryRow(ctx, `SELECT updated_at FROM marketlens_import.datasets WHERE game=$1`, c.Game).Scan(&updated)
			if err != nil && !errors.Is(err, pgx.ErrNoRows) {
				return false, err
			}
			if c.Mapped && errors.Is(err, pgx.ErrNoRows) {
				return false, fmt.Errorf("verified Forever market is missing its dataset")
			}
			if updated != nil {
				at, err := time.Parse(time.RFC3339, *updated)
				if err != nil {
					return false, err
				}
				if at.Unix() >= captured {
					return false, nil
				}
			}
		}
		_, err := tx.Exec(ctx, `UPDATE marketlens_import.ingest_auction_state SET active_capture=$3,lease_until=now()+interval '1 minute' WHERE source_game=$1 AND game=$2`, c.Source, c.Game, captureID)
		return true, err
	}
	var plan []ingest.Apply
	for start := 0; start < len(ids); start += 100 {
		end := min(start+100, len(ids))
		batch := ids[start:end]
		plan = append(plan, func(ctx context.Context, tx pgx.Tx) (int64, error) {
			ok, err := lock(ctx, tx)
			if err != nil || !ok {
				return 0, err
			}
			var changed int64
			var keys []string
			for _, id := range batch {
				p := groups[id]
				lowest := int64(0)
				for _, price := range p.prices {
					if lowest == 0 || price.p < lowest {
						lowest = price.p
					}
				}
				med := median(p.prices)
				name := c.Names[id]
				if c.Mapped {
					name = strings.TrimSpace(name)
				}
				if name == "" {
					name = "item:" + strconv.FormatInt(id, 10)
				}
				var category, itemSource, crafter any
				var sellers, concentration any
				if forever {
					if c.Mapped {
						meta := c.Metadata[id]
						category = meta.Category
						itemSource = meta.Source
						crafter = meta.Crafter
					}
					sellers = int64(0)
					concentration = int64(0)
				} else {
					itemSource = "Blizzard Game Data API"
				}
				tag, err := tx.Exec(ctx, `INSERT INTO marketlens_import.local_auction_snapshots(source_game,game,item_id,captured_at,name,category,item_source,crafter,quantity,auctions,sellers,lowest,median,weighted_average,top_seller_concentration,source_sha256)
     VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16) ON CONFLICT DO NOTHING`, c.Source, c.Game, id, captured, name, category, itemSource, crafter, p.q, p.n, sellers, lowest, med, p.value/p.q, concentration, digest)
				if err != nil {
					return 0, err
				}
				if tag.RowsAffected() > 0 {
					if c.Source != "forever-unmapped" {
						value, average := p.value, p.value/p.q
						if forever {
							average = med
							if average == 0 {
								average = p.value / p.q
							}
							value = average * p.q
						}
						if err := source.History(ctx, tx, c.Game, id, captured, value, average, p.q); err != nil {
							return 0, err
						}
					}
					changed++
					keys = append(keys, c.Game+":"+strconv.FormatInt(id, 10))
				}
			}
			return changed, feed.Emit(ctx, tx, "auction_item", c.Source, keys)
		})
	}
	plan = append(plan, func(ctx context.Context, tx pgx.Tx) (int64, error) {
		ok, err := lock(ctx, tx)
		if err != nil || !ok {
			return 0, err
		}
		documents, _ := json.Marshal(rawDocs)
		if rawBytes > InlineDocuments {
			documents, _ = json.Marshal(map[string]any{"stored": "spool", "submission_key": in.Key(), "documents": refs})
		}
		tag, err := tx.Exec(ctx, `INSERT INTO marketlens_import.ingest_auction_documents VALUES($1,$2,$3,$4,$5,$6,$7) ON CONFLICT DO NOTHING`, c.Source, c.Game, captured, c.Region, c.House, digest, string(documents))
		if err != nil {
			return 0, err
		}
		_, err = tx.Exec(ctx, `UPDATE marketlens_import.ingest_auction_state SET last_captured=$3,active_capture=NULL,lease_until=NULL WHERE source_game=$1 AND game=$2`, c.Source, c.Game, captured)
		if err != nil {
			return 0, err
		}
		if tag.RowsAffected() > 0 {
			page := map[string]string{"retail": "/retail/auctionhouse", "mop-classic": "/mop/auctionhouse", "forever": "/forever/auctionhouse", "forever-unmapped": "/forever/auctionhouse"}[c.Source]
			if page != "" {
				if _, err = tx.Exec(ctx, `INSERT INTO marketlens_import.hourly_armory_cache(path) VALUES($1) ON CONFLICT(path) DO UPDATE SET queued_at=excluded.queued_at`, page); err != nil {
					return 0, err
				}
			}
			if err = feed.Emit(ctx, tx, "auction_house", c.Source, []string{c.Game}); err != nil {
				return 0, err
			}
		}
		if c.Source != "forever-unmapped" {
			var old string
			err = tx.QueryRow(ctx, `SELECT source_game FROM marketlens_import.datasets WHERE game=$1`, c.Game).Scan(&old)
			if err != nil && !errors.Is(err, pgx.ErrNoRows) {
				return 0, err
			}
			updated, err := tx.Exec(ctx, `INSERT INTO marketlens_import.datasets(game,source_game,updated_at) VALUES($1,$2,$3) ON CONFLICT(game) DO UPDATE SET source_game=excluded.source_game,updated_at=excluded.updated_at WHERE (datasets.updated_at IS NULL OR datasets.updated_at<excluded.updated_at) AND (datasets.source_game,datasets.updated_at) IS DISTINCT FROM (excluded.source_game,excluded.updated_at)`, c.Game, c.Source, time.Unix(captured, 0).UTC().Format(time.RFC3339))
			if err != nil {
				return 0, err
			}
			if updated.RowsAffected() > 0 {
				if err = feed.Emit(ctx, tx, "collection", c.Source, []string{c.Game}); err != nil {
					return 0, err
				}
				if old != "" && old != c.Source {
					if err = feed.Emit(ctx, tx, "collection", old, []string{c.Game}); err != nil {
						return 0, err
					}
				}
			}
		}
		details, _ := json.Marshal(map[string]any{"game": c.Game, "items": len(groups), "region": c.Region, "connectedRealmId": c.House, "members": c.Members})
		if _, err = tx.Exec(ctx, `INSERT INTO marketlens_import.local_imports VALUES($1,$2,$3,$4,$5,$6) ON CONFLICT DO NOTHING`, digest, kind, bucket, c.Source, time.Unix(captured, 0).UTC().Format(time.RFC3339), string(details)); err != nil {
			return 0, err
		}
		return tag.RowsAffected(), nil
	})
	return plan, nil
}

// WithArchive keeps large API bodies outside the small import envelope, while
// validating every referenced byte hash before preparing database work.
func WithArchive(archive *staging.Spool) ingest.PreparePlan {
	return func(ctx context.Context, in staging.Submission) ([]ingest.Apply, error) {
		var capture Capture
		if err := json.Unmarshal(in.Payload, &capture); err != nil {
			return nil, err
		}
		for i, response := range capture.Responses {
			if response.ArchiveKey == "" {
				continue
			}
			raw, err := archive.Read(response.ArchiveKey)
			if err != nil {
				return nil, err
			}
			if raw.Kind != "raw_api_document_v1" || staging.Hash(raw.Payload) != response.SHA256 {
				return nil, fmt.Errorf("auction archive hash mismatch")
			}
			capture.Responses[i].Body = raw.Payload
		}
		b, err := json.Marshal(capture)
		if err != nil {
			return nil, err
		}
		in.Payload = b
		return Prepare(ctx, in)
	}
}
