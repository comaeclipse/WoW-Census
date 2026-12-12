// wcbind runs bounded identity maintenance independently of the live worker.
// A disabled history flag consumes only individual changed source keys.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log"
	"os"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"wowcensus.io/go-site/internal/ingest/disk"
	"wowcensus.io/go-site/internal/worker/binding"
	"wowcensus.io/go-site/internal/worker/sched"
)

func setting(key string, min int) (int, error) {
	v, err := strconv.Atoi(os.Getenv(key))
	if err != nil || v < min {
		return 0, fmt.Errorf("invalid or missing %s", key)
	}
	return v, nil
}

func run() error {
	history := flag.Bool("history", false, "allow bounded historical pages when collection bootstrap is finished")
	pages := flag.Int("pages", 8, "maximum commits")
	size := flag.Int("size", 32, "historical page size")
	flag.Parse()
	if *pages < 1 || *pages > 128 || *size < 1 || *size > 128 {
		return fmt.Errorf("page budget exceeded")
	}
	root, err := setting("WC_MIN_FREE_GIB", 12)
	if err != nil {
		return err
	}
	volume, err := setting("WC_VOLUME_MIN_FREE_GIB", 5)
	if err != nil {
		return err
	}
	slots, err := setting("WC_HEAVY_SLOTS", 1)
	if err != nil {
		return err
	}
	temp, err := setting("WC_TEMP_BUDGET_GIB", 1)
	if err != nil {
		return err
	}
	url := os.Getenv("WC_MAINT_URL")
	if url == "" {
		return fmt.Errorf("missing WC_MAINT_URL")
	}
	cfg, err := pgxpool.ParseConfig(url)
	if err != nil {
		return fmt.Errorf("invalid maintenance configuration")
	}
	cfg.MaxConns = 1
	cfg.MinConns = 0
	cfg.ConnConfig.RuntimeParams["application_name"] = "wcbind"
	ctx, cancel := context.WithTimeout(context.Background(), 35*time.Second)
	defer cancel()
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		return err
	}
	defer pool.Close()
	b := &sched.Budget{Pool: pool, Slots: slots, TempBudget: uint64(temp) << 30, Background: []string{"census_collections", "rolling_activity"}, ProbeEvery: time.Second}
	ctx = sched.WithBudget(ctx, b)
	started := time.Now()
	for i := 0; i < *pages && time.Since(started) < 25*time.Second; i++ {
		for path, minimum := range map[string]int{"WC_DATA_PATH": root, "WC_VOLUME_PATH": volume} {
			free, err := disk.Free(os.Getenv(path))
			if err != nil {
				return err
			}
			if free < uint64(minimum)<<30 {
				return fmt.Errorf("%w: disk guard %s", sched.ErrDeferred, path)
			}
		}
		r, err := binding.Step(ctx, pool, *size, *history)
		if err != nil {
			return err
		}
		if r.Source == "" {
			return nil
		}
		log.Printf("page=%d elapsed_ms=%d %+v", i+1, time.Since(started).Milliseconds(), r)
		time.Sleep(100 * time.Millisecond)
	}
	return nil
}
func main() {
	if err := run(); errors.Is(err, sched.ErrDeferred) {
		log.Printf("deferred: %v", err)
	} else if err != nil {
		log.Fatal(err)
	}
}
