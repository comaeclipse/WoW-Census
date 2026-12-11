package store

import (
	"context"
	"errors"
	"sort"
	"time"

	"github.com/jackc/pgx/v5"
)

// The rows of Data.php load_census() for one edition, from the census build's rollup tables.

type RaceWindowRow struct {
	CGame, Race    string
	All, Week, Day int64
}

type ScanRow struct {
	Game                    string
	Samples, Observed, Last int64
}

type CensusRollups struct {
	Combos      []ComboRow
	RaceWindows []RaceWindowRow
	Scans       []ScanRow
	GuildGames  []string
	Zones       []ZoneRow
}

func (s *Store) CensusRollups(ctx context.Context, source string) (CensusRollups, error) {
	var out CensusRollups
	var err error
	if out.Combos, err = s.CensusCombos(ctx, source); err != nil {
		return out, err
	}
	if out.RaceWindows, err = s.RaceWindows(ctx, source); err != nil {
		return out, err
	}
	aliases, err := s.CollectionAliases(ctx)
	if err != nil && !missingTable(err) {
		return out, err
	}
	rows, qerr := s.db.Query(ctx, `SELECT p.game, count(*)::bigint, coalesce(sum(p.observed),0)::bigint, coalesce(max(p.t),0)::bigint
		FROM marketlens_import.pop_samples p JOIN marketlens_import.datasets d ON d.game = p.game
		WHERE d.source_game = $1 GROUP BY p.game`, source)
	raw, err := collect(rows, qerr, func(r pgx.Rows) (ScanRow, error) {
		var x ScanRow
		return x, r.Scan(&x.Game, &x.Samples, &x.Observed, &x.Last)
	})
	if err != nil {
		return out, err
	}
	byGame := map[string]*ScanRow{}
	for _, x := range raw {
		g := x.Game
		if a, ok := aliases[g]; ok {
			g = a
		}
		m := byGame[g]
		if m == nil {
			m = &ScanRow{Game: g}
			byGame[g] = m
		}
		m.Samples += x.Samples
		m.Observed += x.Observed
		m.Last = max(m.Last, x.Last)
	}
	for _, m := range byGame {
		out.Scans = append(out.Scans, *m)
	}
	sort.Slice(out.Scans, func(i, j int) bool { return out.Scans[i].Game < out.Scans[j].Game })
	rows, qerr = s.db.Query(ctx, `SELECT cgame FROM wc.census_cnt_guild WHERE edition = $1 AND n <> 0 GROUP BY cgame ORDER BY cgame COLLATE "C"`, source)
	if out.GuildGames, err = collect(rows, qerr, func(r pgx.Rows) (string, error) {
		var g string
		return g, r.Scan(&g)
	}); err != nil {
		return out, err
	}
	out.Zones, err = s.CensusZones(ctx, source)
	return out, err
}

// HomeUpdateTimes is HomeFreshness.php homepage_update_times(): each edition's newest census sample,
// guild roster refresh, Armory read or homepage observation, unix seconds.
func (s *Store) HomeUpdateTimes(ctx context.Context, sources []string) (map[string]int64, error) {
	out := map[string]int64{}
	merge := func(q string, args ...any) error {
		rows, err := s.db.Query(ctx, q, args...)
		if err != nil {
			if missingTable(err) {
				return nil
			}
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var src string
			var t *int64
			if err := rows.Scan(&src, &t); err != nil {
				return err
			}
			if t != nil && *t > out[src] {
				out[src] = *t
			}
		}
		return rows.Err()
	}
	steps := []func() error{
		func() error {
			return merge(`SELECT d.source_game, MAX(s.t)::bigint FROM marketlens_import.datasets d JOIN LATERAL (
				SELECT t FROM marketlens_import.pop_samples WHERE game = d.game ORDER BY t DESC LIMIT 1) s ON true GROUP BY d.source_game`)
		},
		func() error {
			return merge(`SELECT source_game, FLOOR(EXTRACT(EPOCH FROM MAX(stored_at)))::bigint FROM marketlens_import.guild_roster_snapshots GROUP BY source_game`)
		},
		func() error {
			return merge(`SELECT e.source_game, FLOOR(EXTRACT(EPOCH FROM p.fetched_at))::bigint FROM unnest($1::text[]) e(source_game) JOIN LATERAL (
				SELECT fetched_at FROM marketlens_import.character_armory_profiles WHERE source_game = e.source_game
				ORDER BY fetched_at DESC NULLS LAST LIMIT 1) p ON true`, sources)
		},
		func() error {
			return merge(`SELECT 'forever', FLOOR(EXTRACT(EPOCH FROM fetched_at))::bigint FROM marketlens_import.forever_armory_profiles
				ORDER BY fetched_at DESC NULLS LAST LIMIT 1`)
		},
		func() error {
			return merge(`SELECT edition, last_observed FROM wc.home_activity_stats`)
		},
	}
	for _, f := range steps {
		if err := f(); err != nil {
			return nil, err
		}
	}
	known := map[string]bool{}
	for _, k := range sources {
		known[k] = true
	}
	for k := range out {
		if !known[k] {
			delete(out, k)
		}
	}
	return out, nil
}

