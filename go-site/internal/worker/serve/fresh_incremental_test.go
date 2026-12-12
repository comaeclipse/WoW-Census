package serve_test

import (
	"context"
	"fmt"
	"math/rand"
	"os"
	"sort"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"wowcensus.io/go-site/internal/testkit"
	"wowcensus.io/go-site/internal/worker/serve"
)

// itemsTable creates production's marketlens_import.items shape, which test
// databases lack, and installs the 3012 triggers on it.
func itemsTable(t *testing.T, d *testkit.DB) {
	t.Helper()
	d.Exec(t, `CREATE TABLE marketlens_import.items (game text NOT NULL, id bigint NOT NULL, updated_at text, PRIMARY KEY (game, id))`)
	d.Exec(t, `CREATE INDEX items_game_updated ON marketlens_import.items (game, updated_at DESC)`)
	d.Exec(t, `SELECT wc.serve_fresh_source_triggers()`)
}

func runFresh(t *testing.T, d *testkit.DB) int64 {
	t.Helper()
	for _, j := range serve.Jobs() {
		if j.Name == "serve_page_fresh" {
			n, err := j.Run(context.Background(), d.Pool)
			if err != nil {
				t.Fatal(err)
			}
			return n
		}
	}
	t.Fatal("serve_page_fresh not registered")
	return 0
}

func dump(t *testing.T, q pgx.Tx, sql string) []string {
	t.Helper()
	rows, err := q.Query(context.Background(), sql)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		v, err := rows.Values()
		if err != nil {
			t.Fatal(err)
		}
		out = append(out, fmt.Sprint(v...))
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	sort.Strings(out)
	return out
}

// expected recomputes the serving tables the way the full refresh did, inside
// a transaction that is rolled back.
func compareFull(t *testing.T, d *testkit.DB, round int) {
	t.Helper()
	ctx := context.Background()
	tx, err := d.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	const zones = `SELECT edition, cgame, zone, characters, avg_level, max_level FROM wc.serve_zone`
	const realms = `SELECT edition, game FROM wc.serve_realm_game`
	const pops = `SELECT edition, game, last_t FROM wc.serve_pop_game`
	const items = `SELECT game, updated_at, n FROM wc.serve_item_game`
	const insp = `SELECT edition, coalesce(recent_inspects, 0) FROM wc.serve_source_fresh WHERE recent_inspects IS NOT NULL AND recent_inspects <> 0`
	got := [][]string{dump(t, tx, zones), dump(t, tx, realms), dump(t, tx, pops), dump(t, tx, items), dump(t, tx, insp)}

	for _, s := range []string{
		`DELETE FROM wc.serve_pop_game`,
		`INSERT INTO wc.serve_pop_game (edition, game, last_t)
		 SELECT d.source_game, p.game, max(p.t)::bigint FROM marketlens_import.pop_samples p
		   JOIN marketlens_import.datasets d ON d.game = p.game GROUP BY d.source_game, p.game`,
		`DELETE FROM wc.serve_item_game`,
		`INSERT INTO wc.serve_item_game (game, updated_at, n)
		 SELECT game, coalesce(max(updated_at), ''), count(*)::int FROM marketlens_import.items GROUP BY game`,
		`SELECT wc.serve_refresh_realm_games()`,
		`SELECT wc.serve_refresh_zones(2592000)`,
	} {
		if _, err := tx.Exec(ctx, s); err != nil {
			t.Fatal(err)
		}
	}
	wantInsp := dump(t, tx, `WITH mx AS (SELECT source_game, max(captured_at) AS max_t FROM marketlens_import.character_inspects GROUP BY source_game)
		SELECT i.source_game, count(DISTINCT i.guid)::bigint FROM marketlens_import.character_inspects i
		  JOIN mx ON mx.source_game = i.source_game WHERE i.captured_at >= mx.max_t - 14 * 86400 GROUP BY i.source_game`)
	want := [][]string{dump(t, tx, zones), dump(t, tx, realms), dump(t, tx, pops), dump(t, tx, items), wantInsp}
	for i, name := range []string{"serve_zone", "serve_realm_game", "serve_pop_game", "serve_item_game", "recent_inspects"} {
		if strings.Join(got[i], "\n") != strings.Join(want[i], "\n") {
			t.Fatalf("round %d: %s differs from the full refresh\n got  %v\n want %v", round, name, got[i], want[i])
		}
	}
}

