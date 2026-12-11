package store

import (
	"context"

	"github.com/jackc/pgx/v5"
)

// Census statistics are Claude's running counts. The pages read those rows.
// They do not read marketlens_import.census_* and they do not recount members.
//
// Race windows follow Rollups() in internal/worker/census: whole days after the
// cutoff day, plus the cutoff day itself from wc.census_member (the
// census_member_seen index) for last_seen at or after the cutoff.

const (
	censusWeek = 7 * 86400
	censusDay  = 86400
	censusZone = 30 * 86400
)

func (s *Store) CensusCombos(ctx context.Context, source string) ([]ComboRow, error) {
	rows, err := s.db.Query(ctx, `SELECT cgame, coalesce(race,''), coalesce(cf,''), n
		FROM wc.census_cnt_combo WHERE edition = $1 AND n <> 0
		ORDER BY cgame COLLATE "C", race COLLATE "C" NULLS FIRST, cf COLLATE "C" NULLS FIRST`, source)
	return collect(rows, err, func(r pgx.Rows) (ComboRow, error) {
		var x ComboRow
		return x, r.Scan(&x.CGame, &x.Race, &x.ClassFile, &x.N)
	})
}

// FactionComboRow is one edition-wide (faction, race, class) total for the combos page.
type FactionComboRow struct {
	Faction, Race, ClassFile string
	N                        int64
}

func (s *Store) CensusFactionCombos(ctx context.Context, source string) ([]FactionComboRow, error) {
	rows, err := s.db.Query(ctx, `SELECT
			CASE WHEN cgame LIKE '%-Alliance' THEN 'Alliance' ELSE 'Horde' END AS faction,
			coalesce(race, ''), coalesce(cf, ''), sum(n)::bigint
		FROM wc.census_cnt_combo
		WHERE edition = $1 AND n <> 0 AND (cgame LIKE '%-Alliance' OR cgame LIKE '%-Horde')
		GROUP BY 1, 2, 3`, source)
	return collect(rows, err, func(r pgx.Rows) (FactionComboRow, error) {
		var x FactionComboRow
		return x, r.Scan(&x.Faction, &x.Race, &x.ClassFile, &x.N)
	})
}

func (s *Store) RaceWindows(ctx context.Context, source string) ([]RaceWindowRow, error) {
	rows, err := s.db.Query(ctx, `WITH m AS (
			SELECT cgame, latest FROM wc.census_latest WHERE edition = $1
		),
		full_days AS (
			SELECT r.cgame, r.race, sum(r.n) AS all_count,
				coalesce(sum(r.n) FILTER (WHERE r.day > (m.latest - $2) / 86400), 0) AS wk,
				coalesce(sum(r.n) FILTER (WHERE r.day > (m.latest - $3) / 86400), 0) AS dy
			FROM wc.census_cnt_race_day r
			JOIN m ON m.cgame = r.cgame
			WHERE r.edition = $1
			GROUP BY r.cgame, r.race
		),
		wk_edge AS (
			SELECT w.w AS cgame, wr.w AS race, x.n FROM (
				SELECT DISTINCT r.cgame, m.latest - $2 AS cut
				FROM wc.census_cnt_race_day r JOIN m ON m.cgame = r.cgame
				WHERE r.edition = $1
			) p
			JOIN wc.word w ON w.w = p.cgame
			CROSS JOIN LATERAL (
				SELECT race, count(*)::bigint AS n FROM wc.census_member_s
				WHERE edition = $1 AND cgame = w.id AND counted AND race IS NOT NULL
				  AND last_seen >= p.cut AND last_seen < (p.cut / 86400 + 1) * 86400
				GROUP BY race
			) x
			JOIN wc.word wr ON wr.id = x.race
		),
		dy_edge AS (
			SELECT w.w AS cgame, wr.w AS race, x.n FROM (
				SELECT DISTINCT r.cgame, m.latest - $3 AS cut
				FROM wc.census_cnt_race_day r JOIN m ON m.cgame = r.cgame
				WHERE r.edition = $1
			) p
			JOIN wc.word w ON w.w = p.cgame
			CROSS JOIN LATERAL (
				SELECT race, count(*)::bigint AS n FROM wc.census_member_s
				WHERE edition = $1 AND cgame = w.id AND counted AND race IS NOT NULL
				  AND last_seen >= p.cut AND last_seen < (p.cut / 86400 + 1) * 86400
				GROUP BY race
			) x
			JOIN wc.word wr ON wr.id = x.race
		)
		SELECT f.cgame, f.race, f.all_count::bigint,
			(f.wk + coalesce(w.n, 0))::bigint, (f.dy + coalesce(e.n, 0))::bigint
		FROM full_days f
		LEFT JOIN wk_edge w ON w.cgame = f.cgame AND w.race = f.race
		LEFT JOIN dy_edge e ON e.cgame = f.cgame AND e.race = f.race
		ORDER BY f.cgame COLLATE "C", f.race COLLATE "C"`, source, censusWeek, censusDay)
	return collect(rows, err, func(r pgx.Rows) (RaceWindowRow, error) {
		var x RaceWindowRow
		return x, r.Scan(&x.CGame, &x.Race, &x.All, &x.Week, &x.Day)
	})
}

