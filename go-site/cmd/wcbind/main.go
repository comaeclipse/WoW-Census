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
	history := flag.Bool("history", false, "allow enabled recent scopes outside active collection editions")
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
	batch := *size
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
		t0 := time.Now()
		r, err := binding.Step(ctx, pool, batch, *history)
		elapsed := time.Since(t0)
		if err != nil {
			return err
		}
		if r.Source == "" {
			return nil
		}
		log.Printf("page=%d size=%d db_ms=%d elapsed_ms=%d %+v", i+1, batch, elapsed.Milliseconds(), time.Since(started).Milliseconds(), r)
		delay := 100 * time.Millisecond
		if r.Lane != "change" || r.Source == "forever_armory_profiles" {
			batch, delay = pace(batch, elapsed)
		}
		time.Sleep(delay)
	}
	return nil
}

// Keep page latency well below the transaction cap. Slow pages give
// foreground work extra time before the next budget and disk probes.
func pace(size int, elapsed time.Duration) (int, time.Duration) {
	if elapsed > 500*time.Millisecond {
		return max(1, size/2), min(2*time.Second, elapsed*2)
	}
	if elapsed < 180*time.Millisecond {
		size = min(128, size*2)
	}
	return size, max(100*time.Millisecond, elapsed)
}
func main() {
	if err := run(); errors.Is(err, sched.ErrDeferred) {
		log.Printf("deferred: %v", err)
	} else if err != nil {
		log.Fatal(err)
	}
}