// TestFreshIncrementalMatchesFullRefresh changes census counters, members,
// samples, items and inspects at random and checks after every fold that the
// serving rows equal what the old full refresh computes from the same state.
func TestFreshIncrementalMatchesFullRefresh(t *testing.T) {
	d := testkit.New(t)
	itemsTable(t, d)
	ctx := context.Background()
	rng := rand.New(rand.NewSource(7))
	const day = 86400
	base := int64(20000) * day
	editions := []string{"classic", "retail"}
	cgames := []string{"realm:us:a", "realm:us:b", "realm:eu:c", "realm:eu:d"}
	zones := []string{"Elwynn", "Durotar", "", "Tanaris"}
	for _, w := range append(append([]string{}, cgames...), zones...) {
		d.Exec(t, `INSERT INTO wc.word (w) VALUES ($1) ON CONFLICT DO NOTHING`, w)
	}
	ident := int64(0)
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := d.Pool.Exec(ctx, sql, args...); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}
	mutate := func() {
		e := editions[rng.Intn(len(editions))]
		g := cgames[rng.Intn(len(cgames))]
		switch rng.Intn(11) {
		case 0, 1:
			exec(`INSERT INTO wc.census_cnt_zone_day AS t (edition, cgame, zone, level, day, n) VALUES ($1,$2,$3,$4,$5,$6)
				ON CONFLICT ON CONSTRAINT census_cnt_zone_day_k DO UPDATE SET n = t.n + excluded.n`,
				e, g, zones[rng.Intn(len(zones))], int64(rng.Intn(3)+58), base/day-int64(rng.Intn(40)), int64(rng.Intn(5)))
		case 2:
			exec(`DELETE FROM wc.census_cnt_zone_day WHERE ctid = (SELECT ctid FROM wc.census_cnt_zone_day WHERE edition=$1 AND cgame=$2 LIMIT 1)`, e, g)
		case 3:
			exec(`INSERT INTO wc.census_latest AS t (edition, cgame, latest) VALUES ($1,$2,$3)
				ON CONFLICT (edition, cgame) DO UPDATE SET latest = excluded.latest`, e, g, base-int64(rng.Intn(5))*day+int64(rng.Intn(day)))
		case 4:
			// The census consumer writes a member and its last-seen day bucket together.
			ident++
			seen := base - int64(rng.Intn(36))*day + int64(rng.Intn(day))
			lvl := int64(rng.Intn(3) + 58)
			z := zones[rng.Intn(len(zones))]
			exec(`INSERT INTO wc.census_member_s (identity, last_seen, pg, game, cgame, zone, level, counted, edition, character_key)
				SELECT $1::bigint, $2::bigint, w.id, w.id, w.id, zw.id, $5::int, true, $3::text, 'k'||$1::bigint FROM wc.word w, wc.word zw WHERE w.w = $4 AND zw.w = $6`,
				ident, seen, e, g, lvl, z)
			exec(`INSERT INTO wc.census_cnt_zone_day AS t (edition, cgame, zone, level, day, n) VALUES ($1,$2,$3,$4,$5,1)
				ON CONFLICT ON CONSTRAINT census_cnt_zone_day_k DO UPDATE SET n = t.n + 1`, e, g, z, lvl, seen/day)
		case 5:
			exec(`INSERT INTO wc.census_cnt_combo AS t (edition, cgame, race, cf, n) VALUES ($1,$2,'Orc','WARRIOR',$3)
				ON CONFLICT ON CONSTRAINT census_cnt_combo_k DO UPDATE SET n = excluded.n`, e, g, int64(rng.Intn(2)))
		case 6:
			exec(`INSERT INTO wc.census_cnt_guild AS t (edition, cgame, guild, n) VALUES ($1,$2,'G',$3)
				ON CONFLICT ON CONSTRAINT census_cnt_guild_k DO UPDATE SET n = excluded.n`, e, g, int64(rng.Intn(2)))
		case 7:
			raw := fmt.Sprintf("raw%d", rng.Intn(4))
			exec(`INSERT INTO marketlens_import.datasets (game, source_game) VALUES ($1,$2)
				ON CONFLICT (game) DO UPDATE SET source_game = excluded.source_game`, raw, e)
			exec(`INSERT INTO marketlens_import.pop_samples (game, t) VALUES ($1,$2) ON CONFLICT DO NOTHING`, raw, base+int64(rng.Intn(1000)))
		case 8:
			exec(`DELETE FROM marketlens_import.pop_samples WHERE ctid = (SELECT ctid FROM marketlens_import.pop_samples ORDER BY random() LIMIT 1)`)
		case 9:
			ig := fmt.Sprintf("items%d", rng.Intn(3))
			if rng.Intn(3) == 0 {
				exec(`DELETE FROM marketlens_import.items WHERE ctid = (SELECT ctid FROM marketlens_import.items WHERE game = $1 LIMIT 1)`, ig)
			} else {
				exec(`INSERT INTO marketlens_import.items (game, id, updated_at) VALUES ($1,$2,$3)
					ON CONFLICT (game, id) DO UPDATE SET updated_at = excluded.updated_at`,
					ig, int64(rng.Intn(50)), fmt.Sprintf("2026-12-%02d", rng.Intn(28)+1))
			}
		case 10:
			exec(`INSERT INTO marketlens_import.character_inspects
				(source_game, guid, captured_at, raw_name, name, class_file, schema_version, match_status, collector, nodes_json, raw_json)
				VALUES ($1, $2, $3, 'n', 'n', 'WARRIOR', 1, 'matched', 'test', '[]', '{}') ON CONFLICT DO NOTHING`,
				e, fmt.Sprintf("g%d", rng.Intn(20)), base-int64(rng.Intn(30))*day)
		}
	}
	for round := 0; round < 12; round++ {
		for i := 0; i < 40; i++ {
			mutate()
		}
		runFresh(t, d)
		compareFull(t, d, round)
	}
	var left int
	if err := d.Pool.QueryRow(ctx, `SELECT count(*) FROM wc.serve_fresh_change`).Scan(&left); err != nil || left != 0 {
		t.Fatalf("change log not drained: %d (%v)", left, err)
	}
	// A run with nothing changed writes no serving row.
	if n := runFresh(t, d); n != 0 {
		t.Fatalf("idle run wrote %d rows", n)
	}
}

