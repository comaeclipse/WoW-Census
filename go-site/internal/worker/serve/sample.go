// Package serve maintains page-ready tables from the change feed.
//
// Sample membership is state-based. For each claimed character the apply
// locks the edition edge, then the applied row, reads that one character's
// current timestamp through Source, and stores it. A full sample's cutoff is
// the Nth newest timestamp; membership is every stored timestamp at or after
// that cutoff. Characters who only cross the cutoff are updated. Apply,
// applied-state and the caller's Ack are one transaction (feed.Consumer.Process).
package serve

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"time"

	"github.com/jackc/pgx/v5"

	"wowcensus.io/go-site/internal/worker/feed"
)

const (
	// ArmorySample is the newest-N Armory login sample (live limit 20_000).
	ArmorySample = "armory"
	// ArmoryKind is the feed kind whose key is the character identity id.
	ArmoryKind = "armory_profile"
	// ArmoryConsumer is the wc.feed_consumer name. Claude subscribes it.
	ArmoryConsumer = "serve_armory_sample"
	// ArmoryLimit is the N in "newest N". Ties at the cutoff stay in.
	ArmoryLimit = 20000
	// SampleScope is the wc.page_invalidation scope for sample pages.
	SampleScope = "sample"
)

// Login is one profile's last_login_at. Gone means the profile row is absent.
// At is nil when the profile exists and the login is null. A null login is a
// member only while the edition has fewer than N profiles.
type Login struct {
	Gone bool
	At   *time.Time
}

// Source returns one character's current sample timestamp. The lookup is one
// indexed read inside the apply transaction.
type Source func(ctx context.Context, tx pgx.Tx, edition, key string) (Login, error)

// Membership is one newest-N sample.
type Membership struct {
	Sample string
	Kind   string
	Limit  int
	Source Source
}

// Armory is the Armory login sample. source is the single-row last_login read;
// it stays a callback until Claude names the identity join.
func Armory(source Source) *Membership {
	return &Membership{Sample: ArmorySample, Kind: ArmoryKind, Limit: ArmoryLimit, Source: source}
}

type prior struct {
	exists bool
	seen   *time.Time
	in     bool
}

// Apply folds items into sample membership. It is the feed.Apply callback:
// the consumer acknowledges the same items after Apply returns nil.
func (m *Membership) Apply(ctx context.Context, tx pgx.Tx, items []feed.Item) error {
	if len(items) == 0 {
		return nil
	}
	if m.Source == nil || m.Limit < 1 || m.Sample == "" || m.Kind == "" {
		return errors.New("serve: sample consumer is not configured")
	}
	sort.Slice(items, func(i, j int) bool {
		if items[i].Edition != items[j].Edition {
			return items[i].Edition < items[j].Edition
		}
		return items[i].Key < items[j].Key
	})
	editions := make([]string, 0, 1)
	for _, it := range items {
		if it.Kind != m.Kind {
			return fmt.Errorf("serve %s: unexpected kind %q", m.Sample, it.Kind)
		}
		if len(editions) == 0 || editions[len(editions)-1] != it.Edition {
			editions = append(editions, it.Edition)
		}
	}
	if err := m.lockEdges(ctx, tx, editions); err != nil {
		return err
	}
	priors := make(map[string]prior, len(items))
	for _, it := range items {
		p, err := lockPrior(ctx, tx, m.Sample, it.Edition, it.Key)
		if err != nil {
			return err
		}
		priors[itemID(it)] = p
	}

	changed := map[string]bool{}
	touched := map[string]bool{}
	for _, it := range items {
		id := itemID(it)
		cur, err := m.Source(ctx, tx, it.Edition, it.Key)
		if err != nil {
			return err
		}
		did, err := foldOne(ctx, tx, m.Sample, it.Edition, it.Key, priors[id], cur)
		if err != nil {
			return err
		}
		if did {
			changed[it.Edition] = true
			touched[id] = true
		}
	}

	flipped := map[string]bool{}
	for _, ed := range editions {
		if !changed[ed] {
			continue
		}
		keys, err := rebalance(ctx, tx, m.Sample, ed)
		if err != nil {
			return err
		}
		for _, k := range keys {
			flipped[itemID(feed.Item{Edition: ed, Key: k})] = true
		}
	}

	// Purge a character who entered, left, or stayed in while their timestamp
	// changed, plus anyone else the cutoff pushed across the boundary.
	dirtySet := map[string]struct{}{}
	editionDirty := map[string]bool{}
	mark := func(edition, key string) {
		dirtySet[edition+"/"+key] = struct{}{}
		editionDirty[edition] = true
	}
	for _, it := range items {
		if !touched[itemID(it)] {
			continue
		}
		nowIn, err := inSample(ctx, tx, m.Sample, it.Edition, it.Key)
		if err != nil {
			return err
		}
		if (priors[itemID(it)].exists && priors[itemID(it)].in) || nowIn {
			mark(it.Edition, it.Key)
		}
	}
	for id := range flipped {
		ed, key := splitID(id)
		mark(ed, key)
	}
	dirty := make([]string, 0, len(dirtySet)+len(editionDirty))
	for key := range dirtySet {
		dirty = append(dirty, key)
	}
	for ed := range editionDirty {
		dirty = append(dirty, "edition/"+ed)
	}
	return feed.Invalidate(ctx, tx, SampleScope+":"+m.Sample, dirty)
}

