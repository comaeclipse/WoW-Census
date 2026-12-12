// wcworker runs the incremental census work.
//
//	wcworker run       run the scheduler: feed consumers plus the census, serving and maintenance jobs (until SIGTERM)
//	wcworker migrate   apply pending db/migrations (shared wc schema, feed, scheduler)
//	wcworker install   create the counter tables, their index and the census_cnt_* functions
//	wcworker sql       print what install runs (to install with psql)
//	wcworker seed      install, then build the counters from census_characters
//	wcworker compare   rebuild the four rollups from the counters and from a full recount, and compare them
//	wcworker selftest  change a random sample of census characters, apply only the delta, compare, roll back
//
// DATABASE_URL names the database; WC_SCHEMA (default marketlens_import) its schema.
// run also reads WC_MAINT_URL (wc_maint, optional), WC_AREAS (default census,serving,maintenance),
// WC_DATA_PATH (PostgreSQL data volume, default /var/lib/postgresql) and WC_MIN_FREE_GIB (default 12).
// Server budget (ARCHITECTURE.md §6): WC_POOL_MAX (default 4), WC_MAINT_POOL_MAX (default 3),
// WC_HEAVY_SLOTS (heavy jobs server-wide, default 2), WC_TEMP_BUDGET_GIB (aggregate temp files
// before heavy work defers, default 4).
package main

import (
	"context"
	"fmt"
	"log"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"wowcensus.io/go-site/db"
	"wowcensus.io/go-site/internal/ingest/disk"
	"wowcensus.io/go-site/internal/telemetry"
	"wowcensus.io/go-site/internal/worker/census"
	"wowcensus.io/go-site/internal/worker/dungeon"
	"wowcensus.io/go-site/internal/worker/legacy"
	"wowcensus.io/go-site/internal/worker/maint"
	"wowcensus.io/go-site/internal/worker/sched"
	"wowcensus.io/go-site/internal/worker/serve"
)

