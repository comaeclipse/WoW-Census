// Package ingest runs asynchronous, idempotent authoritative imports. HTTP
// acceptance is deliberately isolated in staging and never opens a database.
package ingest

import (
	"context"
	"errors"
	"fmt"
	"os"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"wowcensus.io/go-site/internal/ingest/staging"
)

var (
	ErrBusy         = errors.New("submission is being imported")
	ErrDeferred     = errors.New("submission is in retry backoff")
	ErrQuarantined  = errors.New("submission requires source repair")
	ErrYield        = errors.New("submission checkpointed for next job slice")
	ErrUnsupported  = errors.New("submission adapter is not supported yet")
	ErrBackpressure = errors.New("ingestion paused by resource guard")
)

// Apply must perform only bounded database work and emit every authoritative
// change through feed.Emit in tx. Parsing/network calls belong in Prepare.
type Apply func(context.Context, pgx.Tx) (int64, error)
type Prepare func(context.Context, staging.Submission) (Apply, error)
type PreparePlan func(context.Context, staging.Submission) ([]Apply, error)

type Worker struct {
	Pool     *pgxpool.Pool
	Spool    *staging.Spool
	Adapters map[string]Prepare
	Plans    map[string]PreparePlan
	Guard    func(context.Context) error
	Logf     func(string, ...any)
}

