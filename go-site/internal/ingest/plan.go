package ingest

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"wowcensus.io/go-site/internal/ingest/staging"
)

// Each chunk receipt commits with its own source rows and feed events. The
// file receipt/outbox is written only in the last chunk's transaction. A crash
// midway preserves completed chunks and resumes without replaying their deltas.
func (w *Worker) processPlan(ctx context.Context, key string, in staging.Submission, plan []Apply) error {
	if len(plan) == 0 {
		return fmt.Errorf("empty import plan")
	}
	// The staged envelope is immutable for this attempt. Its digest includes
	// the entire payload. Recompute once on each resume and compare every
	// checkpoint, without serializing the file inside each transaction.
	expected := in.Digest()
	for index, apply := range plan {
		if deadline, ok := ctx.Deadline(); ok && time.Until(deadline) < 4*time.Second {
			return ErrYield
		}
		if w.Guard != nil {
			if err := w.Guard(ctx); err != nil {
				return fmt.Errorf("%w: %v", ErrBackpressure, err)
			}
		}
		txctx, cancel := context.WithTimeout(ctx, 4*time.Second)
		finished := false
		transaction := func(tx pgx.Tx) error {
			if _, err := tx.Exec(txctx, `SET LOCAL statement_timeout='3500ms';SET LOCAL lock_timeout='1s'`); err != nil {
				return err
			}
			var locked bool
			if err := tx.QueryRow(txctx, `SELECT pg_try_advisory_xact_lock(hashtextextended($1,0))`, "wcingest:"+key).Scan(&locked); err != nil {
				return err
			}
			if !locked {
				return ErrBusy
			}
			var digest string
			err := tx.QueryRow(txctx, `SELECT content_sha256 FROM marketlens_import.ingest_receipts WHERE submission_key=$1`, key).Scan(&digest)
			if err == nil {
				if digest != expected {
					return staging.ErrConflict
				}
				finished = true
				return nil
			}
			if !errors.Is(err, pgx.ErrNoRows) {
				return err
			}
			err = tx.QueryRow(txctx, `SELECT content_sha256 FROM marketlens_import.ingest_chunks WHERE submission_key=$1 AND chunk_index=$2 AND plan_version=2`, key, index).Scan(&digest)
			if err == nil {
				if digest != expected {
					return staging.ErrConflict
				}
				return nil
			}
			if !errors.Is(err, pgx.ErrNoRows) {
				return err
			}
			changed, err := apply(txctx, tx)
			if err != nil {
				return err
			}
			if _, err = tx.Exec(txctx, `INSERT INTO marketlens_import.ingest_chunks(submission_key,chunk_index,content_sha256,rows_changed,committed_at,plan_version) VALUES($1,$2,$3,$4,now(),2)`, key, index, expected, changed); err != nil {
				return err
			}
			if index == len(plan)-1 {
				_, err = tx.Exec(txctx, `INSERT INTO marketlens_import.ingest_receipts(submission_key,source,source_receipt_id,source_game,adapter,content_sha256,rows_changed)
				 SELECT $1,$2,$3,$4,$5,$6,sum(rows_changed) FROM marketlens_import.ingest_chunks WHERE submission_key=$1`, key, in.Source, in.ID, in.Edition, in.Kind, expected)
				if err != nil {
					return err
				}
				if _, err = tx.Exec(txctx, `INSERT INTO marketlens_import.ingest_acknowledgements(submission_key,source,source_receipt_id) VALUES($1,$2,$3)`, key, in.Source, in.ID); err != nil {
					return err
				}
				_, err = tx.Exec(txctx, `DELETE FROM marketlens_import.ingest_retry WHERE submission_key=$1`, key)
				if err != nil {
					return err
				}
				_, err = tx.Exec(txctx, `DELETE FROM marketlens_import.ingest_prepared_plan WHERE submission_key=$1`, key)
				return err
			}
			return nil
		}
		var err error
		for range 2 {
			err = pgx.BeginFunc(txctx, w.Pool, transaction)
			var p *pgconn.PgError
			if !errors.As(err, &p) || (p.Code != "40P01" && p.Code != "40001") {
				break
			}
		}
		cancel()
		if err != nil {
			return err
		}
		if finished {
			return nil
		}
	}
	return nil
}
