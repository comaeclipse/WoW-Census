package store

import (
	"context"

	"github.com/jackc/pgx/v5"
)

// Forever's talents and gear pages read build-forever-talent-gear.php's tables (forever_talent_page_*,
// forever_gear_page_*): one packed record per sampled character, fields as indexes into a value list.

type PackedSummary struct {
	LastT    int64
	Coverage map[string]int64
	Sources  map[string]int64
}

type TalentRow struct {
	Refs    []int32 // classFile, race, realm, faction, classification, provenance (-1 = none)
	Hybrid  bool
	Talents []int32 // indexes into Names
}

type TalentPacked struct {
	PackedSummary
	Values map[string][]string
	Names  []string
	Rows   []TalentRow
}

type GearItem struct {
	ID      int64
	Name    string
	Quality int
	Icon    string
}

type GearRow struct {
	Refs                   []int32 // classFile, race, realm, faction
	Slots, Items, Enchants []int32
}

type GearPacked struct {
	PackedSummary
	Values map[string][]string
	Items  []GearItem
	Rows   []GearRow
}

func (s *Store) packedSummary(ctx context.Context, tx pgx.Tx, page string) (PackedSummary, error) {
	out := PackedSummary{Coverage: map[string]int64{}, Sources: map[string]int64{}}
	if err := tx.QueryRow(ctx, `SELECT last_t FROM marketlens_import.forever_talent_gear_meta WHERE page=$1`, page).Scan(&out.LastT); err != nil {
		if err == pgx.ErrNoRows {
			return out, ErrNotFound
		}
		return out, err
	}
	for table, m := range map[string]map[string]int64{"forever_talent_gear_coverage": out.Coverage, "forever_talent_gear_sources": out.Sources} {
		rows, err := tx.Query(ctx, `SELECT key, n FROM marketlens_import.`+table+` WHERE page=$1`, page)
		if err != nil {
			return out, err
		}
		for rows.Next() {
			var k string
			var n int64
			if err := rows.Scan(&k, &n); err != nil {
				return out, err
			}
			m[k] = n
		}
		if err := rows.Err(); err != nil {
			return out, err
		}
	}
	return out, nil
}

func packedValues(ctx context.Context, tx pgx.Tx, kind string) (map[string][]string, error) {
	vals := map[string][]string{}
	rows, err := tx.Query(ctx, `SELECT field, val FROM marketlens_import.forever_`+kind+`_page_values ORDER BY field, idx`)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var f, v string
		if err := rows.Scan(&f, &v); err != nil {
			return nil, err
		}
		vals[f] = append(vals[f], v)
	}
	return vals, rows.Err()
}

func (s *Store) readOnly(ctx context.Context, fn func(pgx.Tx) error) error {
	tx, err := s.db.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	return fn(tx)
}

func (s *Store) ForeverTalentPacked(ctx context.Context) (*TalentPacked, error) {
	out := &TalentPacked{}
	err := s.readOnly(ctx, func(tx pgx.Tx) error {
		var err error
		if out.PackedSummary, err = s.packedSummary(ctx, tx, "talents"); err != nil {
			return err
		}
		if out.Values, err = packedValues(ctx, tx, "talent"); err != nil {
			return err
		}
		rows, err := tx.Query(ctx, `SELECT name FROM marketlens_import.forever_talent_page_names ORDER BY idx`)
		if err != nil {
			return err
		}
		for rows.Next() {
			var n string
			if err := rows.Scan(&n); err != nil {
				return err
			}
			out.Names = append(out.Names, n)
		}
		if err := rows.Err(); err != nil {
			return err
		}
		rows, err = tx.Query(ctx, `SELECT refs, hybrid, talents FROM marketlens_import.forever_talent_page_rows ORDER BY idx`)
		if err != nil {
			return err
		}
		for rows.Next() {
			var r TalentRow
			if err := rows.Scan(&r.Refs, &r.Hybrid, &r.Talents); err != nil {
				return err
			}
			out.Rows = append(out.Rows, r)
		}
		return rows.Err()
	})
	return out, err
}

func (s *Store) ForeverGearPacked(ctx context.Context) (*GearPacked, error) {
	out := &GearPacked{}
	err := s.readOnly(ctx, func(tx pgx.Tx) error {
		var err error
		if out.PackedSummary, err = s.packedSummary(ctx, tx, "gear"); err != nil {
			return err
		}
		if out.Values, err = packedValues(ctx, tx, "gear"); err != nil {
			return err
		}
		rows, err := tx.Query(ctx, `SELECT item_id, coalesce(name,''), coalesce(quality,-1), coalesce(icon,'') FROM marketlens_import.forever_gear_page_items ORDER BY idx`)
		if err != nil {
			return err
		}
		for rows.Next() {
			var it GearItem
			if err := rows.Scan(&it.ID, &it.Name, &it.Quality, &it.Icon); err != nil {
				return err
			}
			out.Items = append(out.Items, it)
		}
		if err := rows.Err(); err != nil {
			return err
		}
		rows, err = tx.Query(ctx, `SELECT refs, slots, items, enchants FROM marketlens_import.forever_gear_page_rows ORDER BY idx`)
		if err != nil {
			return err
		}
		for rows.Next() {
			var r GearRow
			if err := rows.Scan(&r.Refs, &r.Slots, &r.Items, &r.Enchants); err != nil {
				return err
			}
			out.Rows = append(out.Rows, r)
		}
		return rows.Err()
	})
	return out, err
}

// ForeverTalentIcons maps class name -> talent name -> icon from the class profile rollup.
func (s *Store) ForeverTalentIcons(ctx context.Context) (map[string]map[string]string, error) {
	out := map[string]map[string]string{}
	rows, err := s.db.Query(ctx, `SELECT p.key, t->>'name', t->>'icon'
		FROM marketlens_import.forever_class_profile_rollup r, jsonb_each(r.profiles) p,
		     jsonb_array_elements(coalesce(p.value->'trees','[]')) tr, jsonb_array_elements(coalesce(tr->'talents','[]')) t
		WHERE r.singleton AND coalesce(t->>'icon','') <> ''`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var cf, name, icon string
		if err := rows.Scan(&cf, &name, &icon); err != nil {
			return nil, err
		}
		if out[cf] == nil {
			out[cf] = map[string]string{}
		}
		out[cf][name] = icon
	}
	return out, rows.Err()
}
