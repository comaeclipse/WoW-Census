package census_test

import (
	"context"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"wowcensus.io/go-site/internal/testkit"
)

// TestParityWithLegacySnapshot replays real characters through the legacy
// bridge and the census consumer, then compares the maintained members and
// counters with census_characters_live_sql() computed on the source.
//
//	WC_PARITY_SOURCE_URL  a snapshot database (marketlens_import schema); read only
//	WC_PARITY_EDITIONS    comma-separated source_game list (default: the six smaller editions)
func TestParityWithLegacySnapshot(t *testing.T) {
	srcURL := os.Getenv("WC_PARITY_SOURCE_URL")
	if srcURL == "" {
		t.Skip("WC_PARITY_SOURCE_URL not set")
	}
	editions := strings.Split(os.Getenv("WC_PARITY_EDITIONS"), ",")
	if editions[0] == "" {
		editions = []string{"sod", "hardcore", "mop-classic", "classic", "classic-progression", "classic-beta"}
	}
	ctx := context.Background()
	src, err := pgx.Connect(ctx, srcURL)
	if err != nil {
		t.Fatal(err)
	}
	defer src.Close(ctx)
	if _, err := src.Exec(ctx, `SET default_transaction_read_only = on`); err != nil {
		t.Fatal(err)
	}

	d := testkit.New(t)
	d.Exec(t, fixture)
	for _, fn := range []string{"collection_key_region", "collection_region_at"} {
		var def string
		if err := src.QueryRow(ctx, `SELECT pg_get_functiondef(('marketlens_import.' || $1)::regproc)`, fn).Scan(&def); err != nil {
			t.Fatal(err)
		}
		d.Exec(t, def)
	}
	conn, err := d.Pool.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Release()
	copyTable := func(from, to string) int64 {
		r, w := io.Pipe()
		go func() {
			_, err := src.PgConn().CopyTo(ctx, w, "COPY ("+from+") TO STDOUT")
			w.CloseWithError(err)
		}()
		tag, err := conn.Conn().PgConn().CopyFrom(ctx, r, "COPY "+to+" FROM STDIN")
		if err != nil {
			t.Fatalf("copy %s: %v", to, err)
		}
		return tag.RowsAffected()
	}
	copyTable(`SELECT seq, old_game, alias FROM marketlens_import.census_aliases`, `marketlens_import.census_aliases`)
	copyTable(`SELECT DISTINCT ON (old_game) old_game, alias FROM marketlens_import.census_aliases ORDER BY old_game, seq`, `wc.collection_alias`)
	d.Exec(t, installFeed)

	start := time.Now()
	copyTable(`SELECT game, source_game FROM marketlens_import.datasets`, `marketlens_import.datasets`)
	n := copyTable(fmt.Sprintf(`SELECT game, source_game, character_key, full_name, name, realm, guild, level, race, class, class_file,
		  zone, first_seen, last_seen, seen_count FROM marketlens_import.characters WHERE source_game IN (%s)`, quote(editions)),
		`marketlens_import.characters`)
	no := copyTable(fmt.Sprintf(`SELECT game, source_game, sweep_id, character_key, query_index, observed_at, zone, level, class_file, race
		  FROM marketlens_import.character_location_observations WHERE source_game IN (%s)`, quote(editions)),
		`marketlens_import.character_location_observations`)
	t.Logf("copied %d characters and %d sweep sightings in %s", n, no, time.Since(start).Round(time.Millisecond))

	start = time.Now()
	drainBatch(t, d, 2000, 100000)
	t.Logf("bridge + census drained in %s", time.Since(start).Round(time.Millisecond))

	checkCounters(t, d)
	checkDerived(t, d)

	// Every member is a legacy rn = 1 row; the legacy rn = 1 rows that are not
	// members must all be identity merges (two legacy keys, one character),
	// which the new census counts once (docs/go-native/stat-corrections.md).
	diffCount(t, d, "members not in the legacy ranking", `SELECT * FROM (`+goMembers+`) g EXCEPT ALL SELECT * FROM (`+legacyMembers+`) l`, `SELECT * FROM (`+goMembers+`) g WHERE false`)
	var collapsed, unexplained, collapsedCounted int
	if err := d.Pool.QueryRow(ctx, `
		WITH l AS (`+legacyMembers+`),
		     extra AS (SELECT * FROM l EXCEPT ALL SELECT * FROM (`+goMembers+`) g),
		     why AS (SELECT e.*, EXISTS (
		         SELECT 1 FROM wc.legacy_identity li JOIN wc.census_member m
		           ON m.edition = li.source_game AND m.identity = li.id AND m.pg = e.pg
		          WHERE li.source_game = e.source_game AND li.game = e.game AND li.character_key = e.character_key
		            AND (m.game, m.character_key) <> (e.game, e.character_key)) merged FROM extra e)
		SELECT count(*) FILTER (WHERE merged), count(*) FILTER (WHERE NOT merged), count(*) FILTER (WHERE merged AND counted) FROM why`).
		Scan(&collapsed, &unexplained, &collapsedCounted); err != nil {
		t.Fatal(err)
	}
	t.Logf("identity merges: %d legacy rows counted once with another key (%d of them counted); %d unexplained", collapsed, collapsedCounted, unexplained)
	if unexplained != 0 {
		t.Errorf("%d legacy census rows are missing without an identity merge", unexplained)
	}

	// The same counts computed on the source by the legacy definition.
	cmp := func(label, srcSQL, goSQL string) {
		t.Helper()
		want := rowsSet(t, src, srcSQL)
		got := rowsSet(t, d.Pool, goSQL)
		missing, extra := 0, 0
		for k, v := range want {
			if got[k] < v {
				missing += v - got[k]
			}
		}
		for k, v := range got {
			if want[k] < v {
				extra += v - want[k]
			}
		}
		t.Logf("%s: %d source rows, %d Go rows, %d missing, %d extra", label, len(want), len(got), missing, extra)
		if extra != 0 || missing > collapsedCounted {
			shown := 0
			for k, v := range want {
				if got[k] != v && shown < 10 {
					t.Logf("  source %q x%d, go x%d", k, v, got[k])
					shown++
				}
			}
			t.Errorf("%s differs from the source", label)
		}
	}
	legacy := fmt.Sprintf(`SELECT c0.source_game, coalesce(a.alias, c0.game) cg, c0.race, c0.class_file, c0.guild, c0.name, c0.last_seen,
		    row_number() OVER (PARTITION BY c0.source_game,
		      CASE WHEN c0.source_game = 'mop-classic' THEN '' ELSE coalesce(a.alias, c0.game) END, c0.character_key
		      ORDER BY c0.last_seen DESC, c0.game COLLATE "C") rn,
		    d.game IS NOT NULL counted
		  FROM marketlens_import.characters c0
		  LEFT JOIN marketlens_import.census_aliases a ON a.old_game = c0.game
		  LEFT JOIN marketlens_import.datasets d ON d.game = c0.game AND d.source_game = c0.source_game
		 WHERE c0.source_game IN (%s)`, quote(editions))
	cmp("combos",
		`SELECT source_game, cg, race, class_file, count(*) FROM (`+legacy+`) x WHERE rn = 1 AND counted GROUP BY 1, 2, 3, 4`,
		`SELECT edition, cgame, race, cf, n FROM wc.census_cnt_combo`)
	cmp("guilds",
		`SELECT source_game, cg, guild, count(*) FROM (`+legacy+`) x WHERE rn = 1 AND counted AND btrim(coalesce(guild, '')) <> '' GROUP BY 1, 2, 3`,
		`SELECT edition, cgame, guild, n FROM wc.census_cnt_guild`)
	if slices.Contains(editions, "forever") {
		// guild_member_counts(): distinct names per merged (scope, guild), with guild_scope()'s rule.
		scope := `CASE WHEN m IS NOT NULL AND lower(m[1]) <> 'au' THEN 'forever:' || lower(m[1]) || ':'
		    || CASE lower(m[2]) WHEN 'rp pvp' THEN 'RP-PvP' WHEN 'pvp' THEN 'PvP' WHEN 'pve' THEN 'PvE' ELSE 'RP' END
		    || ':' || coalesce(m[3], '') ELSE cg END`
		merged := `SELECT x.*, ` + scope + ` scope FROM (` + legacy + `) x,
		    regexp_match(x.cg, 'CAMWOW\s+(US|EU|KR|TW|AU)\d*\s+(?:Realm|서버)\s+\d+\s+(RP PvP|PvP|PvE|RP)(?:-([^-]*))?$', 'i') m
		  WHERE x.source_game = 'forever' AND rn = 1 AND counted AND btrim(coalesce(guild, '')) <> ''`
		cmp("forever guild scopes",
			`SELECT 'forever', scope, guild, count(DISTINCT lower(name)) FROM (`+merged+`) y GROUP BY 2, 3`,
			`SELECT edition, scope, guild, n FROM wc.census_cnt_guild_scope`)
		cmp("forever guild scopes, active since 2026-09-23",
			`SELECT 'forever', scope, guild, count(DISTINCT lower(name)) FROM (`+merged+`) y WHERE last_seen >= 1790139600 GROUP BY 2, 3`,
			`SELECT edition, scope, guild, n_active FROM wc.census_cnt_guild_scope WHERE n_active > 0`)
	}
	// seen_activity_rows() on the source (pairs are collection + character key there,
	// collection + identity here: identity merges make the only differences).
	srcSight := fmt.Sprintf(`SELECT d.source_game edition, coalesce(a.alias, x.game) g, x.k, x.dy FROM (
		    SELECT o.game, o.source_game, o.character_key k, o.observed_at / 86400 dy FROM marketlens_import.character_location_observations o
		    UNION SELECT c.game, c.source_game, c.character_key, c.first_seen / 86400 FROM marketlens_import.characters c WHERE c.first_seen IS NOT NULL
		    UNION SELECT c.game, c.source_game, c.character_key, c.last_seen / 86400 FROM marketlens_import.characters c WHERE c.last_seen IS NOT NULL) x
		  JOIN marketlens_import.datasets d ON d.game = x.game AND d.source_game = x.source_game /* correction 2 */
		  LEFT JOIN marketlens_import.census_aliases a ON a.old_game = x.game
		 WHERE d.source_game IN (%s)`, quote(editions))
	report := func(label, srcSQL, goSQL string, tolerance float64) {
		t.Helper()
		want := rowsSet(t, src, srcSQL)
		got := rowsSet(t, d.Pool, goSQL)
		var total, diff int
		for k, v := range want {
			total += v
			diff += abs(v - got[k])
		}
		for k, v := range got {
			if _, ok := want[k]; !ok {
				diff += v
			}
		}
		t.Logf("%s: %d source rows, %d Go rows, %d of %d counted differ (%.4f%%)", label, len(want), len(got), diff, total, 100*float64(diff)/float64(max(total, 1)))
		if float64(diff) > tolerance*float64(total) {
			shown := 0
			for k, v := range want {
				if got[k] != v && shown < 8 {
					t.Logf("  source %q = %d, go %d", k, v, got[k])
					shown++
				}
			}
			t.Errorf("%s differs from the source by more than %.3f%%", label, 100*tolerance)
		}
	}
	report("seen spans",
		`WITH s AS (`+srcSight+`), l AS (SELECT edition, max(dy) dy FROM s GROUP BY 1)
		 SELECT s.edition, 'n7', count(DISTINCT (s.g, s.k)) FILTER (WHERE s.dy > l.dy - 7) FROM s JOIN l USING (edition) GROUP BY 1
		 UNION ALL SELECT s.edition, 'p7', count(DISTINCT (s.g, s.k)) FILTER (WHERE s.dy > l.dy - 14 AND s.dy <= l.dy - 7) FROM s JOIN l USING (edition) GROUP BY 1
		 UNION ALL SELECT s.edition, 'n30', count(DISTINCT (s.g, s.k)) FILTER (WHERE s.dy > l.dy - 30) FROM s JOIN l USING (edition) GROUP BY 1
		 UNION ALL SELECT s.edition, 'p30', count(DISTINCT (s.g, s.k)) FILTER (WHERE s.dy > l.dy - 60 AND s.dy <= l.dy - 30) FROM s JOIN l USING (edition) GROUP BY 1
		 UNION ALL SELECT s.edition, 'nall', count(DISTINCT (s.g, s.k)) FROM s GROUP BY 1
		 UNION ALL SELECT s.edition, 'pall', count(DISTINCT (s.g, s.k)) FILTER (WHERE s.dy <= l.dy - 30) FROM s JOIN l USING (edition) GROUP BY 1`,
		`SELECT edition, x.k, x.v FROM wc.census_seen_spans,
		   LATERAL (VALUES ('n7', n7), ('p7', p7), ('n30', n30), ('p30', p30), ('nall', nall), ('pall', pall)) x(k, v)`, 0.001)
	report("seen per day (last 30 days)",
		`WITH s AS (`+srcSight+`), l AS (SELECT edition, max(dy) dy FROM s GROUP BY 1)
		 SELECT s.edition, s.dy, count(DISTINCT (s.g, s.k)) FROM s JOIN l USING (edition) WHERE s.dy > l.dy - 30 GROUP BY 1, 2`,
		`SELECT edition, day::bigint, n FROM wc.census_seen_window WHERE span = 'day'`, 0.001)
	// realm_explorer_rows_live_sql() without the Retail / Mists of Pandaria Classic region fallbacks;
	// a region-less collection's rows take its alias's region, as realm_explorer_from_rows() does.
	report("realm rows (n, week, day)",
		fmt.Sprintf(`WITH m AS (SELECT c.game, max(c.last_seen) latest FROM marketlens_import.characters c JOIN marketlens_import.datasets d ON d.game = c.game AND d.source_game = c.source_game /* correction 2 */ GROUP BY c.game),
		   c AS (SELECT d.source_game, c.game, c.realm, marketlens_import.collection_region_at(c.game, c.last_seen) rr, c.race, c.class_file cf,
		            c.last_seen t, m.latest,
		            row_number() OVER (PARTITION BY d.source_game, marketlens_import.collection_region_at(c.game, c.last_seen), c.character_key
		                               ORDER BY c.last_seen DESC, c.game COLLATE "C") rn
		           FROM marketlens_import.characters c JOIN marketlens_import.datasets d ON d.game = c.game AND d.source_game = c.source_game /* correction 2 */
		           JOIN m ON m.game = c.game
		          WHERE d.source_game IN (%s) AND coalesce(c.realm, '') <> '')
		 SELECT source_game, c.game, realm, coalesce(rr, split_part(a.alias, ':', 2)), race, cf, 'n', count(*) FROM c
		   LEFT JOIN marketlens_import.census_aliases a ON a.old_game = c.game WHERE rn = 1 GROUP BY 1, 2, 3, 4, 5, 6
		 UNION ALL SELECT source_game, c.game, realm, coalesce(rr, split_part(a.alias, ':', 2)), race, cf, 'week',
		   count(*) FILTER (WHERE t >= latest - 604800) FROM c
		   LEFT JOIN marketlens_import.census_aliases a ON a.old_game = c.game WHERE rn = 1 GROUP BY 1, 2, 3, 4, 5, 6
		 UNION ALL SELECT source_game, c.game, realm, coalesce(rr, split_part(a.alias, ':', 2)), race, cf, 'day',
		   count(*) FILTER (WHERE t >= latest - 86400) FROM c
		   LEFT JOIN marketlens_import.census_aliases a ON a.old_game = c.game WHERE rn = 1 GROUP BY 1, 2, 3, 4, 5, 6`, quote(editions)),
		`SELECT edition, game, realm, collection_region, race, cf, x.k, x.v FROM wc.census_realm_rows,
		   LATERAL (VALUES ('n', n), ('week', week_count), ('day', day_count)) x(k, v) WHERE x.v > 0`, 0.001)
	// Correction 2's size: rows the legacy realm list and seen activity counted in another edition's collections.
	var foreign int64
	if err := src.QueryRow(ctx, fmt.Sprintf(`SELECT count(*) FROM marketlens_import.characters c JOIN marketlens_import.datasets d ON d.game = c.game
		WHERE d.source_game IN (%s) AND c.source_game <> d.source_game`, quote(editions))).Scan(&foreign); err != nil {
		t.Fatal(err)
	}
	t.Logf("correction 2: %d character rows of another edition sit in these editions' collections (legacy realm list and seen activity counted them)", foreign)

	// census_cnt_* on the snapshot (the interim PHP counters), as of its last census build.
	if ok := exists(t, src, "marketlens_import.census_cnt_combo"); ok {
		want := rowsSet(t, src, fmt.Sprintf(`SELECT source_game, cgame, race, cf, n FROM marketlens_import.census_cnt_combo WHERE source_game IN (%s)`, quote(editions)))
		got := rowsSet(t, d.Pool, `SELECT edition, cgame, race, cf, n FROM wc.census_cnt_combo`)
		diff := 0
		for k, v := range want {
			if got[k] != v {
				diff += abs(v - got[k])
			}
		}
		t.Logf("interim census_cnt_combo on the snapshot (as of its last build): %d characters differ", diff)
	}
}

