package store

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// Item page queries, ported from laragon-php/src/Professions.php (forever_item_model_build), ArmoryCharacters.php
// (armory_item_model), ForeverCharacters.php (forever_armory_*) and Loot.php.

func missingTable(err error) bool {
	var pe *pgconn.PgError
	return errors.As(err, &pe) && (pe.Code == "42P01" || pe.Code == "42703")
}

// dictionaryAbsent is true when the publication function or its table is not installed.
func dictionaryAbsent(err error) bool {
	var pe *pgconn.PgError
	return errors.As(err, &pe) && (pe.Code == "42P01" || pe.Code == "42703" || pe.Code == "42883" || pe.Code == "3F000")
}

// itemNamesPublished is the explicit publication gate. Until it is true, callers
// keep the queries they used before migration 3020.
func (s *Store) itemNamesPublished(ctx context.Context) (bool, error) {
	var pub bool
	err := s.db.QueryRow(ctx, `SELECT wc.item_name_published()`).Scan(&pub)
	if dictionaryAbsent(err) {
		return false, nil
	}
	return pub, err
}

type AuctionScan struct {
	Game                                  string
	CapturedAt                            int64
	Name, Category, Crafter               string
	Quantity, Lowest, Median, WeightedAvg int64
}

// ItemAuctionScans is every local_auction_snapshots row for one item in one edition, oldest first.
func (s *Store) ItemAuctionScans(ctx context.Context, source string, id int64) ([]AuctionScan, error) {
	rows, err := s.db.Query(ctx, `SELECT game, captured_at, coalesce(name, ''), coalesce(category, ''), coalesce(crafter, ''),
			coalesce(quantity, 0), coalesce(lowest, 0), coalesce(median, 0), coalesce(weighted_average, 0)
		FROM local_auction_snapshots WHERE source_game=$1 AND item_id=$2 ORDER BY captured_at, game`, source, id)
	if err != nil {
		if missingTable(err) {
			return nil, nil
		}
		return nil, err
	}
	var x AuctionScan
	var out []AuctionScan
	_, err = pgx.ForEachRow(rows, []any{&x.Game, &x.CapturedAt, &x.Name, &x.Category, &x.Crafter, &x.Quantity, &x.Lowest, &x.Median, &x.WeightedAvg},
		func() error { out = append(out, x); return nil })
	return out, err
}

// RecipeTaught is the item a recipe teaches. Before publication this is the
// newest snapshot with that name. After publication it is the dictionary row.
func (s *Store) RecipeTaught(ctx context.Context, source, name string) (int64, string, bool, error) {
	pub, err := s.itemNamesPublished(ctx)
	if err != nil {
		return 0, "", false, err
	}
	if !pub {
		return s.recipeTaughtFromSnapshots(ctx, source, name)
	}
	var id int64
	var crafter *string
	err = s.db.QueryRow(ctx, `SELECT item_id, crafter FROM wc_serve.item_name
		WHERE source_game=$1 AND locale='en_US' AND name=$2
		ORDER BY captured_at DESC LIMIT 1`, source, name).Scan(&id, &crafter)
	if missingTable(err) {
		return s.recipeTaughtFromSnapshots(ctx, source, name)
	}
	if err == pgx.ErrNoRows {
		return 0, "", false, nil
	}
	c := ""
	if crafter != nil {
		c = *crafter
	}
	return id, c, err == nil, err
}

func (s *Store) recipeTaughtFromSnapshots(ctx context.Context, source, name string) (int64, string, bool, error) {
	var id int64
	var crafter *string
	err := s.db.QueryRow(ctx, `SELECT item_id, crafter FROM marketlens_import.local_auction_snapshots WHERE source_game=$1 AND name=$2
		ORDER BY captured_at DESC LIMIT 1`, source, name).Scan(&id, &crafter)
	if err == pgx.ErrNoRows || missingTable(err) {
		return 0, "", false, nil
	}
	c := ""
	if crafter != nil {
		c = *crafter
	}
	return id, c, err == nil, err
}