func (s *Store) CensusZones(ctx context.Context, source string) ([]ZoneRow, error) {
	var ready bool
	err := s.db.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM wc.serve_zone)`).Scan(&ready)
	if err != nil && !missingTable(err) {
		return nil, err
	}
	if err == nil && ready {
		rows, qerr := s.db.Query(ctx, `SELECT cgame, zone, characters, avg_level, max_level
			FROM wc.serve_zone WHERE edition = $1
			ORDER BY cgame COLLATE "C", zone COLLATE "C"`, source)
		return collect(rows, qerr, func(r pgx.Rows) (ZoneRow, error) {
			var x ZoneRow
			return x, r.Scan(&x.CGame, &x.Zone, &x.Characters, &x.AvgLevel, &x.MaxLevel)
		})
	}
	rows, err := s.db.Query(ctx, `WITH m AS (
			SELECT cgame, latest FROM wc.census_latest WHERE edition = $1
		),
		parts AS (
			SELECT z.cgame, z.zone, z.level, z.n
			FROM wc.census_cnt_zone_day z
			JOIN m ON m.cgame = z.cgame
			WHERE z.edition = $1 AND z.day > (m.latest - $2) / 86400
			UNION ALL
			SELECT w.w, x.zone, x.level, x.n FROM (
				SELECT DISTINCT z.cgame, m.latest - $2 AS cut
				FROM wc.census_cnt_zone_day z JOIN m ON m.cgame = z.cgame
				WHERE z.edition = $1
			) p
			JOIN wc.word w ON w.w = p.cgame
			CROSS JOIN LATERAL (
				SELECT coalesce(nullif(btrim(wz.w), ''), 'Unknown') AS zone, m.level::bigint, count(*)::bigint AS n
				FROM wc.census_member_s m
				LEFT JOIN wc.word wz ON wz.id = m.zone
				WHERE m.edition = $1 AND m.cgame = w.id AND m.counted
				  AND m.last_seen >= p.cut AND m.last_seen < (p.cut / 86400 + 1) * 86400
				GROUP BY 1, 2
			) x
		)
		SELECT cgame, zone, sum(n)::bigint,
			coalesce(round(sum(level * n)::numeric / nullif(sum(n) FILTER (WHERE level IS NOT NULL), 0)), 0)::float8,
			coalesce(max(level), 0)::float8
		FROM parts GROUP BY cgame, zone
		ORDER BY cgame COLLATE "C", zone COLLATE "C"`, source, censusZone)
	return collect(rows, err, func(r pgx.Rows) (ZoneRow, error) {
		var x ZoneRow
		return x, r.Scan(&x.CGame, &x.Zone, &x.Characters, &x.AvgLevel, &x.MaxLevel)
	})
}

// RealmRows is wc.census_realm_rows, the realm list. Week and day counts are
// stored on the same row as the class total.
func (s *Store) RealmRows(ctx context.Context, source string) ([]RealmRow, error) {
	rows, err := s.db.Query(ctx, `SELECT game, coalesce(realm, ''), collection_region, coalesce(race, ''), coalesce(cf, ''),
			n, week_count, day_count
		FROM wc.census_realm_rows WHERE edition = $1
		ORDER BY game COLLATE "C", realm COLLATE "C", collection_region COLLATE "C" NULLS FIRST,
			race COLLATE "C" NULLS FIRST, cf COLLATE "C" NULLS FIRST`, source)
	return collect(rows, err, func(r pgx.Rows) (RealmRow, error) {
		var x RealmRow
		return x, r.Scan(&x.Game, &x.Realm, &x.Region, &x.Race, &x.ClassFile, &x.N, &x.Week, &x.Day)
	})
}

// CensusRealmSources is the collection list and newest scan time behind a realm
// count. It reads the counters and pop_samples, not census_member.
func (s *Store) CensusRealmSources(ctx context.Context, source string) ([]string, int64, error) {
	var ready bool
	if err := s.db.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM wc.serve_realm_game)`).Scan(&ready); err != nil && !missingTable(err) {
		return nil, 0, err
	} else if err == nil && ready {
		rows, err := s.db.Query(ctx, `SELECT game FROM wc.serve_realm_game WHERE edition = $1 ORDER BY game COLLATE "C"`, source)
		games, err := collect(rows, err, func(r pgx.Rows) (string, error) {
			var g string
			return g, r.Scan(&g)
		})
		if err != nil {
			return nil, 0, err
		}
		last, err := s.realmLastT(ctx, source)
		return games, last, err
	}
	rows, err := s.db.Query(ctx, `SELECT cgame FROM wc.census_cnt_combo WHERE edition = $1 AND n <> 0
		UNION SELECT cgame FROM wc.census_cnt_race_day WHERE edition = $1
		UNION SELECT cgame FROM wc.census_cnt_zone_day WHERE edition = $1
		UNION SELECT cgame FROM wc.census_cnt_guild WHERE edition = $1 AND n <> 0
		UNION SELECT game FROM wc.serve_pop_game WHERE edition = $1`, source)
	games, err := collect(rows, err, func(r pgx.Rows) (string, error) {
		var g string
		return g, r.Scan(&g)
	})
	if err != nil {
		return nil, 0, err
	}
	last, err := s.realmLastT(ctx, source)
	return games, last, err
}

func (s *Store) realmLastT(ctx context.Context, source string) (int64, error) {
	var last int64
	err := s.db.QueryRow(ctx, `SELECT coalesce(max(last_t), 0) FROM wc.serve_pop_game WHERE edition = $1`, source).Scan(&last)
	if err != nil && !missingTable(err) {
		return 0, err
	}
	if last == 0 {
		if err := s.db.QueryRow(ctx, `SELECT coalesce(max(p.t), 0)::bigint
			FROM marketlens_import.pop_samples p
			JOIN marketlens_import.datasets d ON d.game = p.game
			WHERE d.source_game = $1`, source).Scan(&last); err != nil && !missingTable(err) {
			return 0, err
		}
	}
	return last, nil
}
