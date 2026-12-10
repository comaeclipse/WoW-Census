package store

import (
	"context"

	"github.com/jackc/pgx/v5"
)

// ForeverClassRollup is forever_class_profile_rollup.profiles, the stored class profile pages' data.
func (s *Store) ForeverClassRollup(ctx context.Context) ([]byte, error) {
	var raw []byte
	err := s.db.QueryRow(ctx, `SELECT profiles::text FROM marketlens_import.forever_class_profile_rollup WHERE singleton`).Scan(&raw)
	if err == pgx.ErrNoRows {
		return nil, ErrNotFound
	}
	return raw, err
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
		q := func(sql string, scan func(pgx.Rows) error) error {
			rows, err := tx.Query(ctx, sql)
			if err != nil {
				return err
			}
			defer rows.Close()
			for rows.Next() {
				if err := scan(rows); err != nil {
					return err
				}
			}
			return rows.Err()
		}
		if err := q(`SELECT race,class_file,n,median_level,coalesce(inspect_n,0),coalesce(armory_n,0) FROM marketlens_import.forever_race_profile_classes ORDER BY race,pos`, func(r pgx.Rows) error {
			var x RaceClassRow
			err := r.Scan(&x.Race, &x.ClassFile, &x.N, &x.MedianLevel, &x.InspectN, &x.ArmoryN)
			out.Classes = append(out.Classes, x)
			return err
		}); err != nil {
			return err
		}
		if err := q(`SELECT race,class_file,spec,n FROM marketlens_import.forever_race_profile_specs ORDER BY race,class_file,pos`, func(r pgx.Rows) error {
			var x RaceSpecRow
			err := r.Scan(&x.Race, &x.ClassFile, &x.Spec, &x.N)
			out.Specs = append(out.Specs, x)
			return err
		}); err != nil {
			return err
		}
		if err := q(`SELECT race,class_file,name,pct,avg_rank::float8,max_rank,coalesce(icon,''),tree FROM marketlens_import.forever_race_profile_talents ORDER BY race,class_file,pos`, func(r pgx.Rows) error {
			var x RaceTalentRow
			err := r.Scan(&x.Race, &x.ClassFile, &x.Name, &x.Pct, &x.AvgRank, &x.Max, &x.Icon, &x.Tree)
			out.Talents = append(out.Talents, x)
			return err
		}); err != nil {
			return err
		}
		if err := q(`SELECT race,class_file,tree,avg_points::float8 FROM marketlens_import.forever_race_profile_trees ORDER BY race,class_file,pos`, func(r pgx.Rows) error {
			var x RaceTreeRow
			err := r.Scan(&x.Race, &x.ClassFile, &x.Tree, &x.Avg)
			out.Trees = append(out.Trees, x)
			return err
		}); err != nil {
			return err
		}
		return q(`SELECT race,level,n FROM marketlens_import.forever_race_profile_levels ORDER BY race,level`, func(r pgx.Rows) error {
			var x RaceLevelRow
			err := r.Scan(&x.Race, &x.Level, &x.N)
			out.Levels = append(out.Levels, x)
			return err
		})
	})
	return out, err
}

// ComboRow is one census_combos row: characters of one race and class in one realm and faction.
type ComboRow struct {
	CGame, Race, ClassFile string
	N                      int64
}

func (s *Store) CensusCombos(ctx context.Context, source string) ([]ComboRow, error) {
	rows, err := s.db.Query(ctx, `SELECT cgame, coalesce(race,''), coalesce(cf,''), n FROM marketlens_import.census_combos WHERE source_game = $1`, source)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []ComboRow
	for rows.Next() {
		var r ComboRow
		if err := rows.Scan(&r.CGame, &r.Race, &r.ClassFile, &r.N); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// RecentInspectCount is Data.php recent_inspect_count(): players inspected in the 14 days before the newest inspect.
func (s *Store) RecentInspectCount(ctx context.Context, source string) (int64, error) {
	var n int64
	err := s.db.QueryRow(ctx, `SELECT count(DISTINCT guid) FROM marketlens_import.character_inspects WHERE source_game = $1
		AND captured_at >= (SELECT max(captured_at) FROM marketlens_import.character_inspects WHERE source_game = $1) - 14*86400`, source).Scan(&n)
	return n, err
}

// ZoneRow is one census_zones row: characters last seen in a zone, per realm and faction.
type ZoneRow struct {
	CGame, Zone        string
	Characters         int64
	AvgLevel, MaxLevel float64
}

func (s *Store) CensusZones(ctx context.Context, source string) ([]ZoneRow, error) {
	rows, err := s.db.Query(ctx, `SELECT cgame, zone, coalesce(characters,0), coalesce(avg_level,0)::float8, coalesce(max_level,0)::float8
		FROM marketlens_import.census_zones WHERE source_game = $1 ORDER BY cgame COLLATE "C", zone COLLATE "C"`, source)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []ZoneRow
	for rows.Next() {
		var r ZoneRow
		if err := rows.Scan(&r.CGame, &r.Zone, &r.Characters, &r.AvgLevel, &r.MaxLevel); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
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
