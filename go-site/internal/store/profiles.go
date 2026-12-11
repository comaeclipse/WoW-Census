package store

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/jackc/pgx/v5"
)

// ForeverClassRollup is the class profile document the forever class pages used
// to read from forever_class_profile_rollup. It is built from wc_serve.profile_*,
// which serve_class_race keeps current.
func (s *Store) ForeverClassRollup(ctx context.Context) ([]byte, error) {
	type talent struct {
		Name    string  `json:"name"`
		Icon    string  `json:"icon"`
		Max     int     `json:"max"`
		N       int     `json:"n"`
		Pct     int     `json:"pct"`
		AvgRank float64 `json:"avgRank"`
	}
	type tree struct {
		Tree    string   `json:"tree"`
		N       int      `json:"n"`
		MedLv   *int     `json:"medLv,omitempty"`
		Talents []talent `json:"talents"`
	}
	type sources struct {
		Inspect int `json:"inspect"`
		Armory  int `json:"armory"`
	}
	type class struct {
		N       int     `json:"n"`
		Trees   []tree  `json:"trees"`
		Hybrid  int     `json:"hybrid"`
		Unknown int     `json:"unknown"`
		Sources sources `json:"sources"`
	}
	out := map[string]*class{}
	err := s.readOnly(ctx, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `SELECT class_file, tree, provenance, sum(n)::int
			FROM wc_serve.profile_build
			WHERE edition = 'forever' AND class_file <> ''
			GROUP BY 1, 2, 3`)
		if err != nil {
			return err
		}
		defer rows.Close()
		type treeKey struct{ cf, tree string }
		trees := map[treeKey]*tree{}
		var order []treeKey
		for rows.Next() {
			var cf, tr, prov string
			var n int
			if err := rows.Scan(&cf, &tr, &prov, &n); err != nil {
				return err
			}
			c := out[cf]
			if c == nil {
				c = &class{}
				out[cf] = c
			}
			c.N += n
			if prov == "armory" {
				c.Sources.Armory += n
			} else {
				c.Sources.Inspect += n
			}
			switch tr {
			case "", "unknown":
				c.Unknown += n
			case "hybrid":
				c.Hybrid += n
			default:
				k := treeKey{cf, tr}
				if trees[k] == nil {
					trees[k] = &tree{Tree: tr, Talents: []talent{}}
					order = append(order, k)
				}
				trees[k].N += n
			}
		}
		if err := rows.Err(); err != nil {
			return err
		}
		rows.Close()
		med, err := medianLevel(ctx, tx, `SELECT class_file, tree, level, sum(n)::int
			FROM wc_serve.profile_level
			WHERE edition = 'forever' AND class_file <> '' AND tree <> ''
			GROUP BY 1, 2, 3 ORDER BY 1, 2, 3`)
		if err != nil {
			return err
		}
		for k, t := range trees {
			if lv, ok := med[k.cf+"\t"+k.tree]; ok {
				t.MedLv = &lv
			}
		}
		trows, err := tx.Query(ctx, `SELECT class_file, tree, name, coalesce(max(icon), ''), max(max_rank),
				sum(n)::int, coalesce(sum(rank_sum), 0)::float8
			FROM wc_serve.profile_talent
			WHERE edition = 'forever' AND NOT spec_only AND name <> ''
			GROUP BY 1, 2, 3 ORDER BY 1, 2, sum(n) DESC, 3`)
		if err != nil {
			return err
		}
		defer trows.Close()
		for trows.Next() {
			var cf, tr, name, icon string
			var maxR, n int
			var rankSum float64
			if err := trows.Scan(&cf, &tr, &name, &icon, &maxR, &n, &rankSum); err != nil {
				return err
			}
			t := trees[treeKey{cf, tr}]
			if t == nil {
				continue
			}
			avg := 0.0
			if n > 0 {
				avg = rankSum / float64(n)
			}
			pct := 0
			if t.N > 0 {
				pct = n * 100 / t.N
			}
			t.Talents = append(t.Talents, talent{Name: name, Icon: icon, Max: maxR, N: n, Pct: pct, AvgRank: avg})
		}
		if err := trows.Err(); err != nil {
			return err
		}
		for _, k := range order {
			out[k.cf].Trees = append(out[k.cf].Trees, *trees[k])
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	if len(out) == 0 {
		return nil, ErrNotFound
	}
	return json.Marshal(out)
}

// medianLevel returns the level at which the cumulative count reaches half, keyed by "a\tb".
func medianLevel(ctx context.Context, tx pgx.Tx, q string) (map[string]int, error) {
	rows, err := tx.Query(ctx, q)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	type bin struct {
		level, n int
	}
	groups := map[string][]bin{}
	var order []string
	for rows.Next() {
		var a, b string
		var level, n int
		if err := rows.Scan(&a, &b, &level, &n); err != nil {
			return nil, err
		}
		k := a + "\t" + b
		if _, ok := groups[k]; !ok {
			order = append(order, k)
		}
		groups[k] = append(groups[k], bin{level, n})
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	out := map[string]int{}
	for _, k := range order {
		total := 0
		for _, b := range groups[k] {
			total += b.n
		}
		run := 0
		for _, b := range groups[k] {
			run += b.n
			if run*2 >= total {
				out[k] = b.level
				break
			}
		}
	}
	return out, nil
}

type RaceClassRow struct {
	Race, ClassFile string
	N               int
	MedianLevel     *int
	InspectN        int
	ArmoryN         int
}
type RaceSpecRow struct {
	Race, ClassFile, Spec string
	N                     int
}
type RaceTalentRow struct {
	Race, ClassFile, Name, Icon, Tree string
	Pct, Max                          int
	AvgRank                           float64
}
type RaceTreeRow struct {
	Race, ClassFile, Tree string
	Avg                   float64
}
type RaceLevelRow struct {
	Race     string
	Level, N int
}

// ForeverRaceTables is the forever_race_profile_* tables (build-forever-race-profiles.php).
type ForeverRaceTables struct {
	Classes []RaceClassRow
	Specs   []RaceSpecRow
	Talents []RaceTalentRow
	Trees   []RaceTreeRow
	Levels  []RaceLevelRow
}

func (s *Store) ForeverRaceProfileTables(ctx context.Context) (*ForeverRaceTables, error) {
	out := &ForeverRaceTables{}
	err := s.readOnly(ctx, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `SELECT race, class_file, sum(n)::int,
				coalesce(sum(n) FILTER (WHERE provenance = 'inspect'), 0)::int,
				coalesce(sum(n) FILTER (WHERE provenance = 'armory'), 0)::int
			FROM wc_serve.profile_build
			WHERE edition = 'forever' AND class_file <> ''
			GROUP BY 1, 2 ORDER BY 1, sum(n) DESC, 2`)
		if err != nil {
			return err
		}
		classN := map[string]int{}
		for rows.Next() {
			var x RaceClassRow
			if err := rows.Scan(&x.Race, &x.ClassFile, &x.N, &x.InspectN, &x.ArmoryN); err != nil {
				rows.Close()
				return err
			}
			out.Classes = append(out.Classes, x)
			classN[x.Race+"\t"+x.ClassFile] = x.N
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return err
		}
		rows.Close()
		med, err := medianLevel(ctx, tx, `SELECT race, class_file, level, sum(n)::int
			FROM wc_serve.profile_level
			WHERE edition = 'forever' AND class_file <> ''
			GROUP BY 1, 2, 3 ORDER BY 1, 2, 3`)
		if err != nil {
			return err
		}
		for i := range out.Classes {
			if lv, ok := med[out.Classes[i].Race+"\t"+out.Classes[i].ClassFile]; ok {
				out.Classes[i].MedianLevel = &lv
			}
		}
		rows, err = tx.Query(ctx, `SELECT race, class_file, tree, sum(n)::int
			FROM wc_serve.profile_build
			WHERE edition = 'forever' AND class_file <> '' AND tree NOT IN ('', 'hybrid', 'unknown')
			GROUP BY 1, 2, 3 ORDER BY 1, 2, sum(n) DESC, 3`)
		if err != nil {
			return err
		}
		for rows.Next() {
			var x RaceSpecRow
			if err := rows.Scan(&x.Race, &x.ClassFile, &x.Spec, &x.N); err != nil {
				rows.Close()
				return err
			}
			out.Specs = append(out.Specs, x)
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return err
		}
		rows.Close()
		rows, err = tx.Query(ctx, `SELECT race, class_file, name, sum(n)::int,
				CASE WHEN sum(n) > 0 THEN sum(rank_sum)::float8 / sum(n) ELSE 0 END,
				max(max_rank), coalesce(max(icon), ''), tree
			FROM wc_serve.profile_talent
			WHERE edition = 'forever' AND NOT spec_only AND name <> ''
			GROUP BY race, class_file, tree, name
			ORDER BY race, class_file, sum(n) DESC, name`)
		if err != nil {
			return err
		}
		for rows.Next() {
			var x RaceTalentRow
			var n int
			if err := rows.Scan(&x.Race, &x.ClassFile, &x.Name, &n, &x.AvgRank, &x.Max, &x.Icon, &x.Tree); err != nil {
				rows.Close()
				return err
			}
			if total := classN[x.Race+"\t"+x.ClassFile]; total > 0 {
				x.Pct = n * 100 / total
			}
			out.Talents = append(out.Talents, x)
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return err
		}
		rows.Close()
		rows, err = tx.Query(ctx, `SELECT p.race, p.class_file, p.tree,
				CASE WHEN b.n > 0 THEN p.points::float8 / b.n ELSE 0 END
			FROM wc_serve.profile_points p
			JOIN (
				SELECT race, class_file, tree, sum(n) AS n FROM wc_serve.profile_build
				WHERE edition = 'forever' AND class_file <> '' GROUP BY 1, 2, 3
			) b USING (race, class_file, tree)
			WHERE p.edition = 'forever'
			ORDER BY p.race, p.class_file, p.tree`)
		if err != nil {
			return err
		}
		for rows.Next() {
			var x RaceTreeRow
			if err := rows.Scan(&x.Race, &x.ClassFile, &x.Tree, &x.Avg); err != nil {
				rows.Close()
				return err
			}
			out.Trees = append(out.Trees, x)
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return err
		}
		rows.Close()
		rows, err = tx.Query(ctx, `SELECT race, level, sum(n)::int FROM wc_serve.profile_level
			WHERE edition = 'forever' AND class_file = '' AND tree = ''
			GROUP BY 1, 2 ORDER BY 1, 2`)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var x RaceLevelRow
			if err := rows.Scan(&x.Race, &x.Level, &x.N); err != nil {
				return err
			}
			out.Levels = append(out.Levels, x)
		}
		return rows.Err()
	})
	return out, err
}