// HomeObservation is one homepage_observation_stats row.
type HomeObservation struct {
	Tracked, Seen7, Prior7, LastObserved int64
	Daily                                []int64
}

func (s *Store) HomeObservations(ctx context.Context) (map[string]HomeObservation, error) {
	rows, err := s.db.Query(ctx, `SELECT edition, tracked, seen_7d, prior_7d, daily, last_observed
		FROM wc.home_activity_stats`)
	if err != nil {
		if missingTable(err) {
			return map[string]HomeObservation{}, nil
		}
		return nil, err
	}
	defer rows.Close()
	out := map[string]HomeObservation{}
	for rows.Next() {
		var k string
		var o HomeObservation
		if err := rows.Scan(&k, &o.Tracked, &o.Seen7, &o.Prior7, &o.Daily, &o.LastObserved); err != nil {
			return nil, err
		}
		out[k] = o
	}
	return out, rows.Err()
}

// RealmRow is one census_realm_rows row (Realms.php realm_explorer_rows()).
type RealmRow struct {
	Game, Realm, Race, ClassFile string
	Region                       *string
	N, Week, Day                 int64
}

// SeenSpan is one edition's seen_activity_rows() summary.
type SeenSpan struct {
	LastDay                      int64
	N7, P7, N30, P30, Nall, Pall int64
}

// SeenCohort is new characters on one day, or distinct characters that day.
// Span is all, 30, 7, or day.
type SeenCohort struct {
	Span   string
	Day, N int64
}

// SeenActivity reads wc.census_seen_spans and wc.census_seen_window for one edition.
func (s *Store) SeenActivity(ctx context.Context, source string) (*SeenSpan, []SeenCohort, error) {
	var sp SeenSpan
	err := s.db.QueryRow(ctx, `SELECT last_day, n7, p7, n30, p30, nall, pall
		FROM wc.census_seen_spans WHERE edition = $1`, source).
		Scan(&sp.LastDay, &sp.N7, &sp.P7, &sp.N30, &sp.P30, &sp.Nall, &sp.Pall)
	if err == pgx.ErrNoRows || missingTable(err) {
		return nil, nil, nil
	}
	if err != nil {
		return nil, nil, err
	}
	rows, err := s.db.Query(ctx, `SELECT span, day, n FROM wc.census_seen_window
		WHERE edition = $1 ORDER BY span, day`, source)
	cohorts, err := collect(rows, err, func(r pgx.Rows) (SeenCohort, error) {
		var c SeenCohort
		return c, r.Scan(&c.Span, &c.Day, &c.N)
	})
	if err != nil {
		return nil, nil, err
	}
	return &sp, cohorts, nil
}

// RetailSpecs is retail_database_specs(): armory_spec_meta and armory_spec_counts.
type RetailSpecs struct {
	Characters, WithSpec, WithTalents int64
	FetchedAt                         *time.Time
	Specs                             map[int64]int64
}

