// Package census keeps the census page rollups (census_combos, census_race_windows,
// census_guild_counts, census_zones) as running counts instead of rebuilding them from every
// census character on each pass.
//
// A counted row is a census_characters row with rn = 1 whose collection is in datasets for its
// edition, exactly the rows build-census-cache.php's census_rollup_selects() group. A change to a
// character subtracts its old row and adds its new one. The two windowed rollups keep a count per
// day of last_seen; a window is the whole days after its cutoff day from the counts, plus the
// cutoff day's rows at or after the cutoff second, read from census_characters through an index.
//
// Install puts the SQL in the database as functions, so build-census-cache.php runs it inside its
// own transaction: census_cnt_seed(src), census_cnt_apply(old, new), census_cnt_build_rollups(lt).
package census

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

// Window lengths, as laragon-php: 7 and 1 days (race windows), ZONE_WINDOW_DAYS = 30.
const (
	weekSecs = 7 * 86400
	daySecs  = 86400
	zoneSecs = 30 * 86400
)

// zoneExpr is census_rollup_selects()'s zone label.
const zoneExpr = `COALESCE(NULLIF(TRIM(%s.zone), ''), 'Unknown')`

// SeenIndexCols is the covering index the window edges read (index-only; rn included for that).
const SeenIndexCols = `(source_game, cgame, last_seen) INCLUDE (game, race, zone, level, rn) WHERE rn = 1`

// Schema creates the counter tables and the index the window edges read. The index is named like
// build-census-cache.php's own (census_characters_iN), so a full build that creates it on
// census_characters_next gets it renamed along with the table. census_cnt_meta holds the census
// version the counters match.
const Schema = `
CREATE TABLE IF NOT EXISTS census_cnt_meta (version text);
CREATE TABLE IF NOT EXISTS census_cnt_combo (
  source_game text NOT NULL, cgame text NOT NULL, race text, cf text, n bigint NOT NULL,
  CONSTRAINT census_cnt_combo_k UNIQUE NULLS NOT DISTINCT (source_game, cgame, race, cf)) WITH (fillfactor = 70);
CREATE TABLE IF NOT EXISTS census_cnt_race_day (
  source_game text NOT NULL, cgame text NOT NULL, race text NOT NULL, day bigint NOT NULL, n bigint NOT NULL,
  CONSTRAINT census_cnt_race_day_k UNIQUE (source_game, cgame, race, day)) WITH (fillfactor = 70);
CREATE TABLE IF NOT EXISTS census_cnt_guild (
  source_game text NOT NULL, cgame text NOT NULL, guild text NOT NULL, n bigint NOT NULL,
  CONSTRAINT census_cnt_guild_k UNIQUE (source_game, cgame, guild)) WITH (fillfactor = 70);
CREATE TABLE IF NOT EXISTS census_cnt_zone_day (
  source_game text NOT NULL, cgame text NOT NULL, zone text NOT NULL, level bigint, day bigint NOT NULL, n bigint NOT NULL,
  CONSTRAINT census_cnt_zone_day_k UNIQUE NULLS NOT DISTINCT (source_game, cgame, zone, level, day)) WITH (fillfactor = 70);
DROP INDEX IF EXISTS census_characters_cnt_seen;
CREATE INDEX IF NOT EXISTS census_characters_i4 ON census_characters ` + SeenIndexCols + `;
`

// counted is the census_characters rows the rollups count, from a table or temp table t.
func counted(t string) string {
	return fmt.Sprintf(`SELECT c.source_game, c.cgame, c.race, c.class_file, c.guild, c.zone, c.level, c.last_seen
	  FROM %s c JOIN datasets d ON d.game = c.game AND d.source_game = c.source_game WHERE c.rn = 1`, t)
}

// Trace, when set, logs each statement Go runs here and its time.
var Trace func(string, ...any)

// SeedStmts rebuild every counter from src (census_characters or a table of its shape).
func SeedStmts(src string) []string {
	return []string{
		`TRUNCATE census_cnt_combo, census_cnt_race_day, census_cnt_guild, census_cnt_zone_day`,
		`DROP TABLE IF EXISTS cw_seed`,
		`CREATE TEMP TABLE cw_seed ON COMMIT DROP AS ` + counted(src),
		`INSERT INTO census_cnt_combo SELECT source_game, cgame, race, class_file, count(*) FROM cw_seed GROUP BY 1, 2, 3, 4`,
		`INSERT INTO census_cnt_race_day SELECT source_game, cgame, race, last_seen / 86400, count(*) FROM cw_seed
		   WHERE race IS NOT NULL GROUP BY 1, 2, 3, 4`,
		`INSERT INTO census_cnt_guild SELECT source_game, cgame, guild, count(*) FROM cw_seed
		   WHERE TRIM(COALESCE(guild, '')) <> '' GROUP BY 1, 2, 3`,
		`INSERT INTO census_cnt_zone_day SELECT source_game, cgame, ` + fmt.Sprintf(zoneExpr, "cw_seed") + `, level, last_seen / 86400, count(*)
		   FROM cw_seed GROUP BY 1, 2, 3, 4, 5`,
		`DROP TABLE cw_seed`,
	}
}

