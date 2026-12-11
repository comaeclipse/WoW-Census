package census_test

import (
	"context"
	"fmt"
	"io"
	"os"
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
	t.Logf("copied %d characters in %s", n, time.Since(start).Round(time.Millisecond))

	start = time.Now()
	drainBatch(t, d, 2000, 100000)
	t.Logf("bridge + census drained in %s", time.Since(start).Round(time.Millisecond))

	checkCounters(t, d)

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
	legacy := fmt.Sprintf(`SELECT c0.source_game, coalesce(a.alias, c0.game) cg, c0.race, c0.class_file, c0.guild,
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