// TestFreshItemBootstrapSnapshot: item changes logged before the one-time
// bootstrap are counted once.
func TestFreshItemBootstrapSnapshot(t *testing.T) {
	d := testkit.New(t)
	itemsTable(t, d)
	d.Exec(t, `INSERT INTO marketlens_import.items (game, id, updated_at) SELECT 'g', i, '2026-12-01' FROM generate_series(1, 30) i`)
	d.Exec(t, `DELETE FROM marketlens_import.items WHERE id <= 5`)
	runFresh(t, d)
	d.Exec(t, `INSERT INTO marketlens_import.items (game, id, updated_at) VALUES ('g', 100, '2026-12-09')`)
	runFresh(t, d)
	var n int
	var at string
	if err := d.Pool.QueryRow(context.Background(), `SELECT n, updated_at FROM wc.serve_item_game WHERE game = 'g'`).Scan(&n, &at); err != nil {
		t.Fatal(err)
	}
	if n != 26 || at != "2026-12-09" {
		t.Fatalf("items n=%d updated_at=%s, want 26 2026-12-09", n, at)
	}
}

// TestFreshItemBootstrapResumes: a bootstrap stopped after some games keeps
// their counts, finishes the rest, and folds changes made in between once.
func TestFreshItemBootstrapResumes(t *testing.T) {
	d := testkit.New(t)
	itemsTable(t, d)
	for _, g := range []string{"a", "b", "c"} {
		d.Exec(t, `INSERT INTO marketlens_import.items (game, id, updated_at) SELECT $1, i, '2026-12-01' FROM generate_series(1, 10) i`, g)
	}
	// A previous run finished game a only.
	d.Exec(t, `INSERT INTO wc.serve_item_game (game, updated_at, n) VALUES ('a', '2026-12-01', 10)`)
	d.Exec(t, `DELETE FROM wc.serve_fresh_change WHERE kind = 'items' AND game = 'a'`)
	d.Exec(t, `INSERT INTO wc.serve_fresh_state (name) VALUES ('items:a')`)
	// Changes while it was paused, and a game that no longer has items.
	d.Exec(t, `INSERT INTO marketlens_import.items (game, id, updated_at) VALUES ('a', 11, '2026-12-05'), ('b', 11, '2026-12-06')`)
	d.Exec(t, `DELETE FROM marketlens_import.items WHERE game = 'c' AND id <= 3`)
	d.Exec(t, `INSERT INTO wc.serve_item_game (game, updated_at, n) VALUES ('gone', '2026-01-01', 4)`)
	runFresh(t, d)
	got := map[string]string{}
	rows, err := d.Pool.Query(context.Background(), `SELECT game, n || ' ' || updated_at FROM wc.serve_item_game`)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var g, v string
		if err := rows.Scan(&g, &v); err != nil {
			t.Fatal(err)
		}
		got[g] = v
	}
	rows.Close()
	want := map[string]string{"a": "11 2026-12-05", "b": "11 2026-12-06", "c": "7 2026-12-01"}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("items %v, want %v", got, want)
	}
	var left int
	if err := d.Pool.QueryRow(context.Background(), `SELECT (SELECT count(*) FROM wc.serve_fresh_change WHERE kind = 'items')
		+ (SELECT count(*) FROM wc.serve_fresh_state WHERE name LIKE 'items:%')`).Scan(&left); err != nil || left != 0 {
		t.Fatalf("leftover bootstrap rows %d (%v)", left, err)
	}
}