// ComboRow is one census_combos row: characters of one race and class in one realm and faction.
type ComboRow struct {
	CGame, Race, ClassFile string
	N                      int64
}

// RecentInspectCount is Data.php recent_inspect_count(): players inspected in the 14 days before the newest inspect.
// Reads the precomputed column in wc.serve_source_fresh when populated.
func (s *Store) RecentInspectCount(ctx context.Context, source string) (int64, error) {
	var cached *int64
	err := s.db.QueryRow(ctx, `SELECT recent_inspects FROM wc.serve_source_fresh WHERE edition = $1`, source).Scan(&cached)
	if err == nil && cached != nil {
		return *cached, nil
	}
	if err != nil && !errors.Is(err, pgx.ErrNoRows) && !missingTable(err) {
		return 0, err
	}
	var n int64
	err = s.db.QueryRow(ctx, `SELECT count(DISTINCT guid) FROM marketlens_import.character_inspects WHERE source_game = $1
		AND captured_at >= (SELECT max(captured_at) FROM marketlens_import.character_inspects WHERE source_game = $1) - 14*86400`, source).Scan(&n)
	return n, err
}

// ZoneRow is one census_zones row: characters last seen in a zone, per realm and faction.
type ZoneRow struct {
	CGame, Zone        string
	Characters         int64
	AvgLevel, MaxLevel float64
}

// CensusLastT is load_census()'s lastT: the newest population sample of the edition, in seconds.
func (s *Store) CensusLastT(ctx context.Context, source string) (int64, error) {
	var t *int64
	err := s.db.QueryRow(ctx, `SELECT max(p.t)::bigint FROM marketlens_import.pop_samples p JOIN marketlens_import.datasets d ON d.game = p.game
		WHERE d.source_game = $1`, source).Scan(&t)
	if t == nil {
		return 0, err
	}
	return *t, err
}