func (s *Store) RetailDatabaseSpecs(ctx context.Context) (*RetailSpecs, error) {
	out := &RetailSpecs{Specs: map[int64]int64{}}
	err := s.db.QueryRow(ctx, `SELECT characters, with_spec, with_talents, fetched_at
		FROM wc.armory_spec_totals WHERE edition = 'retail'`).Scan(&out.Characters, &out.WithSpec, &out.WithTalents, &out.FetchedAt)
	if errors.Is(err, pgx.ErrNoRows) || err != nil && missingTable(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	rows, err := s.db.Query(ctx, `SELECT spec_id::bigint, n FROM wc.armory_spec_cnt WHERE edition = 'retail' AND n <> 0`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var id, n int64
		if err := rows.Scan(&id, &n); err != nil {
			return nil, err
		}
		out.Specs[id] += n
	}
	if len(out.Specs) == 0 {
		return nil, rows.Err()
	}
	return out, rows.Err()
}

// EditionSale is one addon_auction_sales row of edition_recent_sales_table() or auction_movers().
type EditionSale struct {
	Region, Realm, Faction, ItemName string
	ItemID                           *int64
	Quantity, UnitPrice, SoldAt      int64
	PostedAt, SecondsToSell          *int64
}

func (s *Store) RecentEditionSales(ctx context.Context, source string) ([]EditionSale, error) {
	rows, err := s.db.Query(ctx, `SELECT coalesce(region,''), coalesce(realm,''), coalesce(faction,''), coalesce(item_name,''), item_id,
		coalesce(quantity,0)::bigint, coalesce(unit_price,0)::bigint, coalesce(sold_at,0)::bigint, posted_at::bigint, seconds_to_sell::bigint
		FROM marketlens_import.addon_auction_sales WHERE source_game=$1 ORDER BY sold_at DESC, event_key LIMIT 25`, source)
	return collect(rows, err, func(r pgx.Rows) (EditionSale, error) {
		var x EditionSale
		return x, r.Scan(&x.Region, &x.Realm, &x.Faction, &x.ItemName, &x.ItemID, &x.Quantity, &x.UnitPrice, &x.SoldAt, &x.PostedAt, &x.SecondsToSell)
	})
}

// MoverRow is a sale or an expired auction for auction_movers().
type MoverRow struct {
	Region, Realm, Faction, ItemName string
	ItemID                           int64
	Secs                             *int64
}

func (s *Store) MoverSales(ctx context.Context, source string) ([]MoverRow, error) {
	rows, err := s.db.Query(ctx, `SELECT coalesce(region,''), coalesce(realm,''), coalesce(faction,''), coalesce(item_name,''), item_id::bigint, seconds_to_sell::bigint
		FROM marketlens_import.addon_auction_sales WHERE source_game=$1 AND item_id IS NOT NULL`, source)
	return collect(rows, err, func(r pgx.Rows) (MoverRow, error) {
		var x MoverRow
		return x, r.Scan(&x.Region, &x.Realm, &x.Faction, &x.ItemName, &x.ItemID, &x.Secs)
	})
}

func (s *Store) MoverExpired(ctx context.Context, source string) ([]MoverRow, error) {
	rows, err := s.db.Query(ctx, `WITH e AS (
		SELECT section, region, realm, faction, character, item_id, item_name, coalesce(quantity, 1) AS qty, t
		FROM marketlens_import.addon_ledger_events
		WHERE source_game=$1 AND item_id IS NOT NULL AND section IN ('Failures', 'TSM:expired', 'WoWCensus:expired')
		  AND (section <> 'Failures' OR coalesce(row->>'failedType', 'expired') = 'expired'))
	  SELECT coalesce(e.region,''), coalesce(e.realm,''), coalesce(coalesce(nullif(e.faction, ''), (SELECT f.faction FROM marketlens_import.addon_ledger_events f
		  WHERE f.source_game=$1 AND f.region=e.region AND f.realm=e.realm AND f.character=e.character AND coalesce(f.faction, '') <> ''
		  LIMIT 1)),''), coalesce(e.item_name,''), e.item_id::bigint
	  FROM e
	  WHERE e.section = 'Failures'
		OR (e.section = 'TSM:expired' AND NOT EXISTS (SELECT 1 FROM e j WHERE j.section = 'Failures'
		  AND j.item_id = e.item_id AND j.character = e.character AND abs(j.t - e.t) <= 7200))
		OR (e.section = 'WoWCensus:expired' AND NOT EXISTS (SELECT 1 FROM e j WHERE j.section = 'Failures'
		  AND j.item_id = e.item_id AND split_part(j.character, ' ', 1) = split_part(e.character, ' ', 1)
		  AND j.t BETWEEN e.t - 60 AND e.t + 30 * 86400))`, source)
	return collect(rows, err, func(r pgx.Rows) (MoverRow, error) {
		var x MoverRow
		return x, r.Scan(&x.Region, &x.Realm, &x.Faction, &x.ItemName, &x.ItemID)
	})
}