// LatestScanName is one item's display name. Before publication this is the
// newest non-placeholder snapshot. After publication it is the dictionary row,
// which stays after snapshot retention.
func (s *Store) LatestScanName(ctx context.Context, source string, id int64) (string, error) {
	pub, err := s.itemNamesPublished(ctx)
	if err != nil {
		return "", err
	}
	if !pub {
		return s.latestScanNameFromSnapshots(ctx, source, id)
	}
	var n string
	err = s.db.QueryRow(ctx, `SELECT name FROM wc_serve.item_name
		WHERE source_game=$1 AND locale='en_US' AND item_id=$2`, source, id).Scan(&n)
	if missingTable(err) {
		return s.latestScanNameFromSnapshots(ctx, source, id)
	}
	if err == pgx.ErrNoRows {
		return "", nil
	}
	return n, err
}

func (s *Store) latestScanNameFromSnapshots(ctx context.Context, source string, id int64) (string, error) {
	var n string
	err := s.db.QueryRow(ctx, `SELECT name FROM marketlens_import.local_auction_snapshots WHERE source_game=$1 AND item_id=$2 AND name <> '' AND name !~ '^item:[0-9]+$'
		ORDER BY captured_at DESC LIMIT 1`, source, id).Scan(&n)
	if err == pgx.ErrNoRows || missingTable(err) {
		return "", nil
	}
	return n, err
}

type ItemWearers struct {
	Name               string
	Quality            int
	Icon               *string
	Players, Inspected int
	Enchanted          float64
	Slot               string
	SlotShare          *float64
	LevelMin, LevelMax *int
	LevelAvg           *float64
	Splits             []WearerSplit
}

type WearerSplit struct {
	Kind, Label string
	Color       *string
	N           int
}

