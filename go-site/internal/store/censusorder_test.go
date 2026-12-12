package store

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"wowcensus.io/go-site/internal/testkit"
)

// RealmRows and CensusCombos must match the old COLLATE "C" NULLS FIRST
// queries without asking PostgreSQL to sort.
func TestCensusOrderMatchesCollateC(t *testing.T) {
	d := testkit.New(t)
	ctx := context.Background()
	d.Exec(t, `INSERT INTO wc.census_cnt_realm (edition, game, realm, region, race, cf, n) VALUES
		('retail', 'realm:us:Zeta', 'Zeta', 'us', 'Human', 'WARRIOR', 3),
		('retail', 'realm:us:Zeta', 'alpha', NULL, NULL, 'MAGE', 1),
		('retail', 'realm:us:alpha', 'alpha', '', 'Human', NULL, 4),
		('retail', 'realm:eu:Ärger', 'Ärger', 'eu', 'Orc', 'HUNTER', 2),
		('classic', 'bravo', 'B', 'us', 'Orc', 'WARRIOR', 9)`)
	d.Exec(t, `INSERT INTO wc.census_realm_recent (edition, game, realm, region, race, cf, week_count, day_count) VALUES
		('retail', 'realm:us:Zeta', 'Zeta', 'us', 'Human', 'WARRIOR', 8, 2),
		('retail', 'realm:us:Zeta', 'alpha', NULL, NULL, 'MAGE', 5, 1)`)
	d.Exec(t, `INSERT INTO wc.census_cnt_combo (edition, cgame, race, cf, n) VALUES
		('retail', 'realm:us:Zeta', 'Human', 'WARRIOR', 3),
		('retail', 'realm:us:Zeta', NULL, 'MAGE', 1),
		('retail', 'realm:us:Zeta', '', 'MAGE', 6),
		('retail', 'realm:eu:Ärger', 'Orc', NULL, 2),
		('retail', 'bravo', 'Orc', 'WARRIOR', 0),
		('classic', 'bravo', 'Orc', 'WARRIOR', 9)`)

	st, err := Open(ctx, d.URL, d.URL)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(st.Close)

	rows, err := st.RealmRows(ctx, "retail")
	if err != nil {
		t.Fatal(err)
	}
	var want []string
	q, err := d.Pool.Query(ctx, `SELECT game, coalesce(realm, ''), collection_region, coalesce(race, ''), coalesce(cf, ''),
			n, week_count, day_count
		FROM wc.census_realm_rows WHERE edition = 'retail'
		ORDER BY game COLLATE "C", realm COLLATE "C", collection_region COLLATE "C" NULLS FIRST,
			race COLLATE "C" NULLS FIRST, cf COLLATE "C" NULLS FIRST`)
	if err != nil {
		t.Fatal(err)
	}
	want, err = pgx.CollectRows(q, func(r pgx.CollectableRow) (string, error) {
		var game, realm, race, cf string
		var region *string
		var n, week, day int64
		if err := r.Scan(&game, &realm, &region, &race, &cf, &n, &week, &day); err != nil {
			return "", err
		}
		return fmt.Sprintf("%s|%s|%s|%s|%s|%d|%d|%d", game, realm, str(region), race, cf, n, week, day), nil
	})
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, row := range rows {
		got = append(got, fmt.Sprintf("%s|%s|%s|%s|%s|%d|%d|%d", row.Game, row.Realm, str(row.Region), row.Race, row.ClassFile, row.N, row.Week, row.Day))
	}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("realm rows\n got %v\nwant %v", got, want)
	}
	var sawZero, sawWeek bool
	for _, row := range rows {
		if row.Game == "realm:us:alpha" && row.Week != 0 {
			t.Fatalf("realm without a recent row got week %d", row.Week)
		}
		if row.Game == "realm:us:alpha" {
			sawZero = true
		}
		if row.Game == "realm:us:Zeta" && row.Realm == "Zeta" && row.Week == 8 {
			sawWeek = true
		}
	}
	if !sawZero || !sawWeek {
		t.Fatalf("realm rows %+v", rows)
	}

	combos, err := st.CensusCombos(ctx, "retail")
	if err != nil {
		t.Fatal(err)
	}
	q, err = d.Pool.Query(ctx, `SELECT cgame, coalesce(race,''), coalesce(cf,''), n
		FROM wc.census_cnt_combo WHERE edition = 'retail' AND n <> 0
		ORDER BY cgame COLLATE "C", race COLLATE "C" NULLS FIRST, cf COLLATE "C" NULLS FIRST`)
	if err != nil {
		t.Fatal(err)
	}
	want, err = pgx.CollectRows(q, func(r pgx.CollectableRow) (string, error) {
		var g, race, cf string
		var n int64
		if err := r.Scan(&g, &race, &cf, &n); err != nil {
			return "", err
		}
		return fmt.Sprintf("%s|%s|%s|%d", g, race, cf, n), nil
	})
	if err != nil {
		t.Fatal(err)
	}
	got = nil
	for _, row := range combos {
		got = append(got, fmt.Sprintf("%s|%s|%s|%d", row.CGame, row.Race, row.ClassFile, row.N))
	}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("combos\n got %v\nwant %v", got, want)
	}
	for _, row := range combos {
		if row.N == 0 {
			t.Fatalf("zero combo included: %+v", row)
		}
	}

	plan := explain(t, d, `EXPLAIN SELECT game, realm, region, race, cf, n FROM wc.census_cnt_realm WHERE edition='retail'`)
	if strings.Contains(plan, "Sort") || strings.Contains(plan, "Merge Join") {
		t.Fatalf("realm total read is not a plain index read:\n%s", plan)
	}
}

func explain(t *testing.T, d *testkit.DB, sql string) string {
	t.Helper()
	rows, err := d.Pool.Query(context.Background(), sql)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var b strings.Builder
	for rows.Next() {
		var line string
		if err := rows.Scan(&line); err != nil {
			t.Fatal(err)
		}
		b.WriteString(line)
		b.WriteByte('\n')
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return b.String()
}

func str(p *string) string {
	if p == nil {
		return "<nil>"
	}
	return *p
}