// ApplyStmts subtract the counted rows of oldT and add those of newT (tables with
// census_characters' columns: the rows a pass deleted and the rows it inserted).
func ApplyStmts(oldT, newT string) []string {
	stmts := []string{
		`DROP TABLE IF EXISTS cw_d`,
		`CREATE TEMP TABLE cw_d ON COMMIT DROP AS
		   SELECT -1 s, x.* FROM (` + counted(oldT) + `) x UNION ALL SELECT 1, y.* FROM (` + counted(newT) + `) y`,
	}
	stmts = append(stmts, upsert("census_cnt_combo", []string{"source_game", "cgame", "race", "cf"},
		[]string{"source_game", "cgame", "race", "class_file"}, "")...)
	stmts = append(stmts, upsert("census_cnt_race_day", []string{"source_game", "cgame", "race", "day"},
		[]string{"source_game", "cgame", "race", "last_seen / 86400"}, "race IS NOT NULL")...)
	stmts = append(stmts, upsert("census_cnt_guild", []string{"source_game", "cgame", "guild"},
		[]string{"source_game", "cgame", "guild"}, "TRIM(COALESCE(guild, '')) <> ''")...)
	stmts = append(stmts, upsert("census_cnt_zone_day", []string{"source_game", "cgame", "zone", "level", "day"},
		[]string{"source_game", "cgame", fmt.Sprintf(zoneExpr, "cw_d"), "level", "last_seen / 86400"}, "")...)
	return append(stmts, `DROP TABLE cw_d`)
}

// RollupStmts create census_combos_next and the other three page tables from the counters, with
// the columns, types and index (<table>_next_i0 on source_game) of build-census-cache.php's own
// build, so its publish step renames them the same way.
func RollupStmts(lt string) []string {
	var stmts []string
	for _, r := range Rollups(lt) {
		stmts = append(stmts,
			fmt.Sprintf(`DROP TABLE IF EXISTS %s_next`, r.Name),
			fmt.Sprintf(`CREATE TABLE %s_next AS %s`, r.Name, r.FromCounters),
			fmt.Sprintf(`CREATE INDEX %[1]s_next_i0 ON %[1]s_next (source_game)`, r.Name))
	}
	return stmts
}

// upsert adds cw_d's signed rows to table, grouped by its key, then deletes the rows it brought to zero
// (by the row ids the upsert returned: this transaction wrote them, so they are current).
func upsert(table string, cols, exprs []string, where string) []string {
	if where != "" {
		where = "WHERE " + where
	}
	key := strings.Join(cols, ", ")
	group := make([]string, len(cols))
	for i := range cols {
		group[i] = fmt.Sprint(i + 1)
	}
	return []string{
		`DROP TABLE IF EXISTS cw_zero`,
		fmt.Sprintf(`CREATE TEMP TABLE cw_zero ON COMMIT DROP AS WITH up AS (
		    INSERT INTO %[1]s AS t (%[2]s, n) SELECT %[3]s, sum(s) FROM cw_d %[4]s GROUP BY %[5]s HAVING sum(s) <> 0 ORDER BY %[5]s
		    ON CONFLICT (%[2]s) DO UPDATE SET n = t.n + excluded.n RETURNING t.ctid id, n)
		  SELECT id FROM up WHERE n = 0`,
			table, key, strings.Join(exprs, ", "), where, strings.Join(group, ", ")),
		fmt.Sprintf(`DELETE FROM %s WHERE ctid = ANY (ARRAY(SELECT id FROM cw_zero))`, table),
	}
}

// plpgsql wraps statements as a function of two text arguments (table names) a and b, which
// replace {{a}} and {{b}} in them. Callers pass trusted table names only.
func plpgsql(name, args string, stmts []string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "CREATE OR REPLACE FUNCTION %s(%s) RETURNS void LANGUAGE plpgsql AS $wcfn$\nBEGIN\n", name, args)
	for _, q := range stmts {
		if strings.Contains(q, "$wcq$") || strings.Contains(q, "$wcfn$") {
			panic("statement contains a quote tag")
		}
		fmt.Fprintf(&b, "  EXECUTE replace(replace($wcq$%s$wcq$, '{{a}}', a), '{{b}}', b);\n", q)
	}
	b.WriteString("END\n$wcfn$")
	return b.String()
}

// InstallStmts create the counter tables, the window index and the three functions.
func InstallStmts() []string {
	return []string{
		Schema,
		plpgsql("census_cnt_seed", "a text, b text DEFAULT ''", SeedStmts("{{a}}")),
		plpgsql("census_cnt_apply", "a text, b text", ApplyStmts("{{a}}", "{{b}}")),
		plpgsql("census_cnt_build_rollups", "a text, b text DEFAULT ''", RollupStmts("{{a}}")),
	}
}

// Install runs InstallStmts.
func Install(ctx context.Context, tx pgx.Tx) error { return run(ctx, tx, "install", InstallStmts()) }

// Seed rebuilds every counter from census_characters and records the census version it matches.
func Seed(ctx context.Context, tx pgx.Tx) error {
	return run(ctx, tx, "seed", append(SeedStmts("census_characters"),
		`DELETE FROM census_cnt_meta`, `INSERT INTO census_cnt_meta SELECT version FROM census_cache_meta`))
}

// ApplyDelta runs ApplyStmts from Go (the self-test; census passes call census_cnt_apply).
func ApplyDelta(ctx context.Context, tx pgx.Tx, oldT, newT string) error {
	return run(ctx, tx, "delta", ApplyStmts(oldT, newT))
}

func run(ctx context.Context, tx pgx.Tx, what string, stmts []string) error {
	for _, q := range stmts {
		t := time.Now()
		if _, err := tx.Exec(ctx, q); err != nil {
			return fmt.Errorf("%s: %w; %.300s", what, err, q)
		}
		if Trace != nil {
			Trace("  %6.2fs %.70s", time.Since(t).Seconds(), strings.Join(strings.Fields(q), " "))
		}
	}
	return nil
}
