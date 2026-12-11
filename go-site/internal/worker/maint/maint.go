// Package maint is live's nightly retention and disk guard, as worker jobs
// (migration 1013). Retention runs one realm per transaction; the disk guard
// is a loop of its own, so a long job never delays it and the scheduler's
// disk guard never refuses it.
package maint

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"wowcensus.io/go-site/internal/worker/sched"
)

// KeepDays is how many days of auction scans and price history keep every row.
const KeepDays = 7

// Jobs returns the retention jobs (disabled until cutover; see 1013).
func Jobs() []sched.Job {
	return []sched.Job{
		{Name: "auction_retention", Run: auctionRetention},
		{Name: "data_retention", Run: dataRetention},
		{Name: "wc_reindex", Run: reindex},
	}
}

// minReindexBytes is the smallest index reindex considers.
var minReindexBytes int64 = 64 << 20

// reindex rebuilds, online, wc indexes at least minReindexBytes that are more than
// twice the size of their live entries (tuples x average key width, plus
// btree overhead). REINDEX CONCURRENTLY runs outside a transaction.
func reindex(ctx context.Context, pool *pgxpool.Pool) (int64, error) {
	rows, err := pool.Query(ctx, `
		SELECT format('%I.%I', n.nspname, ic.relname)
		  FROM pg_index i
		  JOIN pg_class ic ON ic.oid = i.indexrelid
		  JOIN pg_class tc ON tc.oid = i.indrelid
		  JOIN pg_namespace n ON n.oid = ic.relnamespace
		 WHERE n.nspname = 'wc' AND tc.relkind = 'r' AND tc.reltuples > 0
		   AND pg_relation_size(ic.oid) >= $1
		   AND pg_relation_size(ic.oid) > 2 * tc.reltuples * (16 + (
		         SELECT coalesce(sum(s.avg_width), 8) FROM pg_attribute a
		           JOIN pg_stats s ON s.schemaname = n.nspname AND s.tablename = tc.relname AND s.attname = a.attname
		          WHERE a.attrelid = tc.oid AND a.attnum = ANY (i.indkey))) / 0.9
		 ORDER BY pg_relation_size(ic.oid) DESC`, minReindexBytes)
	if err != nil {
		return 0, err
	}
	names, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return 0, err
	}
	for _, ix := range names {
		if _, err := pool.Exec(ctx, `REINDEX INDEX CONCURRENTLY `+ix); err != nil {
			return 0, fmt.Errorf("reindex %s: %w", ix, err)
		}
	}
	return int64(len(names)), nil
}

func auctionRetention(ctx context.Context, pool *pgxpool.Pool) (int64, error) {
	if !exists(ctx, pool, "marketlens_import.local_auction_snapshots") {
		return 0, nil
	}
	rows, err := pool.Query(ctx, `SELECT DISTINCT source_game, game FROM marketlens_import.local_auction_snapshots ORDER BY 1, 2`)
	if err != nil {
		return 0, err
	}
	type realm struct{ sg, game string }
	realms, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (realm, error) {
		var x realm
		return x, r.Scan(&x.sg, &x.game)
	})
	if err != nil {
		return 0, err
	}
	var total int64
	for _, r := range realms {
		var n int64
		if err := pool.QueryRow(ctx, `SELECT wc.auction_retention_step($1, $2, $3)`, r.sg, r.game, KeepDays).Scan(&n); err != nil {
			return total, fmt.Errorf("auction retention %s %s: %w", r.sg, r.game, err)
		}
		total += n
	}
	_, err = pool.Exec(ctx, `VACUUM (ANALYZE) marketlens_import.local_auction_snapshots`)
	return total, err
}

