package rolling

import (
	"context"
	"fmt"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"slices"
	"strconv"
	"time"
	"wowcensus.io/go-site/internal/worker/feed"
)

// CaptureReady prevents an enabled consumer with staged or partially disabled
// triggers from freezing or advancing a bootstrap range.
func CaptureReady(ctx context.Context, q interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}) (bool, error) {
	var ready bool
	err := q.QueryRow(ctx, `SELECT enabled
	 AND (SELECT count(*) FROM pg_trigger WHERE tgfoid=to_regprocedure('wc.rolling_capture()') AND tgenabled IN ('O','A'))=57
	 AND (SELECT count(*) FROM pg_trigger WHERE tgfoid=to_regprocedure('wc.rolling_indirect()') AND tgenabled IN ('O','A'))=39
	 AND (SELECT count(*) FROM pg_trigger WHERE tgfoid=to_regprocedure('wc.facet_capture()') AND tgenabled IN ('O','A'))=8
 FROM wc.feed_consumer WHERE name=$1`, Consumer).Scan(&ready)
	return ready, err
}

// Bootstrap reconciles a frozen initial identity range by primary-key cursor.
// The consumer must already be enabled so concurrent source commits are queued.
// New identities beyond the high-water mark are processed by the durable feed;
// continuous ingestion therefore cannot prevent bootstrap from completing.
// Completion does not publish the counters: parity/coverage gates are separate.
func (e *Engine) Bootstrap(ctx context.Context, pool *pgxpool.Pool, limit int) (int64, error) {
	if limit < 1 || limit > 256 {
		return 0, fmt.Errorf("rolling: bootstrap identity budget must be 1..256")
	}
	var processed int64
	ctx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		if err := transactionLimits(ctx, tx); err != nil {
			return err
		}
		enabled, err := CaptureReady(ctx, tx)
		if err != nil {
			return err
		}
		if !enabled {
			return fmt.Errorf("rolling: bootstrap requires enabled durable change capture")
		}
		var after int64
		var through *int64
		var done bool
		if err := tx.QueryRow(ctx, `SELECT after_identity,through_identity,done FROM wc.rolling_bootstrap WHERE id FOR UPDATE`).Scan(&after, &through, &done); err != nil {
			return err
		}
		if done {
			return nil
		}
		if through == nil {
			var end int64
			if err := tx.QueryRow(ctx, `SELECT coalesce((SELECT id FROM wc.character_identity ORDER BY id DESC LIMIT 1),0)`).Scan(&end); err != nil {
				return err
			}
			through = &end
		}
		// Scoped pages share this row lock and the original high water. Once
		// the global walk begins, new scoped admissions are prohibited.
		var edition string
		var cursor int64
		err = tx.QueryRow(ctx, `SELECT edition,after_identity FROM wc.rolling_edition_bootstrap
			WHERE NOT done ORDER BY admitted_at,edition LIMIT 1 FOR UPDATE`).Scan(&edition, &cursor)
		if err == nil {
			if after != 0 || cursor > *through {
				return fmt.Errorf("rolling: invalid scoped bootstrap cursor")
			}
			processed, err = e.bootstrapEdition(ctx, tx, edition, cursor, *through, limit)
			return err
		}
		if err != pgx.ErrNoRows {
			return err
		}
		// Bound the key range even across long runs of merged identities.
		// Apply expands those keys to their survivor and removes stale state.
		rows, err := tx.Query(ctx, `SELECT edition,id FROM wc.character_identity WHERE id>$1 AND id<=$2 ORDER BY id LIMIT $3`, after, *through, limit)
		if err != nil {
			return err
		}
		items, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (feed.Item, error) {
			var ed string
			var id int64
			err := r.Scan(&ed, &id)
			return feed.Item{Kind: "rolling_identity", Edition: ed, Key: strconv.FormatInt(id, 10)}, err
		})
		if err != nil {
			return err
		}
		if len(items) > 0 {
			after, err = strconv.ParseInt(items[len(items)-1].Key, 10, 64)
			if err != nil {
				return err
			}
			var completed []string
			if err = tx.QueryRow(ctx, `SELECT ARRAY(SELECT edition FROM wc.rolling_edition_bootstrap
				WHERE done AND after_identity=$1)`, *through).Scan(&completed); err != nil {
				return err
			}
			pending := items[:0]
			for _, item := range items {
				if !slices.Contains(completed, item.Edition) {
					pending = append(pending, item)
				}
			}
			if len(pending) > 0 {
				if err = e.Apply(ctx, tx, pending); err != nil {
					return err
				}
			}
		}
		done = len(items) < limit
		_, err = tx.Exec(ctx, `UPDATE wc.rolling_bootstrap SET after_identity=$1,through_identity=$2,done=$3,completed_at=CASE WHEN $3 THEN now() END WHERE id`, after, *through, done)
		if err == nil && done {
			_, err = tx.Exec(ctx, `UPDATE wc.job SET enabled=false WHERE name='rolling_bootstrap' AND enabled`)
		}
		if err == nil {
			processed = int64(len(items))
		}
		return err
	})
	if err != nil {
		return 0, err
	}
	return processed, nil
}

// Seek within one edition. Keep the bounded primary-key probe for installations
// where the concurrent edition index has not yet been validated.
func (e *Engine) bootstrapEdition(ctx context.Context, tx pgx.Tx, edition string, after, through int64, limit int) (int64, error) {
	var indexed bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT FROM pg_index
		WHERE indexrelid=to_regclass('wc.rolling_edition_seek') AND indrelid='wc.character_identity'::regclass
		AND indisvalid AND indisready AND indpred IS NULL AND indnkeyatts=2
		AND pg_get_indexdef(indexrelid,1,true)='edition' AND pg_get_indexdef(indexrelid,2,true)='id')`).Scan(&indexed); err != nil {
		return 0, err
	}
	end := through
	if !indexed {
		if err := tx.QueryRow(ctx, `SELECT least($2::bigint, (SELECT id FROM wc.character_identity
		WHERE id>$1 AND id<=$2 ORDER BY id LIMIT 1)+4095)`, after, through).Scan(&end); err != nil {
			return 0, err
		}
	}
	rows, err := tx.Query(ctx, `SELECT id FROM wc.character_identity
		WHERE id>$1 AND id<=$2 AND edition=$3 ORDER BY id LIMIT $4`, after, end, edition, limit)
	if err != nil {
		return 0, err
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[int64])
	if err != nil {
		return 0, err
	}
	if len(ids) == limit {
		end = ids[len(ids)-1]
	}
	items := make([]feed.Item, 0, len(ids))
	for _, id := range ids {
		items = append(items, feed.Item{Kind: "rolling_identity", Edition: edition, Key: strconv.FormatInt(id, 10)})
	}
	if len(items) > 0 {
		if err = e.Apply(ctx, tx, items); err != nil {
			return 0, err
		}
	}
	if _, err = tx.Exec(ctx, `UPDATE wc.rolling_bootstrap SET through_identity=$1 WHERE id AND through_identity IS NULL`, through); err != nil {
		return 0, err
	}
	if _, err = tx.Exec(ctx, `UPDATE wc.rolling_edition_bootstrap SET after_identity=$2,done=($2::bigint=$3) WHERE edition=$1`, edition, end, through); err != nil {
		return 0, err
	}
	if end == through {
		_, err = tx.Exec(ctx, `UPDATE wc.job SET enabled=false WHERE name='rolling_bootstrap'
			AND NOT EXISTS (SELECT FROM wc.rolling_edition_bootstrap WHERE NOT done)`)
	}
	return int64(len(items)), err
}