func (m *Membership) lockEdges(ctx context.Context, tx pgx.Tx, editions []string) error {
	for _, ed := range editions {
		if _, err := tx.Exec(ctx, `INSERT INTO wc_serve.sample_edge (sample, edition, lim, members)
			VALUES ($1, $2, $3, 0) ON CONFLICT DO NOTHING`, m.Sample, ed, m.Limit); err != nil {
			return err
		}
		var lim int
		if err := tx.QueryRow(ctx, `SELECT lim FROM wc_serve.sample_edge
			WHERE sample = $1 AND edition = $2 FOR UPDATE`, m.Sample, ed).Scan(&lim); err != nil {
			return err
		}
		if lim != m.Limit {
			return fmt.Errorf("serve %s edition %s limit is %d, caller passed %d", m.Sample, ed, lim, m.Limit)
		}
	}
	return nil
}

func lockPrior(ctx context.Context, tx pgx.Tx, sample, edition, key string) (prior, error) {
	var p prior
	err := tx.QueryRow(ctx, `SELECT seen_at, in_sample FROM wc_serve.sample_seen
		WHERE sample = $1 AND edition = $2 AND key = $3 FOR UPDATE`, sample, edition, key).Scan(&p.seen, &p.in)
	if errors.Is(err, pgx.ErrNoRows) {
		return prior{}, nil
	}
	if err != nil {
		return prior{}, err
	}
	p.exists = true
	return p, nil
}

// foldOne writes this character's timestamp. False means the applied row already matched.
// A null login is stored; rebalance decides whether it is inside the sample.
func foldOne(ctx context.Context, tx pgx.Tx, sample, edition, key string, p prior, cur Login) (bool, error) {
	if cur.Gone {
		if !p.exists {
			return false, nil
		}
		_, err := tx.Exec(ctx, `DELETE FROM wc_serve.sample_seen WHERE sample = $1 AND edition = $2 AND key = $3`, sample, edition, key)
		return true, err
	}
	if p.exists && sameInstant(p.seen, cur.At) {
		return false, nil
	}
	if p.exists {
		_, err := tx.Exec(ctx, `UPDATE wc_serve.sample_seen SET seen_at = $4
			WHERE sample = $1 AND edition = $2 AND key = $3`, sample, edition, key, cur.At)
		return true, err
	}
	_, err := tx.Exec(ctx, `INSERT INTO wc_serve.sample_seen (sample, edition, key, seen_at, in_sample)
		VALUES ($1, $2, $3, $4, false)`, sample, edition, key, cur.At)
	return true, err
}

func sameInstant(a, b *time.Time) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return a.Equal(*b)
}