// run is the long-running worker. Pools stay within the §6 budget: worker
// 4 connections, maintenance 3, plus up to WC_HEAVY_SLOTS+1 budget lock
// connections on the worker role.
func run(ctx context.Context) error {
	pool, err := openPool(ctx, os.Getenv("DATABASE_URL"), int32(envInt("WC_POOL_MAX", 4)))
	if err != nil {
		return err
	}
	defer pool.Close()
	maintPool := pool
	if u := os.Getenv("WC_MAINT_URL"); u != "" {
		if maintPool, err = openPool(ctx, u, int32(envInt("WC_MAINT_POOL_MAX", 3))); err != nil {
			return err
		}
		defer maintPool.Close()
	}
	dataPath := envOr("WC_DATA_PATH", "/var/lib/postgresql")
	if err := telemetry.Start(ctx, func() any {
		return map[string]any{"worker": telemetry.Pool(pool), "maintenance": telemetry.Pool(maintPool)}
	}); err != nil {
		return err
	}
	minGiB, _ := strconv.Atoi(envOr("WC_MIN_FREE_GIB", "12"))
	// WC_VOLUME_PATH: attached tablespace volume, guarded on its own
	// (WC_VOLUME_MIN_FREE_GIB, default 5) and sampled in health_sample.
	volumePath := os.Getenv("WC_VOLUME_PATH")
	volumeGiB, _ := strconv.Atoi(envOr("WC_VOLUME_MIN_FREE_GIB", "5"))
	var volumes []sched.Volume
	if volumePath != "" {
		volumes = []sched.Volume{{Path: volumePath, MinFree: uint64(volumeGiB) << 30}}
	}

	consumers := []sched.Consumer{{Name: census.Consumer, Batch: 100, Apply: census.Apply},
		{Name: census.CollectionConsumer, Batch: 1, Apply: census.Apply, Background: true},
		{Name: census.ArmoryConsumer, Batch: 1000, Apply: census.ApplyArmory}}
	consumers = append(consumers, serve.Consumers(pool)...)
	consumers = append(consumers, dungeon.Consumers()...)
	// The legacy bridge only has work where the legacy feed triggers are installed (staging).
	var bridged bool
	if err := pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM pg_trigger WHERE tgname = 'wc_feed_ins'
		AND tgrelid = to_regclass('marketlens_import.characters'))`).Scan(&bridged); err != nil {
		return err
	}
	if bridged {
		consumers = append(consumers, sched.Consumer{Name: legacy.Consumer, Batch: 2000, Apply: legacy.Apply})
	}
	health := sched.HealthSampleVolume(dataPath, volumePath, nil)
	health.Pool = maintPool
	retention := sched.JobRunRetention()
	retention.Pool = maintPool
	jobs := append([]sched.Job{health, retention}, census.Jobs()...)
	for _, j := range maint.Jobs() {
		j.Pool = maintPool
		jobs = append(jobs, j)
	}
	for _, j := range serve.Jobs() {
		j.Pool = maintPool
		jobs = append(jobs, j)
	}
	budget := sched.BudgetFromEnv(pool, []string{census.CollectionConsumer}, log.Printf)
	s := &sched.Scheduler{
		Budget:    budget,
		Pool:      pool,
		Areas:     strings.Split(envOr("WC_AREAS", "census,serving,maintenance"), ","),
		Jobs:      jobs,
		Consumers: consumers,
		DiskPath:  dataPath,
		MinFree:   uint64(minGiB) << 30,
		Volumes:   volumes,
		Logf:      log.Printf,
	}
	names := make([]string, len(consumers))
	for i, c := range consumers {
		names[i] = c.Name
	}
	log.Printf("wcworker: areas %v, consumers %v, disk guard %d GiB on %s, budget %d heavy slots, temp %d GiB, pools %d/%d",
		s.Areas, names, minGiB, dataPath, budget.Slots, budget.TempBudget>>30, pool.Config().MaxConns, maintPool.Config().MaxConns)
	if tmp := os.Getenv("WC_PG_TEMP_DIR"); tmp != "" {
		warn, _ := strconv.Atoi(envOr("WC_GUARD_WARN_GIB", "5"))
		cancel, _ := strconv.Atoi(envOr("WC_GUARD_CANCEL_GIB", "2"))
		g := &maint.DiskGuard{Pool: maintPool, Path: dataPath, TempDir: tmp, Warn: uint64(warn) << 30,
			Cancel: uint64(cancel) << 30, Free: disk.Free, Logf: log.Printf}
		go g.Run(ctx, time.Minute)
	}
	return s.Run(ctx)
}

func openPool(ctx context.Context, url string, max int32) (*pgxpool.Pool, error) {
	cfg, err := pgxpool.ParseConfig(url)
	if err != nil {
		return nil, err
	}
	cfg.MaxConns = max
	cfg.MinConns = 0
	cfg.MaxConnIdleTime = 5 * time.Minute
	cfg.ConnConfig.RuntimeParams["application_name"] = "wcworker"
	return pgxpool.NewWithConfig(ctx, cfg)
}

func envInt(k string, d int) int {
	if n, err := strconv.Atoi(os.Getenv(k)); err == nil && n > 0 {
		return n
	}
	return d
}

func envOr(k, d string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return d
}

func main() {
	if len(os.Args) < 2 {
		log.Fatal("usage: wcworker run|migrate|install|sql|seed|compare|selftest [sample]")
	}
	if os.Args[1] == "run" {
		ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
		defer stop()
		if err := run(ctx); err != nil && ctx.Err() == nil {
			log.Fatal(err)
		}
		return
	}
	if os.Args[1] == "sql" {
		for _, q := range census.InstallStmts() {
			fmt.Println(q + ";")
		}
		return
	}
	ctx := context.Background()
	conn, err := pgx.Connect(ctx, os.Getenv("DATABASE_URL"))
	if err != nil {
		log.Fatal(err)
	}
	defer conn.Close(ctx)
	schema := os.Getenv("WC_SCHEMA")
	if schema == "" {
		schema = "marketlens_import"
	}
	if _, err := conn.Exec(ctx, "SET search_path = "+pgx.Identifier{schema}.Sanitize()); err != nil {
		log.Fatal(err)
	}
	logf := func(f string, a ...any) { fmt.Printf(f+"\n", a...) }
	// seed rebuilds every counter (a bootstrap); compare and selftest recount.
	// They wait for the server-wide budget like any scheduled heavy job
	// (WC_HOLD_WAIT, default 30m).
	switch os.Args[1] {
	case "seed", "compare", "selftest":
		release, err := admitOneOff(ctx, os.Args[1] == "seed", logf)
		if err != nil {
			log.Fatal(err)
		}
		defer release()
	}
	start := time.Now()
	switch os.Args[1] {
	case "migrate":
		err = db.Migrate(ctx, conn, logf)
	case "install":
		err = pgx.BeginFunc(ctx, conn, func(tx pgx.Tx) error { return census.Install(ctx, tx) })
	case "seed":
		err = pgx.BeginFunc(ctx, conn, func(tx pgx.Tx) error {
			if err := census.Install(ctx, tx); err != nil {
				return err
			}
			return census.Seed(ctx, tx)
		})
	case "compare":
		err = pgx.BeginFunc(ctx, conn, func(tx pgx.Tx) error {
			ok, err := census.Compare(ctx, tx, "census_latest", logf)
			if err == nil && !ok {
				err = fmt.Errorf("counters differ from a full recount")
			}
			return err
		})
	case "selftest":
		n := 20000
		if len(os.Args) > 2 {
			n, _ = strconv.Atoi(os.Args[2])
		}
		err = selftest(ctx, conn, n, logf)
	default:
		err = fmt.Errorf("unknown command %q", os.Args[1])
	}
	if err != nil {
		log.Fatal(err)
	}
	logf("%s done in %.1fs", os.Args[1], time.Since(start).Seconds())
}

// admitOneOff takes a heavy slot (and, for a bootstrap, the bootstrap lock)
// for a one-off command, waiting up to WC_HOLD_WAIT.
func admitOneOff(ctx context.Context, bootstrap bool, logf func(string, ...any)) (func(), error) {
	wait, err := time.ParseDuration(envOr("WC_HOLD_WAIT", "30m"))
	if err != nil {
		return nil, fmt.Errorf("WC_HOLD_WAIT: %w", err)
	}
	cfg, err := pgxpool.ParseConfig(envOr("WC_MAINT_URL", os.Getenv("DATABASE_URL")))
	if err != nil {
		return nil, err
	}
	cfg.MaxConns = 1
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		return nil, err
	}
	b := sched.BudgetFromEnv(pool, []string{census.CollectionConsumer}, logf)
	l, err := b.Wait(ctx, bootstrap, wait, 0)
	if err != nil {
		pool.Close()
		return nil, err
	}
	pool.Close()
	logf("admitted by the server budget (bootstrap=%v)", bootstrap)
	return l.Release, nil
}

// selftest changes n random census characters the way incremental passes do (rows deleted and
// reinserted with new values), applies only their old and new rows to the counters, compares every
// rollup with a full recount, and rolls everything back.
func selftest(ctx context.Context, conn *pgx.Conn, n int, logf func(string, ...any)) error {
	tx, err := conn.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	steps := []string{
		fmt.Sprintf(`CREATE TEMP TABLE st_keys ON COMMIT DROP AS SELECT * FROM (SELECT DISTINCT game, source_game, character_key
		  FROM census_characters TABLESAMPLE SYSTEM (1)) k ORDER BY random() LIMIT %d`, n),
		`CREATE TEMP TABLE st_old ON COMMIT DROP AS SELECT c.* FROM census_characters c
		  JOIN st_keys k USING (game, source_game, character_key)`,
		// What a pass sees: some characters gone, the rest with new guilds, zones, levels, races and
		// last-seen times (some moved across window edges), some demoted to rn = 2.
		`DELETE FROM census_characters c USING st_keys k WHERE (c.game, c.source_game, c.character_key) = (k.game, k.source_game, k.character_key)`,
		`INSERT INTO census_characters SELECT game, source_game, character_key, full_name, name, realm,
		    CASE WHEN random() < 0.3 THEN 'Guild ' || (random() * 50)::int WHEN random() < 0.1 THEN '' ELSE guild END,
		    CASE WHEN random() < 0.2 THEN NULL WHEN random() < 0.3 THEN level + 1 ELSE level END,
		    CASE WHEN random() < 0.05 THEN NULL WHEN random() < 0.1 THEN 'Human' ELSE race END,
		    class, CASE WHEN random() < 0.1 THEN 'WARRIOR' ELSE class_file END,
		    CASE WHEN random() < 0.2 THEN 'Zone ' || (random() * 9)::int WHEN random() < 0.1 THEN ' ' ELSE zone END,
		    first_seen,
		    CASE WHEN random() < 0.5 THEN last_seen - (random() * 40 * 86400)::bigint
		         WHEN random() < 0.5 THEN COALESCE((SELECT l.latest FROM census_latest l WHERE l.game = s.cgame), last_seen) - (random() * 2 * 86400)::bigint
		         ELSE last_seen END,
		    seen_count, cgame, CASE WHEN random() < 0.05 THEN 2 ELSE rn END
		  FROM st_old s WHERE random() < 0.9`,
		`CREATE TEMP TABLE st_new ON COMMIT DROP AS SELECT c.* FROM census_characters c
		  JOIN st_keys k USING (game, source_game, character_key)`,
	}
	for _, q := range steps {
		if _, err := tx.Exec(ctx, q); err != nil {
			return fmt.Errorf("%w\n%s", err, q)
		}
	}
	var nOld, nNew int64
	if err := tx.QueryRow(ctx, `SELECT (SELECT count(*) FROM st_old), (SELECT count(*) FROM st_new)`).Scan(&nOld, &nNew); err != nil {
		return err
	}
	census.Trace = logf
	t := time.Now()
	if err := census.ApplyDelta(ctx, tx, "st_old", "st_new"); err != nil {
		return err
	}
	logf("changed %d rows (%d after): delta applied in %.2fs", nOld, nNew, time.Since(t).Seconds())
	ok, err := census.Compare(ctx, tx, "census_latest", logf)
	if err != nil {
		return err
	}
	if !ok {
		for _, r := range census.Rollups("census_latest") {
			logf("%s differences:", r.Name)
			if err := census.Diff(ctx, tx, "census_latest", r.Name, 5, logf); err != nil {
				return err
			}
		}
		return fmt.Errorf("counters differ after the delta (rolled back)")
	}
	logf("selftest: identical after the delta; rolled back")
	return nil
}