func dataRetention(ctx context.Context, pool *pgxpool.Pool) (int64, error) {
	var total int64
	if exists(ctx, pool, "marketlens_import.history") {
		rows, err := pool.Query(ctx, `SELECT DISTINCT game FROM marketlens_import.history ORDER BY 1`)
		if err != nil {
			return 0, err
		}
		games, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			return 0, err
		}
		for _, g := range games {
			var n int64
			if err := pool.QueryRow(ctx, `SELECT wc.history_retention_step($1, $2)`, g, KeepDays).Scan(&n); err != nil {
				return total, fmt.Errorf("history retention %s: %w", g, err)
			}
			total += n
		}
	}
	if exists(ctx, pool, "marketlens_import.character_observations") && exists(ctx, pool, "marketlens_import.character_pull_receipts") {
		for {
			var n int64
			if err := pool.QueryRow(ctx, `SELECT wc.observation_retention_step(50000)`).Scan(&n); err != nil {
				return total, err
			}
			total += n
			if n == 0 {
				break
			}
		}
	}
	for _, t := range []string{"history", "character_observations", "character_pull_receipts"} {
		if exists(ctx, pool, "marketlens_import."+t) {
			if _, err := pool.Exec(ctx, `VACUUM (ANALYZE) marketlens_import.`+t); err != nil {
				return total, err
			}
		}
	}
	return total, nil
}

func exists(ctx context.Context, pool *pgxpool.Pool, rel string) bool {
	var ok bool
	_ = pool.QueryRow(ctx, `SELECT to_regclass($1) IS NOT NULL`, rel).Scan(&ok)
	return ok
}

// DiskGuard is wowcensus-disk-guard: below Warn bytes free it logs the
// largest temp-file users; below Cancel it cancels the backend holding the
// most temp space when that is at least 1 GiB.
type DiskGuard struct {
	Pool    *pgxpool.Pool
	Path    string // filesystem holding the PostgreSQL data
	TempDir string // base/pgsql_tmp of the cluster
	Warn    uint64
	Cancel  uint64
	Free    func(string) (uint64, error)
	Logf    func(string, ...any)
}

var tmpName = regexp.MustCompile(`^pgsql_tmp(\d+)\.`)

// Check runs one guard pass. It returns the pid it cancelled, if any.
func (g *DiskGuard) Check(ctx context.Context) (int, error) {
	free, err := g.Free(g.Path)
	if err != nil || free >= g.Warn {
		return 0, err
	}
	use := map[int]int64{}
	entries, _ := os.ReadDir(g.TempDir)
	for _, e := range entries {
		m := tmpName.FindStringSubmatch(e.Name())
		if m == nil {
			continue
		}
		pid, _ := strconv.Atoi(m[1])
		if info, err := os.Stat(filepath.Join(g.TempDir, e.Name())); err == nil {
			use[pid] += info.Size()
		}
	}
	pids := make([]int, 0, len(use))
	for p := range use {
		pids = append(pids, p)
	}
	sort.Slice(pids, func(i, j int) bool { return use[pids[i]] > use[pids[j]] })
	top := ""
	for i, p := range pids {
		if i == 3 {
			break
		}
		top += fmt.Sprintf("%d %d MiB; ", p, use[p]>>20)
	}
	g.Logf("disk guard: %d MiB free; largest temp users (pid MiB): %s", free>>20, top)
	if free >= g.Cancel {
		return 0, nil
	}
	if len(pids) == 0 || use[pids[0]] < 1<<30 {
		g.Logf("disk guard: below %d MiB but no query holds 1 GiB of temp files; nothing cancelled", g.Cancel>>20)
		return 0, nil
	}
	var q string
	_ = g.Pool.QueryRow(ctx, `SELECT coalesce(usename, '') || ' ' || left(regexp_replace(query, '\s+', ' ', 'g'), 200)
		FROM pg_stat_activity WHERE pid = $1`, pids[0]).Scan(&q)
	var ok bool
	if err := g.Pool.QueryRow(ctx, `SELECT pg_cancel_backend($1)`, pids[0]).Scan(&ok); err != nil {
		return 0, err
	}
	g.Logf("disk guard: CANCELLED pid %d (%d MiB temp, cancel=%v): %s", pids[0], use[pids[0]]>>20, ok, q)
	return pids[0], nil
}

// Run checks every interval until ctx ends.
func (g *DiskGuard) Run(ctx context.Context, every time.Duration) {
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		if _, err := g.Check(ctx); err != nil && ctx.Err() == nil {
			g.Logf("disk guard: %v", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}