type querier interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
}

// rowsSet maps every row but the last column to the last column (a count).
func rowsSet(t *testing.T, q querier, sql string) map[string]int {
	t.Helper()
	rows, err := q.Query(context.Background(), sql)
	if err != nil {
		t.Fatalf("%v\n%s", err, sql)
	}
	defer rows.Close()
	out := map[string]int{}
	for rows.Next() {
		vals, err := rows.Values()
		if err != nil {
			t.Fatal(err)
		}
		parts := make([]string, len(vals)-1)
		for i, v := range vals[:len(vals)-1] {
			parts[i] = fmt.Sprint(v)
		}
		n, _ := vals[len(vals)-1].(int64)
		out[strings.Join(parts, "|")] += int(n)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

func exists(t *testing.T, q querier, rel string) bool {
	rows, err := q.Query(context.Background(), `SELECT to_regclass($1) IS NOT NULL`, rel)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var ok bool
	for rows.Next() {
		_ = rows.Scan(&ok)
	}
	return ok
}

func quote(xs []string) string {
	q := make([]string, len(xs))
	for i, x := range xs {
		q[i] = "'" + strings.ReplaceAll(strings.TrimSpace(x), "'", "''") + "'"
	}
	return strings.Join(q, ", ")
}

func abs(x int) int {
	if x < 0 {
		return -x
	}
	return x
}
