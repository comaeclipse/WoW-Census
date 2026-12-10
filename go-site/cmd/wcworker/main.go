// wcworker runs the incremental census work.
//
//	wcworker migrate   apply pending db/migrations (shared wc schema, feed, scheduler)
//	wcworker install   create the counter tables, their index and the census_cnt_* functions
//	wcworker sql       print what install runs (to install with psql)
//	wcworker seed      install, then build the counters from census_characters
//	wcworker compare   rebuild the four rollups from the counters and from a full recount, and compare them
//	wcworker selftest  change a random sample of census characters, apply only the delta, compare, roll back
//
// DATABASE_URL names the database; WC_SCHEMA (default marketlens_import) its schema.
package main

import (
	"context"
	"fmt"
	"log"
	"os"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"

	"wowcensus.io/go-site/db"
	"wowcensus.io/go-site/internal/worker/census"
)

func main() {
	if len(os.Args) < 2 {
		log.Fatal("usage: wcworker migrate|install|sql|seed|compare|selftest [sample]")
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
