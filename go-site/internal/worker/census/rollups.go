package census

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

// Editions whose combos count every census character (CENSUS_ALL_OBSERVED): all of them today,
// so census_combos has no time window.
var allObserved = []string{"forever", "classic-progression", "classic", "retail", "classic-beta", "mop-classic", "sod", "hardcore"}

// Sources are the census editions (GAMES in laragon-php/src/Data.php).
var Sources = allObserved

func quoteList(xs []string) string {
	q := make([]string, len(xs))
	for i, x := range xs {
		q[i] = "'" + strings.ReplaceAll(x, "'", "''") + "'"
	}
	return strings.Join(q, ", ")
}

// canon is canonical_game_sql(): a collection's alias from census_aliases, else itself.
func canon(col string) string {
	return fmt.Sprintf(`COALESCE((SELECT a.alias FROM census_aliases a WHERE a.old_game = %s), %s)`, col, col)
}

// LatestSQL is build-census-cache.php's census_latest: each canonical game's newest last_seen over
// every character row, found by skipping through the characters (game) index.
func LatestSQL() string {
	return `WITH RECURSIVE g AS (SELECT min(game) game FROM characters
	    UNION ALL SELECT (SELECT min(c.game) FROM characters c WHERE c.game > g.game) FROM g WHERE g.game IS NOT NULL)
	  SELECT ` + canon("g.game") + ` game, MAX((SELECT max(c.last_seen) FROM characters c WHERE c.game = g.game)) latest
	  FROM g WHERE g.game IS NOT NULL GROUP BY 1`
}

// A rollup is one page table, as a query over the counters and as census_rollup_selects()'s
// query over census_characters, both with the same columns and types so rows can be compared.
type Rollup struct {
	Name, FromCounters, FromCharacters string
}

// Rollups for a latest-times table lt (columns game, latest).
func Rollups(lt string) []Rollup {
	from := "FROM census_characters c JOIN datasets d ON d.game = c.game AND d.source_game = c.source_game"
	zone := fmt.Sprintf(zoneExpr, "c")
	// Rows of one (edition, canonical game) at or after cut but still on cut's day, via census_characters_cnt_seen.
	// Counted inside the lateral so the planner probes census_characters_cnt_seen once per pair
	// instead of flattening it into a join that sorts every character.
	edge := func(cut, cols, group, extra string) string {
		return fmt.Sprintf(`SELECT p.source_game, p.cgame, x.*
		  FROM pairs p CROSS JOIN LATERAL (SELECT %[2]s, count(*) n FROM census_characters c
		    JOIN datasets d ON d.game = c.game AND d.source_game = c.source_game
		    WHERE c.source_game = p.source_game AND c.cgame = p.cgame AND c.rn = 1 %[4]s
		      AND c.last_seen >= %[1]s AND c.last_seen < (%[1]s / 86400 + 1) * 86400
		    GROUP BY %[3]s) x`, cut, cols, group, extra)
	}
	return []Rollup{
		{
			Name:         "census_combos",
			FromCounters: `SELECT source_game, cgame, race, cf, n::int n FROM census_cnt_combo`,
			FromCharacters: fmt.Sprintf(`SELECT c.source_game, c.cgame, c.race, c.class_file cf, COUNT(*)::int n
			  %s LEFT JOIN %s m ON m.game = c.cgame
			  WHERE c.rn = 1 AND (c.source_game IN (%s) OR c.last_seen >= m.latest - %d)
			  GROUP BY c.source_game, c.cgame, c.race, c.class_file`, from, lt, quoteList(allObserved), 14*86400),
		},
		{
			Name: "census_race_windows",
			FromCounters: fmt.Sprintf(`WITH m AS (SELECT game, latest FROM %[1]s),
			  pairs AS (SELECT DISTINCT r.source_game, r.cgame, m.latest - %[2]d wcut, m.latest - %[3]d dcut
			    FROM census_cnt_race_day r JOIN m ON m.game = r.cgame),
			  full_days AS (SELECT r.source_game, r.cgame, r.race, sum(r.n) all_count,
			      coalesce(sum(r.n) FILTER (WHERE r.day > (m.latest - %[2]d) / 86400), 0) wk,
			      coalesce(sum(r.n) FILTER (WHERE r.day > (m.latest - %[3]d) / 86400), 0) dy
			    FROM census_cnt_race_day r JOIN m ON m.game = r.cgame GROUP BY 1, 2, 3),
			  wk_edge AS (%[4]s),
			  dy_edge AS (%[5]s)
			  SELECT f.source_game, f.cgame, f.race, f.all_count::int all_count,
			    (f.wk + coalesce(w.n, 0))::int week_count, (f.dy + coalesce(e.n, 0))::int day_count
			  FROM full_days f
			  LEFT JOIN wk_edge w ON w.source_game = f.source_game AND w.cgame = f.cgame AND w.race = f.race
			  LEFT JOIN dy_edge e ON e.source_game = f.source_game AND e.cgame = f.cgame AND e.race = f.race`,
				lt, weekSecs, daySecs,
				edge("p.wcut", "c.race", "c.race", "AND c.race IS NOT NULL"),
				edge("p.dcut", "c.race", "c.race", "AND c.race IS NOT NULL")),
			FromCharacters: fmt.Sprintf(`SELECT c.source_game, c.cgame, c.race, COUNT(*)::int all_count,
			    SUM(CASE WHEN c.last_seen >= m.latest - 604800 THEN 1 ELSE 0 END)::int week_count,
			    SUM(CASE WHEN c.last_seen >= m.latest - 86400 THEN 1 ELSE 0 END)::int day_count
			  %s JOIN %s m ON m.game = c.cgame
			  WHERE c.rn = 1 AND c.race IS NOT NULL
			  GROUP BY c.source_game, c.cgame, c.race`, from, lt),
		},
		{
			Name:         "census_guild_counts",
			FromCounters: `SELECT source_game, cgame, guild, n::int members FROM census_cnt_guild`,
			FromCharacters: fmt.Sprintf(`SELECT c.source_game, c.cgame, c.guild, COUNT(*)::int members
			  %s WHERE c.rn = 1 AND TRIM(COALESCE(c.guild, '')) <> ''
			  GROUP BY c.source_game, c.cgame, c.guild`, from),
		},
		{
			Name: "census_zones",
			FromCounters: fmt.Sprintf(`WITH m AS (SELECT game, latest FROM %[1]s),
			  pairs AS (SELECT DISTINCT z.source_game, z.cgame, m.latest - %[2]d zcut
			    FROM census_cnt_zone_day z JOIN m ON m.game = z.cgame),
			  parts AS (
			    SELECT z.source_game, z.cgame, z.zone, z.level, z.n FROM census_cnt_zone_day z JOIN m ON m.game = z.cgame
			      WHERE z.day > (m.latest - %[2]d) / 86400
			    UNION ALL %[3]s)
			  SELECT source_game, cgame, zone, sum(n)::int characters,
			    CAST(ROUND(sum(level * n)::numeric / nullif(sum(n) FILTER (WHERE level IS NOT NULL), 0)) AS INT) avg_level,
			    max(level) max_level
			  FROM parts GROUP BY 1, 2, 3`,
				lt, zoneSecs, edge("p.zcut", zone+" zone, c.level", zone+", c.level", "")),
			FromCharacters: fmt.Sprintf(`SELECT c.source_game, c.cgame, %[3]s zone, COUNT(*)::int characters,
			    CAST(ROUND(AVG(c.level)) AS INT) avg_level, MAX(c.level) max_level
			  %[1]s JOIN %[2]s m ON m.game = c.cgame
			  WHERE c.rn = 1 AND c.last_seen >= m.latest - %[4]d
			  GROUP BY c.source_game, c.cgame, %[3]s`, from, lt, zone, zoneSecs),
		},
	}
}

