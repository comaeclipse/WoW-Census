package store

import (
	"context"
	"sort"
	"strings"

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
	// No ORDER BY: a sort under the database collation spilled to temp files on
	// every request. Go's string order is byte order, the same as COLLATE "C".
	rows, err := s.db.Query(ctx, `SELECT cgame, race, cf, n
		FROM wc.census_cnt_combo WHERE edition = $1 AND n <> 0`, source)
	type combo struct {
		cgame    string
		race, cf *string
		n        int64
	}
	got, err := collect(rows, err, func(r pgx.Rows) (combo, error) {
		var x combo
		return x, r.Scan(&x.cgame, &x.race, &x.cf, &x.n)
	})
	if err != nil {
		return nil, err
	}
	sort.Slice(got, func(i, j int) bool {
		a, b := got[i], got[j]
		if a.cgame != b.cgame {
			return a.cgame < b.cgame
		}
		if c := cmpNullsFirst(a.race, b.race); c != 0 {
			return c < 0
		}
		return cmpNullsFirst(a.cf, b.cf) < 0
	})
	out := make([]ComboRow, len(got))
	for i, x := range got {
		out[i] = ComboRow{CGame: x.cgame, Race: deref(x.race), ClassFile: deref(x.cf), N: x.n}
	}
	return out, nil
}

// cmpNullsFirst orders nullable text like COLLATE "C" NULLS FIRST.
func cmpNullsFirst(a, b *string) int {
	switch {
	case a == nil && b == nil:
		return 0
	case a == nil:
		return -1
	case b == nil:
		return 1
	}
	return strings.Compare(*a, *b)
}

func deref(p *string) string {
	if p == nil {
		return ""
	}
	return *p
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
	// All-time counts per (collection, race) equal census_cnt_combo summed
	// over class, so only the window's days are read from the day counters,
	// one indexed probe per pair. Edge rows on each cut's day come from one
	// probe per collection covering both windows.
	rows, err := s.db.Query(ctx, `WITH m AS (
			SELECT cgame, latest - $2 AS wcut, latest - $3 AS dcut
			FROM wc.census_latest WHERE edition = $1
		),
		all_c AS (
			SELECT c.cgame, c.race, sum(c.n) AS all_count
			FROM wc.census_cnt_combo c JOIN m ON m.cgame = c.cgame
			WHERE c.edition = $1 AND c.race IS NOT NULL
			GROUP BY c.cgame, c.race
		),
		recent AS (
			SELECT a.cgame, a.race, x.wk, x.dy FROM all_c a JOIN m ON m.cgame = a.cgame
			CROSS JOIN LATERAL (
				SELECT sum(r.n) AS wk, sum(r.n) FILTER (WHERE r.day > m.dcut / 86400) AS dy
				FROM wc.census_cnt_race_day r
				WHERE r.edition = $1 AND r.cgame = a.cgame AND r.race = a.race AND r.day > m.wcut / 86400
			) x
		),
		edge AS (
			SELECT w.w AS cgame, wr.w AS race, x.wk, x.dy FROM m
			JOIN wc.word w ON w.w = m.cgame
			CROSS JOIN LATERAL (
				SELECT race,
					count(*) FILTER (WHERE last_seen >= m.wcut AND last_seen < (m.wcut / 86400 + 1) * 86400) AS wk,
					count(*) FILTER (WHERE last_seen >= m.dcut AND last_seen < (m.dcut / 86400 + 1) * 86400) AS dy
				FROM wc.census_member_s
				WHERE edition = $1 AND cgame = w.id AND counted AND race IS NOT NULL
				  AND ((last_seen >= m.wcut AND last_seen < (m.wcut / 86400 + 1) * 86400)
				    OR (last_seen >= m.dcut AND last_seen < (m.dcut / 86400 + 1) * 86400))
				GROUP BY race
			) x
			JOIN wc.word wr ON wr.id = x.race
		)
		SELECT a.cgame, a.race, a.all_count::bigint,
			(coalesce(r.wk, 0) + coalesce(e.wk, 0))::bigint, (coalesce(r.dy, 0) + coalesce(e.dy, 0))::bigint
		FROM all_c a
		LEFT JOIN recent r ON r.cgame = a.cgame AND r.race = a.race
		LEFT JOIN edge e ON e.cgame = a.cgame AND e.race = a.race
		ORDER BY a.cgame COLLATE "C", a.race COLLATE "C"`, source, censusWeek, censusDay)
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
	// wc.census_realm_rows joins on IS NOT DISTINCT FROM, which PostgreSQL can
	// only evaluate as a filter: a merge join that checked millions of pairs and
	// sorted under the database collation spilled to temp files on every request.
	// Both counter tables are read by edition without ORDER BY, joined here on
	// the exact key (NULL matches only NULL) and sorted in byte order, which is
	// COLLATE "C".
	type key struct {
		game, realm            string
		region, race, cf       string
		noRegion, noRace, noCf bool
	}
	mk := func(game, realm string, region, race, cf *string) key {
		return key{game, realm, deref(region), deref(race), deref(cf), region == nil, race == nil, cf == nil}
	}
	rows, err := s.db.Query(ctx, `SELECT game, realm, region, race, cf, week_count, day_count
		FROM wc.read_realm($1)`, source)
	if err != nil {
		return nil, err
	}
	recent := map[key][2]int64{}
	for rows.Next() {
		var g, r string
		var reg, race, cf *string
		var w, d int64
		if err := rows.Scan(&g, &r, &reg, &race, &cf, &w, &d); err != nil {
			rows.Close()
			return nil, err
		}
		recent[mk(g, r, reg, race, cf)] = [2]int64{w, d}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	type row struct {
		RealmRow
		race, cf *string
	}
	rows, err = s.db.Query(ctx, `SELECT game, realm, region, race, cf, n
		FROM wc.census_cnt_realm WHERE edition = $1`, source)
	got, err := collect(rows, err, func(r pgx.Rows) (row, error) {
		var x row
		if err := r.Scan(&x.Game, &x.Realm, &x.Region, &x.race, &x.cf, &x.N); err != nil {
			return x, err
		}
		wd := recent[mk(x.Game, x.Realm, x.Region, x.race, x.cf)]
		x.Week, x.Day = wd[0], wd[1]
		x.Race, x.ClassFile = deref(x.race), deref(x.cf)
		return x, nil
	})
	if err != nil {
		return nil, err
	}
	sort.Slice(got, func(i, j int) bool {
		a, b := got[i], got[j]
		if a.Game != b.Game {
			return a.Game < b.Game
		}
		if a.Realm != b.Realm {
			return a.Realm < b.Realm
		}
		if c := cmpNullsFirst(a.Region, b.Region); c != 0 {
			return c < 0
		}
		if c := cmpNullsFirst(a.race, b.race); c != 0 {
			return c < 0
		}
		return cmpNullsFirst(a.cf, b.cf) < 0
	})
	out := make([]RealmRow, len(got))
	for i := range got {
		out[i] = got[i].RealmRow
	}
	return out, nil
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