// TestFreshRollbackSQL: deploy/rollback-serve-fresh.sql removes every 3012
// object and restores the 3011 input-event triggers; 3012 then re-applies.
func TestFreshRollbackSQL(t *testing.T) {
	d := testkit.New(t)
	itemsTable(t, d)
	ctx := context.Background()
	read := func(name string) string {
		b, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	state := func() string {
		var s string
		if err := d.Pool.QueryRow(ctx, `SELECT coalesce(string_agg(c.relname || '.' || t.tgname, ' ' ORDER BY c.relname, t.tgname), '')
			FROM pg_trigger t JOIN pg_class c ON c.oid = t.tgrelid
			WHERE NOT t.tgisinternal AND (t.tgname LIKE 'serve_fresh_%' OR t.tgname LIKE 'job_input_%')`).Scan(&s); err != nil {
			t.Fatal(err)
		}
		return s
	}
	applied := state()
	d.Exec(t, read("../../../deploy/rollback-serve-fresh.sql"))
	rolled := state()
	if strings.Contains(rolled, "serve_fresh") || !strings.Contains(rolled, "items.job_input_ins") || !strings.Contains(rolled, "census_member_s.job_input_upd") {
		t.Fatalf("after rollback: %s", rolled)
	}
	var objs int
	if err := d.Pool.QueryRow(ctx, `SELECT (SELECT count(*) FROM pg_proc WHERE proname LIKE 'serve_%_apply' OR proname LIKE 'serve_fresh_%')
		+ (SELECT count(*) FROM pg_class WHERE relname IN ('serve_fresh_change', 'serve_fresh_state'))
		+ (SELECT count(*) FROM wc.schema_migrations WHERE version = 3012)`).Scan(&objs); err != nil || objs != 0 {
		t.Fatalf("3012 objects left: %d (%v)", objs, err)
	}
	d.Exec(t, read("../../../db/migrations/3012_serve_fresh_incremental.sql"))
	if again := state(); again != applied {
		t.Fatalf("re-applied triggers differ\n got  %s\n want %s", again, applied)
	}
	runFresh(t, d)
}

// TestFreshItemBootstrapEveryGame: with hundreds of games (enough for hashed
// plans, where row order is not index order) every game is counted exactly.
func TestFreshItemBootstrapEveryGame(t *testing.T) {
	d := testkit.New(t)
	itemsTable(t, d)
	d.Exec(t, `INSERT INTO marketlens_import.items (game, id, updated_at)
		SELECT 'realm:us:retail:' || md5(g::text), i, '2026-12-01' FROM generate_series(1, 400) g, generate_series(1, (g % 7) * 40 + 1) i`)
	d.Exec(t, `ANALYZE marketlens_import.items`)
	// Finished games from an earlier run, as hash anti-join input.
	d.Exec(t, `INSERT INTO wc.serve_fresh_state (name) SELECT 'items:x' || g FROM generate_series(1, 3000) g`)
	d.Exec(t, `ANALYZE wc.serve_fresh_state`)
	runFresh(t, d)
	var games, total, wantGames, wantTotal int
	if err := d.Pool.QueryRow(context.Background(), `SELECT (SELECT count(*) FROM wc.serve_item_game), (SELECT coalesce(sum(n), 0) FROM wc.serve_item_game),
		(SELECT count(DISTINCT game) FROM marketlens_import.items), (SELECT count(*) FROM marketlens_import.items)`).Scan(&games, &total, &wantGames, &wantTotal); err != nil {
		t.Fatal(err)
	}
	if games != wantGames || total != wantTotal {
		t.Fatalf("serve_item_game %d games / %d items, want %d / %d", games, total, wantGames, wantTotal)
	}
}