// Fingerprint is a multiset fingerprint, as build-census-cache.php's verify: row count and the sum
// of a 64-bit hash of every row.
func Fingerprint(ctx context.Context, tx pgx.Tx, q string) (n int64, h string, d time.Duration, err error) {
	t := time.Now()
	err = tx.QueryRow(ctx, `SELECT count(*), coalesce(sum(hashtextextended(x::text, 0)::numeric), 0)::text FROM (`+q+`) x`).Scan(&n, &h)
	return n, h, time.Since(t), err
}

// Compare fingerprints every rollup both ways and reports each; it returns false on any difference.
func Compare(ctx context.Context, tx pgx.Tx, lt string, log func(string, ...any)) (bool, error) {
	ok := true
	for _, r := range Rollups(lt) {
		n1, h1, d1, err := Fingerprint(ctx, tx, r.FromCounters)
		if err != nil {
			return false, fmt.Errorf("%s from counters: %w", r.Name, err)
		}
		n2, h2, d2, err := Fingerprint(ctx, tx, r.FromCharacters)
		if err != nil {
			return false, fmt.Errorf("%s from characters: %w", r.Name, err)
		}
		same := n1 == n2 && h1 == h2
		ok = ok && same
		verdict := "identical"
		if !same {
			verdict = "DIFFERENT"
		}
		log("%-20s counters %8d rows %7.2fs | full recount %8d rows %7.2fs | %s", r.Name, n1, d1.Seconds(), n2, d2.Seconds(), verdict)
	}
	return ok, nil
}

// Diff lists up to limit rows that differ between the two queries of the named rollup.
func Diff(ctx context.Context, tx pgx.Tx, lt, name string, limit int, log func(string, ...any)) error {
	for _, r := range Rollups(lt) {
		if r.Name != name {
			continue
		}
		rows, err := tx.Query(ctx, fmt.Sprintf(`(SELECT 'counters' side, x::text FROM ((%s) EXCEPT ALL (%s)) x LIMIT %d)
		  UNION ALL (SELECT 'recount', y::text FROM ((%s) EXCEPT ALL (%s)) y LIMIT %d)`,
			r.FromCounters, r.FromCharacters, limit, r.FromCharacters, r.FromCounters, limit))
		if err != nil {
			return err
		}
		for rows.Next() {
			var side, row string
			if err := rows.Scan(&side, &row); err != nil {
				return err
			}
			log("  %-8s %s", side, row)
		}
		return rows.Err()
	}
	return nil
}
