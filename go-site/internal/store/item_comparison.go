package store

import (
	"context"
	"github.com/jackc/pgx/v5"
	"strconv"
	"strings"
)

// Comparison uses the same applied identities as the wearer counters. A
// pending seed or incomplete faction split cannot supply a denominator.
func (s *Store) ItemComparison(ctx context.Context, ed string, item int64, players int) (*ArmoryWear, map[string]map[string]int, error) {
	if players <= 0 {
		return nil, nil, nil
	}
	w := newWear()
	pool := map[string]map[string]int{}
	var covered int
	// Single snapshot for populations, wearer count and splits.
	rows, err := s.db.Query(ctx, `WITH ready AS MATERIALIZED (
  SELECT 1 FROM wc.item_pool_cursor c JOIN wc.serve_item_backfill b ON b.edition=$1
  JOIN wc.serve_item_wear i ON i.edition=b.edition AND i.item_id=$2
  WHERE c.done AND b.done AND i.players=$3
 )
 SELECT kind,label,''::text,n FROM wc.serve_item_split,ready WHERE edition=$1 AND item_id=$2
 UNION ALL SELECT kind,label,'',n FROM wc.serve_item_tally,ready WHERE edition=$1 AND item_id=$2 AND kind IN ('level','slot')
 UNION ALL SELECT 'pool',class_file,faction,sum(n)::int FROM wc.item_pool_count,ready WHERE edition=$1 GROUP BY class_file,faction
 ORDER BY 1,4 DESC,2`, ed, item, players)
	if err != nil {
		return nil, nil, err
	}
	var kind, label, fac string
	var n int
	_, err = pgx.ForEachRow(rows, []any{&kind, &label, &fac, &n}, func() error {
		switch kind {
		case "pool":
			if pool[fac] == nil {
				pool[fac] = map[string]int{}
			}
			pool[fac][label] = n
		case "class":
			w.Class.Add(label, n)
			w.N += n
		case "race":
			w.Race.Add(label, n)
		case "level":
			if label != "0" {
				w.Level.Add(label, n)
			}
		case "faction":
			w.Faction.Add(label, n)
			covered += n
		case "slot":
			w.Slots[label] = n
		}
		return nil
	})
	if err != nil || covered != players || w.N != players || len(pool) == 0 {
		return nil, nil, err
	}
	// Bound the optional equipment probes. Never return a truncated histogram.
	if players <= 512 {
		profile := `SELECT region,equipped_item_level FROM marketlens_import.character_armory_profiles p WHERE p.source_game=$1 AND p.identity_id=a.identity::bigint`
		if ed == "forever" {
			profile = `SELECT region,equipped_item_level FROM marketlens_import.forever_armory_profiles p WHERE p.identity_id=a.identity::bigint`
		}
		rows, err = s.db.Query(ctx, `WITH a AS MATERIALIZED (SELECT identity,slot FROM wc.serve_item_applied WHERE edition=$1 AND item_id=$2 LIMIT 513)
 SELECT p.region,p.equipped_item_level,other.item_id FROM a
 LEFT JOIN LATERAL (`+profile+` ORDER BY region COLLATE "C",character_id LIMIT 1) p ON true
 LEFT JOIN LATERAL (SELECT item_id FROM wc.serve_item_applied x WHERE x.edition=$1 AND x.identity=a.identity AND x.item_id<>$2
 AND x.slot=CASE a.slot WHEN 'FINGER_1' THEN 'FINGER_2' WHEN 'FINGER_2' THEN 'FINGER_1' WHEN 'TRINKET_1' THEN 'TRINKET_2' WHEN 'TRINKET_2' THEN 'TRINKET_1' END ORDER BY item_id LIMIT 1) other ON true ORDER BY a.identity`, ed, item)
		if err != nil {
			return nil, nil, err
		}
		var region *string
		var ilvl, pair *int
		total, regions, levels := 0, 0, 0
		_, err = pgx.ForEachRow(rows, []any{&region, &ilvl, &pair}, func() error {
			total++
			if region != nil && *region != "" {
				regions++
				w.Region.Add(strings.ToLower(*region), 1)
			}
			if ilvl != nil && *ilvl > 0 {
				levels++
				w.Ilvl.Add(strconv.Itoa(*ilvl), 1)
			}
			if pair != nil {
				w.Pairs.Add(strconv.Itoa(*pair), 1)
			}
			return nil
		})
		if err != nil || total != players {
			return nil, nil, err
		}
		if regions != players {
			w.Region = NewCounts()
		}
		if levels != players {
			w.Ilvl = NewCounts()
		}
	}
	return w, pool, nil
}