// rebalance moves in_sample to the legacy cutoff and returns keys that flipped.
// Fewer than N profiles: everyone is in, including null logins.
// N or more, and the Nth login is null: only non-null logins are in.
// Otherwise everyone at or after that timestamp is in, and ties stay in.
func rebalance(ctx context.Context, tx pgx.Tx, sample, edition string) ([]string, error) {
	var lim, n int
	if err := tx.QueryRow(ctx, `SELECT lim FROM wc_serve.sample_edge WHERE sample = $1 AND edition = $2`, sample, edition).Scan(&lim); err != nil {
		return nil, err
	}
	// Only n < lim matters: count at most lim rows instead of the whole edition.
	// The ORDER BY keeps this a bounded index-only scan of sample_seen_order.
	if err := tx.QueryRow(ctx, `SELECT count(*) FROM (SELECT 1 FROM wc_serve.sample_seen
		WHERE sample = $1 AND edition = $2
		ORDER BY seen_at DESC NULLS LAST, key COLLATE "C" DESC LIMIT $3) s`, sample, edition, lim).Scan(&n); err != nil {
		return nil, err
	}
	var nthAt *time.Time
	var nthKey *string
	var flips []string
	if n < lim {
		keys, err := returningKeys(ctx, tx, `UPDATE wc_serve.sample_seen SET in_sample = true
			WHERE sample = $1 AND edition = $2 AND NOT in_sample RETURNING key`, sample, edition)
		if err != nil {
			return nil, err
		}
		flips = keys
	} else {
		err := tx.QueryRow(ctx, `SELECT seen_at, key FROM wc_serve.sample_seen
			WHERE sample = $1 AND edition = $2
			ORDER BY seen_at DESC NULLS LAST, key COLLATE "C" DESC
			OFFSET $3 LIMIT 1`, sample, edition, lim-1).Scan(&nthAt, &nthKey)
		if err != nil {
			return nil, err
		}
		if nthAt == nil {
			keys, err := returningKeys(ctx, tx, `UPDATE wc_serve.sample_seen SET in_sample = seen_at IS NOT NULL
				WHERE sample = $1 AND edition = $2 AND in_sample IS DISTINCT FROM (seen_at IS NOT NULL)
				RETURNING key`, sample, edition)
			if err != nil {
				return nil, err
			}
			flips = keys
			nthKey = nil
		} else {
			enter, err := returningKeys(ctx, tx, `UPDATE wc_serve.sample_seen SET in_sample = true
				WHERE sample = $1 AND edition = $2 AND NOT in_sample AND seen_at >= $3 RETURNING key`, sample, edition, *nthAt)
			if err != nil {
				return nil, err
			}
			exit, err := returningKeys(ctx, tx, `UPDATE wc_serve.sample_seen SET in_sample = false
				WHERE sample = $1 AND edition = $2 AND in_sample AND (seen_at IS NULL OR seen_at < $3) RETURNING key`, sample, edition, *nthAt)
			if err != nil {
				return nil, err
			}
			flips = append(enter, exit...)
		}
	}
	if _, err := tx.Exec(ctx, `UPDATE wc_serve.sample_edge e
		SET nth_at = $3, nth_key = $4,
		    members = (SELECT count(*)::int FROM wc_serve.sample_seen s
		               WHERE s.sample = e.sample AND s.edition = e.edition AND s.in_sample)
		WHERE e.sample = $1 AND e.edition = $2`, sample, edition, nthAt, nthKey); err != nil {
		return nil, err
	}
	return flips, nil
}

func returningKeys(ctx context.Context, tx pgx.Tx, sql string, args ...any) ([]string, error) {
	rows, err := tx.Query(ctx, sql, args...)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

func inSample(ctx context.Context, tx pgx.Tx, sample, edition, key string) (bool, error) {
	var in bool
	err := tx.QueryRow(ctx, `SELECT in_sample FROM wc_serve.sample_seen
		WHERE sample = $1 AND edition = $2 AND key = $3`, sample, edition, key).Scan(&in)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	return in, err
}

func itemID(it feed.Item) string {
	return it.Edition + "\x00" + it.Key
}

func splitID(id string) (edition, key string) {
	for i := 0; i < len(id); i++ {
		if id[i] == 0 {
			return id[:i], id[i+1:]
		}
	}
	return id, ""
}
