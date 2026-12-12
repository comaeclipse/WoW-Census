// Package feed is the shared change feed: authoritative writers emit changed
// entity keys, and each downstream consumer processes and acknowledges them
// independently. Schema: db/migrations/1000_wc_core.sql.
//
// Correctness contract for consumers:
//
//   - Work is state-based, not event-based. A consumer reads the entity's
//     current authoritative state, compares it with the contribution it applied
//     last time (its own applied-state table, keyed like the feed), applies the
//     difference, and stores the new contribution. Duplicate, reordered or
//     retried deliveries therefore cannot double-count.
//   - Apply, applied-state update and Ack happen in ONE transaction (Process
//     does this). A crash rolls all of it back; the lease expires; it is retried.
//   - Lock the applied-state rows (SELECT ... FOR UPDATE, keys in sorted order)
//     before reading authoritative state. Two workers that overlap after a lease
//     expiry then serialize, and the second computes a zero difference.
//   - A change that arrives while an entity is being processed bumps its
//     version; Ack keeps that row pending, so it is processed again.
//   - A deleted or merged-away entity has no current state: its contribution is
//     empty and the previous one is subtracted.
package feed

import (
	"context"
	"fmt"
	"sort"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Item is one pending entity for a consumer.
type Item struct {
	Kind, Edition, Key string
	Version            int64
}

// Execer is satisfied by pgx.Tx, *pgx.Conn and *pgxpool.Pool.
type Execer interface {
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
}

// Emit records changed entities for every subscribed consumer. Call it inside
// the transaction that wrote the authoritative rows, so both commit together.
func Emit(ctx context.Context, tx Execer, kind, edition string, keys []string) error {
	if len(keys) == 0 {
		return nil
	}
	_, err := tx.Exec(ctx, `SELECT wc.feed_emit($1, $2, $3)`, kind, edition, keys)
	return err
}

// Invalidate queues cache keys for purge. Call it in the transaction that
// wrote the serving rows; the web tier is notified only after commit.
func Invalidate(ctx context.Context, tx Execer, scope string, keys []string) error {
	if len(keys) == 0 {
		return nil
	}
	_, err := tx.Exec(ctx, `SELECT wc.invalidate($1, $2)`, scope, keys)
	return err
}

// Consumer claims and acknowledges work for one named consumer.
type Consumer struct {
	Pool  *pgxpool.Pool
	Name  string        // wc.feed_consumer.name
	Owner string        // unique per process, e.g. host:pid
	Lease time.Duration // must exceed the worker role's statement_timeout
}

// Claim leases up to limit ready items in a short transaction of its own.
func (c *Consumer) Claim(ctx context.Context, limit int) ([]Item, error) {
	rows, err := c.Pool.Query(ctx, `SELECT kind, edition, key, version FROM wc.feed_claim($1, $2, $3, $4)`,
		c.Name, c.Owner, limit, c.Lease)
	if err != nil {
		return nil, err
	}
	items, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (Item, error) {
		var it Item
		err := r.Scan(&it.Kind, &it.Edition, &it.Key, &it.Version)
		return it, err
	})
	if err != nil {
		return nil, err
	}
	sort.Slice(items, func(i, j int) bool { return less(items[i], items[j]) })
	return items, nil
}

// Ack acknowledges items inside the caller's transaction and returns how many
// were completed (the rest changed meanwhile and stay pending).
func (c *Consumer) Ack(ctx context.Context, tx pgx.Tx, items []Item) (int, error) {
	kinds := make([]string, len(items))
	eds := make([]string, len(items))
	keys := make([]string, len(items))
	vers := make([]int64, len(items))
	for i, it := range items {
		kinds[i], eds[i], keys[i], vers[i] = it.Kind, it.Edition, it.Key, it.Version
	}
	var n int
	err := tx.QueryRow(ctx, `SELECT wc.feed_ack($1, $2, $3, $4, $5, $6)`, c.Name, c.Owner, kinds, eds, keys, vers).Scan(&n)
	return n, err
}

// Fail releases one item with exponential backoff and records the error.
func (c *Consumer) Fail(ctx context.Context, it Item, cause error) error {
	_, err := c.Pool.Exec(ctx, `SELECT wc.feed_fail($1, $2, $3, $4, $5, $6)`,
		c.Name, c.Owner, it.Kind, it.Edition, it.Key, cause.Error())
	return err
}

// Apply does a batch's work inside the processing transaction.
type Apply func(ctx context.Context, tx pgx.Tx, items []Item) error

// Process claims one batch, applies it and acknowledges it in one transaction.
// If the batch fails it is retried item by item so one bad entity cannot block
// the rest; items that still fail are released with backoff.
// It returns the number of items acknowledged.
func (c *Consumer) Process(ctx context.Context, limit int, apply Apply) (int, error) {
	progress, err := c.ProcessBatch(ctx, limit, apply)
	return progress.Completed, err
}

// Progress distinguishes committed processing from deletion of queue entries.
// A paged consumer can commit useful work and re-emit its key: Applied is then
// positive while Completed is zero. Treating that case as idle delays every
// page and can make an otherwise bounded bootstrap take days.
type Progress struct{ Applied, Completed int }

func (c *Consumer) ProcessBatch(ctx context.Context, limit int, apply Apply) (Progress, error) {
	items, err := c.Claim(ctx, limit)
	if err != nil || len(items) == 0 {
		return Progress{}, err
	}
	n, err := c.applyAck(ctx, items, apply)
	if err == nil {
		return Progress{Applied: len(items), Completed: n}, nil
	}
	if len(items) == 1 {
		if ferr := c.Fail(ctx, items[0], err); ferr != nil {
			return Progress{}, fmt.Errorf("%w (and recording the failure: %v)", err, ferr)
		}
		return Progress{}, err
	}
	total := Progress{}
	for _, it := range items {
		k, err := c.applyAck(ctx, []Item{it}, apply)
		if err != nil {
			if ferr := c.Fail(ctx, it, err); ferr != nil {
				return total, ferr
			}
			continue
		}
		total.Applied++
		total.Completed += k
	}
	return total, nil
}

func (c *Consumer) applyAck(ctx context.Context, items []Item, apply Apply) (n int, err error) {
	err = pgx.BeginFunc(ctx, c.Pool, func(tx pgx.Tx) error {
		if err := apply(ctx, tx, items); err != nil {
			return err
		}
		n, err = c.Ack(ctx, tx, items)
		return err
	})
	return n, err
}

func less(a, b Item) bool {
	if a.Kind != b.Kind {
		return a.Kind < b.Kind
	}
	if a.Edition != b.Edition {
		return a.Edition < b.Edition
	}
	return a.Key < b.Key
}
