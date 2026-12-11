package jobs

import (
	"context"
	"errors"
	"fmt"
	"github.com/jackc/pgx/v5/pgxpool"
	"time"
	"wowcensus.io/go-site/internal/ingest"
	"wowcensus.io/go-site/internal/worker/sched"
)

func (s Schedule) transportJobs() []sched.Job {
	assert := func(ctx context.Context, p *pgxpool.Pool) error {
		_, e := p.Exec(ctx, `SELECT marketlens_import.ingest_assert_single_writer()`)
		return e
	}
	manualCursor := ""
	return []sched.Job{
		{Name: "refresh_ingest_cache", Heavy: true, Run: func(ctx context.Context, p *pgxpool.Pool) (int64, error) {
			if e := assert(ctx, p); e != nil {
				return 0, e
			}
			if s.Cache == nil {
				return 0, fmt.Errorf("cache origin is not configured")
			}
			c, e := s.Cache()
			if e != nil {
				return 0, e
			}
			return c.Run(ctx, p)
		}},
		{Name: "manual_submissions", Heavy: true, Run: func(ctx context.Context, p *pgxpool.Pool) (int64, error) {
			if e := assert(ctx, p); e != nil {
				return 0, e
			}
			if s.ManualSpool == nil {
				return 0, fmt.Errorf("manual receiver spool is not configured")
			}
			w := *s.Worker
			w.Pool = p
			w.Spool = s.ManualSpool
			ctx, cancel := context.WithTimeout(ctx, 45*time.Second)
			defer cancel()
			var n int64
			last := manualCursor
			stop := errors.New("manual budget reached")
			e := w.Spool.Walk(func(key string) error {
				if key <= manualCursor {
					return nil
				}
				if n >= int64(min(max(s.Limit, 1), 200)) {
					return stop
				}
				if e := ctx.Err(); e != nil {
					return e
				}
				last = key
				e := w.Process(ctx, key)
				n++
				if errors.Is(e, ingest.ErrYield) {
					return stop
				}
				if e != nil && w.Logf != nil && !errors.Is(e, ingest.ErrDeferred) && !errors.Is(e, ingest.ErrQuarantined) {
					w.Logf("manual submission %s retained: %v", key, e)
				}
				return nil
			})
			if errors.Is(e, stop) {
				manualCursor = last
				e = nil
			} else if e == nil {
				manualCursor = ""
			}
			return n, e
		}},
		{Name: "companion_pull", Heavy: true, Run: func(ctx context.Context, p *pgxpool.Pool) (int64, error) {
			ctx, cancel := context.WithTimeout(ctx, 5*time.Minute)
			defer cancel()
			if e := assert(ctx, p); e != nil {
				return 0, e
			}
			if s.Companion == nil {
				return 0, fmt.Errorf("companion API not configured")
			}
			c, e := s.Companion()
			if e != nil {
				return 0, e
			}
			limit := min(max(s.Limit, 1), 200)
			keys, e := c.PullAll(ctx, s.Worker.Spool, limit)
			return int64(len(keys)), e
		}},
		{Name: "companion_ack", Heavy: false, Run: func(ctx context.Context, p *pgxpool.Pool) (int64, error) {
			ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
			defer cancel()
			if e := assert(ctx, p); e != nil {
				return 0, e
			}
			if !s.RemoteAcknowledgements {
				return 0, fmt.Errorf("remote acknowledgements require WC_INGEST_REMOTE_ACK=true after cutover")
			}
			if s.Companion == nil {
				return 0, fmt.Errorf("companion API not configured")
			}
			c, e := s.Companion()
			if e != nil {
				return 0, e
			}
			return 0, c.DeliverAcknowledgements(ctx, p, min(max(s.Limit, 1), 200))
		}},
		{Name: "ingest_prune", Heavy: true, Run: func(ctx context.Context, p *pgxpool.Pool) (int64, error) {
			if e := assert(ctx, p); e != nil {
				return 0, e
			}
			before := time.Now().UTC().Add(-14 * 24 * time.Hour)
			rows, e := p.Query(ctx, `SELECT r.submission_key,r.content_sha256 FROM marketlens_import.ingest_receipts r WHERE r.imported_at<$1 AND r.spool_pruned_at IS NULL AND (r.source<>'companion' OR EXISTS(SELECT 1 FROM marketlens_import.ingest_acknowledgements a WHERE a.submission_key=r.submission_key AND a.sent_at IS NOT NULL)) ORDER BY r.imported_at,r.submission_key LIMIT 200`, before)
			if e != nil {
				return 0, e
			}
			type receipt struct{ key, hash string }
			batch := []receipt{}
			for rows.Next() {
				var r receipt
				if e = rows.Scan(&r.key, &r.hash); e != nil {
					rows.Close()
					return 0, e
				}
				batch = append(batch, r)
			}
			e = rows.Err()
			rows.Close()
			if e != nil {
				return 0, e
			}
			var count int64
			for _, r := range batch {
				ok, e := s.Worker.Spool.PruneDone(r.key, r.hash, before)
				if e != nil {
					return count, e
				}
				if ok {
					if _, e = p.Exec(ctx, `UPDATE marketlens_import.ingest_receipts SET spool_pruned_at=now() WHERE submission_key=$1 AND content_sha256=$2 AND spool_pruned_at IS NULL`, r.key, r.hash); e != nil {
						return count, e
					}
					count++
				}
			}
			return count, nil
		}},
	}
}