// Process has a hard four-second transaction budget. The receipt, authoritative
// changes, feed events and acknowledgement outbox row commit atomically. A
// worker crash before commit rolls everything back; after commit it replays as
// a no-op, even if Finish never ran. An identity resolution failure follows this same
// rollback path; there is no fallback identity or premature acknowledgement.
func (w *Worker) Process(ctx context.Context, key string) (err error) {
	if w.Guard != nil {
		if err = w.Guard(ctx); err != nil {
			return fmt.Errorf("%w: %v", ErrBackpressure, err)
		}
	}
	defer func() {
		if err != nil && ctx.Err() == nil && !errors.Is(err, ErrYield) && !errors.Is(err, ErrBusy) && !errors.Is(err, ErrDeferred) && !errors.Is(err, ErrQuarantined) && !errors.Is(err, ErrBackpressure) && !errors.Is(err, context.Canceled) {
			w.recordFailure(key, err)
		}
	}()
	var deferred, quarantined bool
	err = w.Pool.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM marketlens_import.ingest_retry WHERE submission_key=$1 AND not_before>now()), EXISTS(SELECT 1 FROM marketlens_import.ingest_retry WHERE submission_key=$1 AND quarantined_at IS NOT NULL)`, key).Scan(&deferred, &quarantined)
	if err != nil {
		return err
	}
	if quarantined {
		return ErrQuarantined
	}
	if deferred {
		return ErrDeferred
	}
	in, err := w.Spool.Read(key)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	} // Another worker finished it.
	if err != nil {
		return err
	}
	var prior string
	err = w.Pool.QueryRow(ctx, `SELECT content_sha256 FROM marketlens_import.ingest_receipts WHERE submission_key=$1`, key).Scan(&prior)
	if err == nil {
		if prior != in.Digest() {
			return staging.ErrConflict
		}
		return w.Spool.Finish(key)
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return err
	}
	if prepare, ok := w.Plans[in.Kind]; ok {
		plan, err := prepare(ctx, in)
		if err != nil {
			return err
		}
		if err = w.processPlan(ctx, key, in, plan); err != nil {
			return err
		}
		return w.Spool.Finish(key)
	}
	// Prepare is outside the write transaction, and must not acknowledge input.
	prepare, ok := w.Adapters[in.Kind]
	if !ok {
		return fmt.Errorf("%w: %s", ErrUnsupported, in.Kind)
	}
	apply, err := prepare(ctx, in)
	if err != nil {
		return err
	}
	txctx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	applyTransaction := func(tx pgx.Tx) error {
		if _, err := tx.Exec(txctx, `SET LOCAL statement_timeout='3500ms'; SET LOCAL lock_timeout='1s'`); err != nil {
			return err
		}
		var locked bool
		if err := tx.QueryRow(txctx, `SELECT pg_try_advisory_xact_lock(hashtextextended($1, 0))`, "wcingest:"+key).Scan(&locked); err != nil {
			return err
		}
		if !locked {
			return ErrBusy
		}
		var prior string
		err := tx.QueryRow(txctx, `SELECT content_sha256 FROM marketlens_import.ingest_receipts WHERE submission_key=$1`, key).Scan(&prior)
		if err == nil {
			if prior != in.Digest() {
				return staging.ErrConflict
			}
			_, err = tx.Exec(txctx, `DELETE FROM marketlens_import.ingest_retry WHERE submission_key=$1`, key)
			return err
		}
		if !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		changed, err := apply(txctx, tx)
		if err != nil {
			return err
		}
		_, err = tx.Exec(txctx, `INSERT INTO marketlens_import.ingest_receipts
		 (submission_key,source,source_receipt_id,source_game,adapter,content_sha256,rows_changed)
		 VALUES($1,$2,$3,$4,$5,$6,$7)`, key, in.Source, in.ID, in.Edition, in.Kind, in.Digest(), changed)
		if err != nil {
			return err
		}
		if _, err = tx.Exec(txctx, `INSERT INTO marketlens_import.ingest_acknowledgements(submission_key,source,source_receipt_id) VALUES($1,$2,$3)`, key, in.Source, in.ID); err != nil {
			return err
		}
		_, err = tx.Exec(txctx, `DELETE FROM marketlens_import.ingest_retry WHERE submission_key=$1`, key)
		return err
	}
	for attempt := 0; attempt < 2; attempt++ {
		err = pgx.BeginFunc(txctx, w.Pool, applyTransaction)
		var postgresError *pgconn.PgError
		if !errors.As(err, &postgresError) || (postgresError.Code != "40P01" && postgresError.Code != "40001") {
			break
		}
		// The transaction rolled back completely. Retry once inside the same
		// overall budget; repeated failures retain the bounded source batch.
	}
	if err != nil {
		return err
	}
	return w.Spool.Finish(key)
}

func (w *Worker) recordFailure(key string, cause error) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	message := cause.Error()
	if len(message) > 1000 {
		message = message[:1000]
	}
	var permanent *PermanentError
	park := errors.As(cause, &permanent) || errors.Is(cause, staging.ErrConflict) || errors.Is(cause, ErrUnsupported)
	var attempts int
	err := pgx.BeginFunc(ctx, w.Pool, func(tx pgx.Tx) error {
		err := tx.QueryRow(ctx, `INSERT INTO marketlens_import.ingest_retry(submission_key,last_error,not_before,quarantined_at)
	 VALUES($1,$2,now()+interval '2 seconds',CASE WHEN $3 THEN now() END) ON CONFLICT(submission_key) DO UPDATE SET
	 attempts=ingest_retry.attempts+1,last_error=excluded.last_error,updated_at=now(),
	 quarantined_at=coalesce(ingest_retry.quarantined_at,excluded.quarantined_at),
	 not_before=now()+make_interval(secs=>LEAST(3600,power(2,LEAST(ingest_retry.attempts+1,12)))::integer)
	 RETURNING attempts`, key, message, park).Scan(&attempts)
		if err == nil && (park || attempts >= 5) {
			_, err = tx.Exec(ctx, `INSERT INTO marketlens_import.ingest_alert(submission_key,reason) VALUES($1,$2) ON CONFLICT DO NOTHING`, key, message)
		}
		return err
	})
	if err == nil && (park || attempts >= 5) && w.Logf != nil {
		w.Logf("ALERT ingestion submission=%s attempts=%d quarantined=%t: %s", key, attempts, park, message)
	}
	if err != nil && w.Logf != nil {
		w.Logf("record import failure %s: %v", key, err)
	}
}

// Run continuously scans pending files in bounded directory chunks. Individual
// failures back off durably and never prevent unrelated files from progressing.
func (w *Worker) Run(ctx context.Context) error {
	for {
		err := w.Spool.Walk(func(key string) error {
			if err := ctx.Err(); err != nil {
				return err
			}
			err := w.Process(ctx, key)
			if errors.Is(err, ErrBackpressure) {
				return err
			}
			if err != nil && !errors.Is(err, ErrBusy) && !errors.Is(err, ErrDeferred) && !errors.Is(err, ErrQuarantined) && w.Logf != nil {
				w.Logf("import %s retained: %v", key, err)
			}
			return ctx.Err()
		})
		if err != nil && !errors.Is(err, ErrBackpressure) {
			return err
		}
		if errors.Is(err, ErrBackpressure) && w.Logf != nil {
			w.Logf("%v", err)
		}
		timer := time.NewTimer(time.Second)
		select {
		case <-ctx.Done():
			timer.Stop()
			return ctx.Err()
		case <-timer.C:
		}
	}
}
