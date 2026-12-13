package store

import (
	"context"
	"fmt"
	"math/rand"
	"reflect"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"wowcensus.io/go-site/internal/testkit"
)

// RealmRows and CensusCombos sort in Go instead of in PostgreSQL. They must
// return exactly what the old ORDER BY ... COLLATE "C" NULLS FIRST queries did.
func TestCensusRowsMatchCollateCOrder(t *testing.T) {
	d := testkit.New(t)
	ctx := context.Background()
	r := rand.New(rand.NewSource(5))
	pick := func(vals ...string) string { return vals[r.Intn(len(vals))] }
	lit := func(v string) string {
		if v == "NULL" {
			return v
		}
		return "'" + v + "'"
	}
	games := []string{"realm:us:Zeta", "realm:us:alpha", "realm:eu:Ärger", "Bravo-Alliance", "bravo-Horde"}
	opt := []string{"NULL", "", "Human", "human", "Orc", "Été", "NightElf"}
	var realm, recent, combo []string
	for i := 0; i < 600; i++ {
		ed := pick("retail", "classic")
		g, rl := pick(games...), pick("Zeta", "alpha", "Ärger", "B")
		reg, race, cf := pick("NULL", "", "us", "EU"), pick(opt...), pick(opt...)
		realm = append(realm, fmt.Sprintf("('%s','%s','%s',%s,%s,%s,%d)", ed, g, rl, lit(reg), lit(race), lit(cf), r.Intn(9)))
		if r.Intn(2) == 0 {
			recent = append(recent, fmt.Sprintf("('%s','%s','%s',%s,%s,%s,%d,%d)", ed, g, rl, lit(reg), lit(race), lit(cf), r.Intn(9), r.Intn(9)))
		}
		combo = append(combo, fmt.Sprintf("('%s','%s',%s,%s,%d)", ed, g, lit(race), lit(cf), r.Intn(3)))
	}
	d.Exec(t, `INSERT INTO wc.census_cnt_realm (edition, game, realm, region, race, cf, n) VALUES `+strings.Join(realm, ",")+` ON CONFLICT DO NOTHING`)
	d.Exec(t, `INSERT INTO wc.census_realm_recent (edition, game, realm, region, race, cf, week_count, day_count) VALUES `+strings.Join(recent, ",")+` ON CONFLICT DO NOTHING`)
	d.Exec(t, `INSERT INTO wc.census_cnt_combo (edition, cgame, race, cf, n) VALUES `+strings.Join(combo, ",")+` ON CONFLICT DO NOTHING`)

	s := &Store{db: d.Pool, site: d.Pool}
	for _, ed := range []string{"retail", "classic", "none"} {
		rows, err := d.Pool.Query(ctx, `SELECT game, coalesce(realm, ''), collection_region, coalesce(race, ''), coalesce(cf, ''),
				n, week_count, day_count
			FROM wc.census_realm_rows WHERE edition = $1
			ORDER BY game COLLATE "C", realm COLLATE "C", collection_region COLLATE "C" NULLS FIRST,
				race COLLATE "C" NULLS FIRST, cf COLLATE "C" NULLS FIRST`, ed)
		want, err := collect(rows, err, func(r pgx.Rows) (RealmRow, error) {
			var x RealmRow
			return x, r.Scan(&x.Game, &x.Realm, &x.Region, &x.Race, &x.ClassFile, &x.N, &x.Week, &x.Day)
		})
		if err != nil {
			t.Fatal(err)
		}
		got, err := s.RealmRows(ctx, ed)
		if err != nil {
			t.Fatal(err)
		}
		if len(want) != len(got) || (len(want) > 0 && !reflect.DeepEqual(want, got)) {
			t.Fatalf("%s realm rows: want %d, got %d", ed, len(want), len(got))
		}
		if ed != "none" && len(want) < 100 {
			t.Fatalf("%s: only %d realm rows", ed, len(want))
		}

		rows, err = d.Pool.Query(ctx, `SELECT cgame, coalesce(race,''), coalesce(cf,''), n
			FROM wc.census_cnt_combo WHERE edition = $1 AND n <> 0
			ORDER BY cgame COLLATE "C", race COLLATE "C" NULLS FIRST, cf COLLATE "C" NULLS FIRST`, ed)
		wantC, err := collect(rows, err, func(r pgx.Rows) (ComboRow, error) {
			var x ComboRow
			return x, r.Scan(&x.CGame, &x.Race, &x.ClassFile, &x.N)
		})
		if err != nil {
			t.Fatal(err)
		}
		gotC, err := s.CensusCombos(ctx, ed)
		if err != nil {
			t.Fatal(err)
		}
		if len(wantC) != len(gotC) || (len(wantC) > 0 && !reflect.DeepEqual(wantC, gotC)) {
			t.Fatalf("%s combos: want %v\ngot %v", ed, wantC, gotC)
		}
	}
}

func TestSavedItemNamesReadsServingTable(t *testing.T) {
	d := testkit.New(t)
	d.Exec(t, `INSERT INTO wc_serve.saved_item_name VALUES ('retail', 2589, 'realm:us:A', 5, 'Linen Cloth'), ('classic', 2589, 'B', 1, 'Linen')`)
	s := &Store{db: d.Pool, site: d.Pool}
	got, err := s.SavedItemNames(context.Background(), "retail")
	if err != nil || len(got) != 1 || got[2589] != "Linen Cloth" {
		t.Fatalf("%v %v", got, err)
	}
}
