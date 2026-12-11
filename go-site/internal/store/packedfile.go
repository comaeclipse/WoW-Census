package store

import (
	"context"
	"strconv"

	"github.com/jackc/pgx/v5"
)

// ForeverPackedFile is a Forever talents or gear page's packed data exactly as Edition.php
// forever_talent_gear_stored() returns it for data/<page>.<hash>.json: values keep their numeric
// flag, rows keep their level, gear keeps its SoD runes.
type ForeverPackedFile struct {
	Values     map[string][]any // string or int64
	Names      []*string
	TalentRows []PackedTalentRow
	Items      []PackedItem
	Runes      []string
	GearRows   []PackedGearRow
}

type PackedTalentRow struct {
	Refs    []int32
	Level   int32
	Hybrid  bool
	Talents []int32
}

type PackedItem struct {
	ID      *int64
	Name    *string
	Quality int32
	Icon    string
}

type PackedGearRow struct {
	Refs                          []int32
	Level                         int32
	Slots, Items, Enchants, Runes []int32
}

func (s *Store) ForeverPackedFile(ctx context.Context, page string) (*ForeverPackedFile, error) {
	kind := "talent"
	if page == "gear" {
		kind = "gear"
	}
	out := &ForeverPackedFile{Values: map[string][]any{}}
	err := s.readOnly(ctx, func(tx pgx.Tx) error {
		var one int
		if err := tx.QueryRow(ctx, `SELECT 1 FROM wc.serve_talent_gear_meta WHERE source_game='forever' AND page=$1`, page).Scan(&one); err != nil {
			if err == pgx.ErrNoRows {
				return ErrNotFound
			}
			return err
		}
		rows, err := tx.Query(ctx, `SELECT field, val, num FROM wc.serve_`+kind+`_page_values WHERE source_game='forever' ORDER BY field, idx`)
		if err != nil {
			return err
		}
		for rows.Next() {
			var f, v string
			var num bool
			if err := rows.Scan(&f, &v, &num); err != nil {
				return err
			}
			if num {
				n, _ := strconv.ParseInt(v, 10, 64)
				out.Values[f] = append(out.Values[f], n)
			} else {
				out.Values[f] = append(out.Values[f], v)
			}
		}
		if err := rows.Err(); err != nil {
			return err
		}
		if kind == "talent" {
			rows, err := tx.Query(ctx, `SELECT name FROM wc.serve_talent_page_names WHERE source_game='forever' ORDER BY idx`)
			if err != nil {
				return err
			}
			for rows.Next() {
				var n *string
				if err := rows.Scan(&n); err != nil {
					return err
				}
				out.Names = append(out.Names, n)
			}
			if err := rows.Err(); err != nil {
				return err
			}
			rows, err = tx.Query(ctx, `SELECT refs, level, hybrid, talents FROM wc.serve_talent_page_rows WHERE source_game='forever' ORDER BY idx`)
			if err != nil {
				return err
			}
			for rows.Next() {
				var r PackedTalentRow
				if err := rows.Scan(&r.Refs, &r.Level, &r.Hybrid, &r.Talents); err != nil {
					return err
				}
				out.TalentRows = append(out.TalentRows, r)
			}
			return rows.Err()
		}
		rows, err = tx.Query(ctx, `SELECT item_id, name, quality, icon FROM wc.serve_gear_page_items WHERE source_game='forever' ORDER BY idx`)
		if err != nil {
			return err
		}
		for rows.Next() {
			var it PackedItem
			if err := rows.Scan(&it.ID, &it.Name, &it.Quality, &it.Icon); err != nil {
				return err
			}
			out.Items = append(out.Items, it)
		}
		if err := rows.Err(); err != nil {
			return err
		}
		rows, err = tx.Query(ctx, `SELECT name FROM wc.serve_gear_page_runes WHERE source_game='forever' ORDER BY idx`)
		if err != nil {
			return err
		}
		for rows.Next() {
			var n string
			if err := rows.Scan(&n); err != nil {
				return err
			}
			out.Runes = append(out.Runes, n)
		}
		if err := rows.Err(); err != nil {
			return err
		}
		rows, err = tx.Query(ctx, `SELECT refs, level, slots, items, enchants, runes FROM wc.serve_gear_page_rows WHERE source_game='forever' ORDER BY idx`)
		if err != nil {
			return err
		}
		for rows.Next() {
			var r PackedGearRow
			if err := rows.Scan(&r.Refs, &r.Level, &r.Slots, &r.Items, &r.Enchants, &r.Runes); err != nil {
				return err
			}
			out.GearRows = append(out.GearRows, r)
		}
		return rows.Err()
	})
	return out, err
}
