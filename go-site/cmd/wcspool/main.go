// wcspool performs an explicit, bounded retained-archive compression pass.
// It does not import, acknowledge, delete source data or change retention policy.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"io"
	"log"
	"os"
	"path/filepath"
	"strings"
	"time"
	"wowcensus.io/go-site/internal/ingest/disk"
	"wowcensus.io/go-site/internal/ingest/staging"
)

func main() {
	if err := run(); err != nil {
		log.Fatal(err)
	}
}
func run() error {
	root := flag.String("spool", "", "existing durable spool")
	limit := flag.Int("limit", 100, "maximum completed files per pass")
	maxFile := flag.Int64("max-file-mib", 64, "skip larger archives to preserve the memory budget")
	production := flag.Bool("production", false, "explicitly target authoritative marketlens")
	flag.Parse()
	if *limit < 1 || *limit > 1000 || *maxFile < 1 || *maxFile > 64 {
		return fmt.Errorf("invalid compression budget")
	}
	if *root == "" {
		return fmt.Errorf("spool required")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()
	cfg, err := pgxpool.ParseConfig(os.Getenv("WC_INGEST_DATABASE_URL"))
	if err != nil {
		return err
	}
	if cfg.ConnConfig.Database == "marketlens" {
		if !*production {
			return fmt.Errorf("production flag required")
		}
	} else if !strings.HasPrefix(cfg.ConnConfig.Database, "wc_test_") && cfg.ConnConfig.Database != "wc_codex" {
		return fmt.Errorf("unsafe database target")
	}
	cfg.MaxConns = 1
	cfg.MinConns = 0
	cfg.ConnConfig.RuntimeParams["application_name"] = "wcspool"
	cfg.ConnConfig.RuntimeParams["statement_timeout"] = "5000"
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		return err
	}
	defer pool.Close()
	spool, err := staging.Open(*root)
	if err != nil {
		return err
	}
	dir, err := os.Open(filepath.Join(spool.Root, "done"))
	if err != nil {
		return err
	}
	defer dir.Close()
	var before, after int64
	count := 0
	for count < *limit {
		entries, readErr := dir.ReadDir(64)
		for _, entry := range entries {
			if err = ctx.Err(); err != nil {
				return err
			}
			if count >= *limit {
				break
			}
			name := entry.Name()
			if entry.IsDir() || len(name) != 69 || filepath.Ext(name) != ".json" {
				continue
			}
			info, err := entry.Info()
			if err != nil {
				return err
			}
			if info.Size() > *maxFile<<20 {
				continue
			}
			// Compression is a space-recovery procedure, not a normal import start.
			// Retain the existing 6 GiB hard floor plus room for one entire input.
			free, err := disk.Free(spool.Root)
			if err != nil {
				return err
			}
			if free < (6<<30)+uint64(info.Size()) {
				return fmt.Errorf("hard disk guard: insufficient compression headroom")
			}
			key := name[:64]
			var digest string
			err = pool.QueryRow(ctx, `SELECT content_sha256 FROM marketlens_import.ingest_receipts WHERE submission_key=$1 AND spool_pruned_at IS NULL`, key).Scan(&digest)
			if errors.Is(err, pgx.ErrNoRows) {
				continue
			}
			if err != nil {
				return err
			}
			old, new, err := spool.CompressDone(key, digest)
			if err != nil {
				return err
			}
			before += old
			after += new
			count++
			log.Printf("verified_retained_archive=%s source_bytes=%d compressed_bytes=%d", key, old, new)
		}
		if readErr == io.EOF {
			break
		}
		if readErr != nil {
			return readErr
		}
	}
	log.Printf("completed_files=%d source_bytes=%d retained_compressed_bytes=%d reclaimed_bytes=%d", count, before, after, before-after)
	return nil
}
