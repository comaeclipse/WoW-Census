package companion

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"wowcensus.io/go-site/internal/ingest"
	"wowcensus.io/go-site/internal/ingest/staging"
)

// Prepared freezes realm recovery before source writes. All recovered rows then
// use the same bounded, checkpointed chunks as explicit-realm rows. The durable
// snapshot prevents changed realm evidence from moving chunk positions on retry.
func Prepared(pool *pgxpool.Pool) ingest.PreparePlan {
	return func(ctx context.Context, in staging.Submission) ([]ingest.Apply, error) {
		if in.Receipt != nil && (in.Receipt.ID != in.ID || in.Receipt.Edition != in.Edition || in.Receipt.SHA256 != staging.Hash(in.Payload)) {
			return nil, ingest.Permanent("source receipt does not match save")
		}
		// Source hashes are authoritative across receipt names. A completed
		// duplicate needs only its own atomic receipt/ack, not parsing or upserts.
		var imported bool
		if err := pool.QueryRow(ctx, `SELECT EXISTS(SELECT FROM marketlens_import.local_source_files WHERE sha256=$1)`, staging.Hash(in.Payload)).Scan(&imported); err != nil {
			return nil, err
		}
		if imported {
			return []ingest.Apply{func(context.Context, pgx.Tx) (int64, error) { return 0, nil }}, nil
		}
		buckets, err := Decode(in.Payload, in.Edition)
		if err != nil {
			return nil, &ingest.PermanentError{Cause: err}
		}
		blank := false
		for _, b := range buckets {
			blank = blank || b.Blank
		}
		if !blank {
			return prepareBuckets(ctx, in, buckets)
		}
		var digest string
		var payload []byte
		err = pool.QueryRow(ctx, `SELECT content_sha256,buckets FROM marketlens_import.ingest_prepared_plan WHERE submission_key=$1`, in.Key()).Scan(&digest, &payload)
		if errors.Is(err, pgx.ErrNoRows) {
			readCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
			defer cancel()
			var resolved []Bucket
			err = pgx.BeginTxFunc(readCtx, pool, pgx.TxOptions{AccessMode: pgx.ReadOnly, IsoLevel: pgx.RepeatableRead}, func(tx pgx.Tx) error {
				for i := range buckets {
					if !buckets[i].Blank {
						resolved = append(resolved, buckets[i])
						continue
					}
					parts, _, err := recoverForever(readCtx, tx, &buckets[i])
					if err != nil {
						return err
					}
					resolved = append(resolved, parts...)
				}
				return nil
			})
			if err != nil {
				return nil, err
			}
			payload, err = json.Marshal(resolved)
			if err != nil {
				return nil, err
			}
			_, err = pool.Exec(ctx, `INSERT INTO marketlens_import.ingest_prepared_plan(submission_key,content_sha256,buckets) VALUES($1,$2,$3) ON CONFLICT DO NOTHING`, in.Key(), in.Digest(), payload)
			if err != nil {
				return nil, err
			}
			// Concurrent preparers use whichever complete snapshot committed first.
			err = pool.QueryRow(ctx, `SELECT content_sha256,buckets FROM marketlens_import.ingest_prepared_plan WHERE submission_key=$1`, in.Key()).Scan(&digest, &payload)
		}
		if err != nil {
			return nil, err
		}
		if digest != in.Digest() {
			return nil, staging.ErrConflict
		}
		// Decode into fresh maps: merging a recovered subset into the original
		// bucket would retain characters from deliberately unplaced sessions.
		buckets = nil
		decoder := json.NewDecoder(bytes.NewReader(payload))
		decoder.UseNumber()
		if err = decoder.Decode(&buckets); err != nil {
			return nil, err
		}
		for i := range buckets {
			b := &buckets[i]
			b.Identity = restoreTable(b.Identity)
			b.Characters = restoreTable(b.Characters)
			b.Population = restoreTable(b.Population)
			b.Raw = restoreTable(b.Raw)
		}
		return prepareBuckets(ctx, in, buckets)
	}
}

// JSON's nested maps must regain the parser's table type before source adapters
// read them. Integer values retain their full precision through the snapshot.
func restoreTable(v map[string]any) table {
	out := table{}
	for k, x := range v {
		switch m := x.(type) {
		case map[string]any:
			out[k] = restoreTable(m)
		case table:
			out[k] = restoreTable(m)
		case json.Number:
			if value, err := m.Int64(); err == nil {
				out[k] = value
			} else {
				value, _ := m.Float64()
				out[k] = value
			}
		default:
			out[k] = x
		}
	}
	return out
}