// ItemWearersStored reads the serving counters maintained from armory_profile emits.
// Enchanted and slot share are percentages, which is how the item page prints them.
func (s *Store) ItemWearersStored(ctx context.Context, source string, id int64) (*ItemWearers, error) {
	var w ItemWearers
	err := s.db.QueryRow(ctx, `SELECT w.name, w.quality, w.icon, w.players, w.inspected,
			CASE WHEN w.players > 0 THEN 100.0 * w.enchanted / w.players ELSE 0 END,
			w.slot,
			CASE WHEN s.n > 0 THEN 100.0 * w.players / s.n END,
			w.level_min, w.level_max,
			CASE WHEN w.players > 0 THEN w.level_sum::float8 / w.players END
		FROM wc.serve_item_wear w
		LEFT JOIN wc.serve_item_slot_n s ON s.edition = w.edition AND s.slot = w.slot
		WHERE w.edition = $1 AND w.item_id = $2`, source, id).
		Scan(&w.Name, &w.Quality, &w.Icon, &w.Players, &w.Inspected, &w.Enchanted, &w.Slot, &w.SlotShare, &w.LevelMin, &w.LevelMax, &w.LevelAvg)
	if err == pgx.ErrNoRows || missingTable(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	rows, err := s.db.Query(ctx, `SELECT kind, label, color, n FROM wc.serve_item_split
		WHERE edition = $1 AND item_id = $2 ORDER BY kind, n DESC, label`, source, id)
	if err != nil {
		return nil, err
	}
	var sp WearerSplit
	_, err = pgx.ForEachRow(rows, []any{&sp.Kind, &sp.Label, &sp.Color, &sp.N}, func() error { w.Splits = append(w.Splits, sp); return nil })
	return &w, err
}

// ForeverArmoryItemJSON is the newest Armory copy of an item seen on a Forever character.
func (s *Store) ForeverArmoryItemJSON(ctx context.Context, id int64) ([]byte, error) {
	var raw []byte
	err := s.db.QueryRow(ctx, `SELECT item_json::text FROM forever_armory_items WHERE item_id=$1`, id).Scan(&raw)
	if err == pgx.ErrNoRows || missingTable(err) {
		return nil, nil
	}
	return raw, err
}

// ArmoryItemJSON is armory_item_model()'s newest character_armory_items row.
func (s *Store) ArmoryItemJSON(ctx context.Context, source string, id int64) ([]byte, error) {
	var raw []byte
	err := s.db.QueryRow(ctx, `SELECT item_json::text FROM character_armory_items WHERE source_game=$1 AND item_id=$2 ORDER BY snapshot_at DESC LIMIT 1`, source, id).Scan(&raw)
	if err == pgx.ErrNoRows || missingTable(err) {
		return nil, nil
	}
	return raw, err
}

// WearPool is per faction and class id, the Armory characters with equipment on file.
type WearPool struct {
	Chars int
	Class map[string]map[int]int
}

func (s *Store) wearPool(ctx context.Context, q string, args ...any) (WearPool, error) {
	p := WearPool{Class: map[string]map[int]int{}}
	rows, err := s.db.Query(ctx, q, args...)
	if err != nil {
		if missingTable(err) {
			return p, nil
		}
		return p, err
	}
	var f string
	var cid *int
	var n int
	_, err = pgx.ForEachRow(rows, []any{&f, &cid, &n}, func() error {
		c := 0
		if cid != nil {
			c = *cid
		}
		if p.Class[f] == nil {
			p.Class[f] = map[int]int{}
		}
		p.Class[f][c] += n
		p.Chars += n
		return nil
	})
	return p, err
}

func (s *Store) ForeverArmoryWearPool(ctx context.Context) (WearPool, error) {
	return s.wearPool(ctx, `SELECT coalesce(p.faction, ''), p.class_id, count(*)::int FROM forever_armory_equipment_chars c
		JOIN forever_armory_profiles p USING (region, character_id)
		WHERE EXISTS (SELECT 1 FROM forever_armory_equipped e WHERE e.region = c.region AND e.character_id = c.character_id) GROUP BY 1, 2`)
}

func (s *Store) ArmoryWearPool(ctx context.Context, source string) (WearPool, error) {
	return s.wearPool(ctx, `SELECT COALESCE(p.faction, ''), p.class_id, count(*)::int
		FROM character_armory_equipment_chars c JOIN character_armory_profiles p
			ON p.source_game = c.source_game AND p.region = c.region AND p.character_id = c.character_id
		WHERE c.source_game = $1 AND EXISTS (SELECT 1 FROM character_armory_equipped e
			WHERE e.source_game = c.source_game AND e.region = c.region AND e.character_id = c.character_id)
		GROUP BY 1, 2`, source)
}

// ArmoryWear is who wears one item, each a value => count map (keys as text), in first-seen order.
type ArmoryWear struct {
	N                                         int
	Class, Race, Faction, Region, Level, Ilvl *OrderedCounts
	Slots                                     map[string]int
	Pairs                                     *OrderedCounts
}

// OrderedCounts keeps PHP array insertion order for the arsort ties.
type OrderedCounts struct {
	Keys []string
	N    map[string]int
}

func NewCounts() *OrderedCounts { return &OrderedCounts{N: map[string]int{}} }

func (c *OrderedCounts) Add(k string, n int) {
	if _, ok := c.N[k]; !ok {
		c.Keys = append(c.Keys, k)
	}
	c.N[k] += n
}

func newWear() *ArmoryWear {
	return &ArmoryWear{Class: NewCounts(), Race: NewCounts(), Faction: NewCounts(), Region: NewCounts(), Level: NewCounts(), Ilvl: NewCounts(),
		Slots: map[string]int{}, Pairs: NewCounts()}
}

// ForeverArmoryWear is forever_armory_wear().
func (s *Store) ForeverArmoryWear(ctx context.Context, id int64) (*ArmoryWear, error) {
	rows, err := s.db.Query(ctx, `SELECT e.region, e.character_id::text, e.slot, p.class_id, p.race_name, p.faction, p.level, p.equipped_item_level
		FROM forever_armory_equipped e JOIN forever_armory_profiles p USING (region, character_id) WHERE e.item_id = $1`, id)
	if err != nil {
		if missingTable(err) {
			return nil, nil
		}
		return nil, err
	}
	w := newWear()
	seen := map[string]bool{}
	var region, ch, slot string
	var cid, level, ilvl *int
	var race, faction *string
	_, err = pgx.ForEachRow(rows, []any{&region, &ch, &slot, &cid, &race, &faction, &level, &ilvl}, func() error {
		w.Slots[slot]++
		k := region + ":" + ch
		if seen[k] {
			return nil
		}
		seen[k] = true
		w.N++
		c := 0
		if cid != nil {
			c = *cid
		}
		w.Class.Add(itoa(c), 1)
		if race != nil && *race != "" {
			w.Race.Add(*race, 1)
		}
		if faction != nil && *faction != "" {
			w.Faction.Add(*faction, 1)
		}
		if region != "" {
			w.Region.Add(region, 1)
		}
		lv := 0
		if level != nil {
			lv = *level
		}
		w.Level.Add(itoa(lv), 1)
		if ilvl != nil {
			w.Ilvl.Add(itoa(*ilvl), 1)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	if w.N == 0 {
		return nil, nil
	}
	rows, err = s.db.Query(ctx, `SELECT o.item_id, count(*)::int FROM forever_armory_equipped e
		JOIN forever_armory_equipped o ON o.region = e.region AND o.character_id = e.character_id AND o.item_id <> e.item_id
			AND o.slot = CASE e.slot WHEN 'FINGER_1' THEN 'FINGER_2' WHEN 'FINGER_2' THEN 'FINGER_1' WHEN 'TRINKET_1' THEN 'TRINKET_2' WHEN 'TRINKET_2' THEN 'TRINKET_1' END
		WHERE e.item_id = $1 GROUP BY 1`, id)
	if err != nil {
		return nil, err
	}
	var pid, n int
	_, err = pgx.ForEachRow(rows, []any{&pid, &n}, func() error { w.Pairs.Add(itoa(pid), n); return nil })
	return w, err
}

// ArmoryItemWear is armory_item_wear(), aggregated in PostgreSQL.
func (s *Store) ArmoryItemWear(ctx context.Context, source string, id int64) (*ArmoryWear, error) {
	rows, err := s.db.Query(ctx, `WITH d AS MATERIALIZED (
			SELECT p.class_id, p.race_name, p.faction, p.region, p.level, p.equipped_item_level ilvl
			FROM (SELECT DISTINCT region, character_id FROM character_armory_equipped WHERE source_game = $1 AND item_id = $2) x
			JOIN character_armory_profiles p ON p.source_game = $1 AND p.region = x.region AND p.character_id = x.character_id)
		SELECT 'n' dim, '' v, count(*)::int n FROM d
		UNION ALL SELECT 'class', class_id::text, count(*)::int FROM d WHERE class_id IS NOT NULL GROUP BY 2
		UNION ALL SELECT 'race', race_name, count(*)::int FROM d WHERE COALESCE(race_name, '') <> '' GROUP BY 2
		UNION ALL SELECT 'faction', faction, count(*)::int FROM d WHERE COALESCE(faction, '') <> '' GROUP BY 2
		UNION ALL SELECT 'region', region, count(*)::int FROM d WHERE COALESCE(region, '') <> '' GROUP BY 2
		UNION ALL SELECT 'level', level::text, count(*)::int FROM d WHERE level IS NOT NULL GROUP BY 2
		UNION ALL SELECT 'ilvl', ilvl::text, count(*)::int FROM d WHERE ilvl IS NOT NULL GROUP BY 2`, source, id)
	if err != nil {
		if missingTable(err) {
			return nil, nil
		}
		return nil, err
	}
	w := newWear()
	var dim, v string
	var n int
	_, err = pgx.ForEachRow(rows, []any{&dim, &v, &n}, func() error {
		switch dim {
		case "n":
			w.N = n
		case "class":
			w.Class.Add(v, n)
		case "race":
			w.Race.Add(v, n)
		case "faction":
			w.Faction.Add(v, n)
		case "region":
			w.Region.Add(v, n)
		case "level":
			w.Level.Add(v, n)
		case "ilvl":
			w.Ilvl.Add(v, n)
		}
		return nil
	})
	if err != nil || w.N == 0 {
		return nil, err
	}
	wearers := `SELECT w.region, w.character_id, w.slot FROM character_armory_equipped w JOIN character_armory_profiles p
		ON p.source_game = w.source_game AND p.region = w.region AND p.character_id = w.character_id
		WHERE w.source_game = $1 AND w.item_id = $2`
	rows, err = s.db.Query(ctx, `SELECT slot, count(*)::int n FROM (`+wearers+`) w GROUP BY slot`, source, id)
	if err != nil {
		return nil, err
	}
	var slot string
	if _, err = pgx.ForEachRow(rows, []any{&slot, &n}, func() error { w.Slots[slot] = n; return nil }); err != nil {
		return nil, err
	}
	rows, err = s.db.Query(ctx, `SELECT o.item_id, count(*)::int n FROM (`+wearers+`) w JOIN character_armory_equipped o
			ON o.source_game = $1 AND o.region = w.region AND o.character_id = w.character_id
			AND o.slot = CASE w.slot WHEN 'FINGER_1' THEN 'FINGER_2' WHEN 'FINGER_2' THEN 'FINGER_1'
				WHEN 'TRINKET_1' THEN 'TRINKET_2' WHEN 'TRINKET_2' THEN 'TRINKET_1' END
		WHERE o.item_id <> $2 GROUP BY 1 ORDER BY 2 DESC, 1 LIMIT 8`, source, id)
	if err != nil {
		return nil, err
	}
	var pid int
	_, err = pgx.ForEachRow(rows, []any{&pid, &n}, func() error { w.Pairs.Add(itoa(pid), n); return nil })
	return w, err
}

// ArmoryItemNames is the newest name and quality type of each paired item.
func (s *Store) ArmoryItemNames(ctx context.Context, source string, ids []int) (map[int][2]string, error) {
	out := map[int][2]string{}
	if len(ids) == 0 {
		return out, nil
	}
	var rows pgx.Rows
	var err error
	if source == "forever" {
		rows, err = s.db.Query(ctx, `SELECT item_id, coalesce(item_json->>'name', ''), coalesce(item_json->'quality'->>'type', '')
			FROM forever_armory_items WHERE item_id = ANY($1)`, ids)
	} else {
		rows, err = s.db.Query(ctx, `SELECT v.item_id, coalesce(x.n, ''), coalesce(x.q, '') FROM unnest($1::int[]) v(item_id) CROSS JOIN LATERAL (
			SELECT item_json->>'name' n, item_json->'quality'->>'type' q FROM character_armory_items
			WHERE source_game=$2 AND item_id=v.item_id ORDER BY snapshot_at DESC LIMIT 1) x`, ids, source)
	}
	if err != nil {
		return nil, err
	}
	var id int
	var n, q string
	_, err = pgx.ForEachRow(rows, []any{&id, &n, &q}, func() error { out[id] = [2]string{n, q}; return nil })
	return out, err
}

// AddonSale is one addon_auction_sales row.
type AddonSale struct {
	Region, Realm, Faction, ItemName string
	Quantity                         int64
	UnitPrice                        int64
	SoldAt                           int64
	PostedAt, SecondsToSell          *int64
}

type AddonSaleStats struct {
	N       int
	Median  float64
	AvgUnit *int64
	Secs    *float64
	Timed   int
	Last    int64
}

// ItemSales is edition_item_sales()'s two queries.
func (s *Store) ItemSales(ctx context.Context, source string, id int64) ([]AddonSale, AddonSaleStats, error) {
	var st AddonSaleStats
	rows, err := s.db.Query(ctx, `SELECT coalesce(region, ''), coalesce(realm, ''), coalesce(faction, ''), coalesce(item_name, ''), quantity, unit_price,
			sold_at, posted_at, seconds_to_sell
		FROM addon_auction_sales WHERE source_game=$1 AND item_id=$2 ORDER BY sold_at DESC, event_key LIMIT 25`, source, id)
	if err != nil {
		if missingTable(err) {
			return nil, st, nil
		}
		return nil, st, err
	}
	var x AddonSale
	var out []AddonSale
	if _, err = pgx.ForEachRow(rows, []any{&x.Region, &x.Realm, &x.Faction, &x.ItemName, &x.Quantity, &x.UnitPrice, &x.SoldAt, &x.PostedAt, &x.SecondsToSell},
		func() error { out = append(out, x); return nil }); err != nil || len(out) == 0 {
		return nil, st, err
	}
	var avg *float64
	err = s.db.QueryRow(ctx, `SELECT count(*)::int, percentile_cont(0.5) WITHIN GROUP (ORDER BY unit_price),
			round(sum(total)::numeric / nullif(sum(quantity), 0))::float8,
			percentile_cont(0.5) WITHIN GROUP (ORDER BY seconds_to_sell), count(seconds_to_sell)::int, max(sold_at)
		FROM addon_auction_sales WHERE source_game=$1 AND item_id=$2`, source, id).Scan(&st.N, &st.Median, &avg, &st.Secs, &st.Timed, &st.Last)
	if avg != nil {
		v := int64(*avg)
		st.AvgUnit = &v
	}
	return out, st, err
}

// AddonSalesFor is forever_elixir_market_report()'s sales query.
type MarketSale struct {
	ItemID                 int64
	Region, Realm, Faction string
	Quantity, Total        int64
	SoldAt                 int64
	Secs                   *int64
}

func (s *Store) AddonSalesFor(ctx context.Context, source string, ids []int64) ([]MarketSale, error) {
	rows, err := s.db.Query(ctx, `SELECT item_id, coalesce(region, ''), coalesce(realm, ''), coalesce(faction, ''), quantity, total, sold_at, seconds_to_sell
		FROM addon_auction_sales WHERE source_game = $1 AND item_id = ANY($2)`, source, ids)
	if err != nil {
		return nil, err
	}
	var x MarketSale
	var out []MarketSale
	_, err = pgx.ForEachRow(rows, []any{&x.ItemID, &x.Region, &x.Realm, &x.Faction, &x.Quantity, &x.Total, &x.SoldAt, &x.Secs},
		func() error { out = append(out, x); return nil })
	return out, err
}

type LatestQuote struct {
	ItemID           int64
	Game             string
	Quantity, Median int64
	CapturedAt       int64
}

func (s *Store) LatestQuotes(ctx context.Context, source string, ids []int64) ([]LatestQuote, error) {
	rows, err := s.db.Query(ctx, `SELECT DISTINCT ON (item_id, game) item_id, game, coalesce(quantity, 0), coalesce(median, 0), captured_at
		FROM local_auction_snapshots WHERE source_game = $1 AND item_id = ANY($2)
		ORDER BY item_id, game, captured_at DESC`, source, ids)
	if err != nil {
		return nil, err
	}
	var x LatestQuote
	var out []LatestQuote
	_, err = pgx.ForEachRow(rows, []any{&x.ItemID, &x.Game, &x.Quantity, &x.Median, &x.CapturedAt}, func() error { out = append(out, x); return nil })
	return out, err
}

// LootSource is one item_loot_sources() row before naming.
type LootSource struct {
	Kind       string
	SourceID   int64
	Drops, Qty int
	Last       int64
	Windows    int
	Name       *string
}

func (s *Store) ItemLootSources(ctx context.Context, source string, id int64) ([]LootSource, error) {
	rows, err := s.db.Query(ctx, `WITH hit AS (
			SELECT s.kind, s.source_id, count(*) AS drops, sum(i.quantity) AS qty, max(s.t) AS last
			FROM addon_loot_items i JOIN addon_loot_sources s ON s.event_key = i.event_key
			WHERE i.source_game = $1 AND i.item_id = $2
			GROUP BY 1, 2)
		SELECT h.kind, h.source_id, h.drops::int, coalesce(h.qty, 0)::int, coalesce(h.last, 0), w.windows::int, w.name
		FROM hit h
		JOIN LATERAL (SELECT count(*) AS windows,
				(array_agg(source_name ORDER BY t DESC) FILTER (WHERE source_name NOT IN ('', 'Unknown')))[1] AS name
			FROM addon_loot_sources
			WHERE source_game = $1 AND kind = h.kind AND source_id = h.source_id) w ON true`, source, id)
	if err != nil {
		if missingTable(err) {
			return nil, nil
		}
		return nil, err
	}
	var x LootSource
	var out []LootSource
	_, err = pgx.ForEachRow(rows, []any{&x.Kind, &x.SourceID, &x.Drops, &x.Qty, &x.Last, &x.Windows, &x.Name}, func() error { out = append(out, x); return nil })
	return out, err
}

// CombatlogNpcNames is forever_loot_npc_refs()'s lookup: npc id => [name, has a bestiary page].
func (s *Store) CombatlogNpcNames(ctx context.Context, source string, ids []int64) (map[int64]struct {
	Name    string
	HasPage bool
}, error) {
	out := map[int64]struct {
		Name    string
		HasPage bool
	}{}
	rows, err := s.db.Query(ctx, `SELECT DISTINCT ON (n.npc_id) n.npc_id, n.name,
			EXISTS (SELECT 1 FROM combatlog_npc_levels l WHERE l.source_game = n.source_game AND l.npc_id = n.npc_id) AS has_page
		FROM combatlog_npc_names n
		WHERE n.source_game = $1 AND n.npc_id = ANY($2) AND n.name <> ''
		ORDER BY n.npc_id, n.last_seen DESC, n.file_key`, source, ids)
	if err != nil {
		if missingTable(err) {
			return out, nil
		}
		return nil, err
	}
	var id int64
	var name string
	var has bool
	_, err = pgx.ForEachRow(rows, []any{&id, &name, &has}, func() error {
		out[id] = struct {
			Name    string
			HasPage bool
		}{name, has}
		return nil
	})
	return out, err
}

type VendorRow struct {
	Kind string
	Unit int64
	N    int
}

// ItemVendorLog is item_vendor_log()'s query.
func (s *Store) ItemVendorLog(ctx context.Context, source string, id int64) ([]VendorRow, error) {
	rows, err := s.db.Query(ctx, `SELECT coalesce(row->>'vendorType', ''), (row->>'unitPrice')::bigint, count(*)::int AS n
		FROM addon_ledger_events
		WHERE source_game = $1 AND section = 'Vendoring' AND item_id = $2 AND row->>'unitPrice' ~ '^[0-9]{1,12}$'
		GROUP BY 1, 2 ORDER BY n DESC, 2 DESC`, source, id)
	if err != nil {
		if missingTable(err) {
			return nil, nil
		}
		return nil, err
	}
	var x VendorRow
	var out []VendorRow
	_, err = pgx.ForEachRow(rows, []any{&x.Kind, &x.Unit, &x.N}, func() error { out = append(out, x); return nil })
	return out, err
}
