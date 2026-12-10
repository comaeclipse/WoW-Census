package ingest

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"wowcensus.io/go-site/internal/ingest/disk"
)

const MinFreeBytes = 6 << 30

func CheckDisk(path string) error {
	free, err := disk.Free(path)
	if err != nil {
		return err
	}
	if free < MinFreeBytes {
		return fmt.Errorf("disk guard: available bytes below 6 GiB")
	}
	return nil
}

// Backpressure examines at most limit+1 pending entries, and checks the indexed
// oldest entry per enabled consumer. It never counts an authoritative table.
func Backpressure(ctx context.Context, pool *pgxpool.Pool) error {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	var blocked bool
	err := pool.QueryRow(ctx, `SELECT
	 (SELECT count(*)>100000 FROM (SELECT 1 FROM wc.feed_pending LIMIT 100001) p)
	 OR EXISTS(SELECT 1 FROM wc.feed_consumer c WHERE c.enabled AND
	   (SELECT p.changed_at FROM wc.feed_pending p WHERE p.consumer=c.name ORDER BY p.changed_at LIMIT 1)<now()-interval '5 minutes')`).Scan(&blocked)
	if err != nil {
		return err
	}
	if blocked {
		return fmt.Errorf("feed backpressure: pending count or age threshold exceeded")
	}
	return nil
}
