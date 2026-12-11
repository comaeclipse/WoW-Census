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
			SELECT p.cgame, x.race, x.n FROM (
				SELECT DISTINCT r.cgame, m.latest - $2 AS cut
				FROM wc.census_cnt_race_day r JOIN m ON m.cgame = r.cgame
				WHERE r.edition = $1
			) p
			CROSS JOIN LATERAL (
				SELECT race, count(*)::bigint AS n FROM wc.census_member
				WHERE edition = $1 AND cgame = p.cgame AND counted AND race IS NOT NULL
				  AND last_seen >= p.cut AND last_seen < (p.cut / 86400 + 1) * 86400
				GROUP BY race
			) x
		),
		dy_edge AS (
			SELECT p.cgame, x.race, x.n FROM (
				SELECT DISTINCT r.cgame, m.latest - $3 AS cut
				FROM wc.census_cnt_race_day r JOIN m ON m.cgame = r.cgame
				WHERE r.edition = $1
			) p
			CROSS JOIN LATERAL (
				SELECT race, count(*)::bigint AS n FROM wc.census_member
				WHERE edition = $1 AND cgame = p.cgame AND counted AND race IS NOT NULL
				  AND last_seen >= p.cut AND last_seen < (p.cut / 86400 + 1) * 86400
				GROUP BY race
			) x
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
	rows, err := s.db.Query(ctx, `WITH m AS (
			SELECT cgame, latest FROM wc.census_latest WHERE edition = $1
		),
		parts AS (
			SELECT z.cgame, z.zone, z.level, z.n
			FROM wc.census_cnt_zone_day z
			JOIN m ON m.cgame = z.cgame
			WHERE z.edition = $1 AND z.day > (m.latest - $2) / 86400
			UNION ALL
			SELECT p.cgame, x.zone, x.level, x.n FROM (
				SELECT DISTINCT z.cgame, m.latest - $2 AS cut
				FROM wc.census_cnt_zone_day z JOIN m ON m.cgame = z.cgame
				WHERE z.edition = $1
			) p
			CROSS JOIN LATERAL (
				SELECT coalesce(nullif(btrim(zone), ''), 'Unknown') AS zone, level, count(*)::bigint AS n
				FROM wc.census_member
				WHERE edition = $1 AND cgame = p.cgame AND counted
				  AND last_seen >= p.cut AND last_seen < (p.cut / 86400 + 1) * 86400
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
