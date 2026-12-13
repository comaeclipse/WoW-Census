package store

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"
)

// TalentPage and GearPage read build-talent-gear.php's tables: one indexed
// pass over the rows for that edition, in a repeatable-read snapshot so a
// build committing meanwhile is never half read. ErrNotFound means that
// edition has not been built yet.

func (s *Store) TalentPage(ctx context.Context, source string) (*TalentPacked, error) {
	out := &TalentPacked{}
	err := s.readOnly(ctx, func(tx pgx.Tx) error {
		keyed, lastT, err := keyedPage(ctx, tx, source, "talents")
		if err != nil {
			return err
		}
		if keyed {
			return keyedTalentPage(ctx, tx, source, lastT, out)
		}
		if out.PackedSummary, err = pageSummary(ctx, tx, source, "talents"); err != nil {
			return err
		}
		if out.Values, err = pageValues(ctx, tx, "talent_page_values", source); err != nil {
			return err
		}
		rows, err := tx.Query(ctx, `SELECT coalesce(name, '') FROM wc.serve_talent_page_names
			WHERE source_game = $1 ORDER BY idx`, source)
		if err != nil {
			return err
		}
		for rows.Next() {
			var n string
			if err := rows.Scan(&n); err != nil {
				rows.Close()
				return err
			}
			out.Names = append(out.Names, n)
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return err
		}
		rows.Close()
		rows, err = tx.Query(ctx, `SELECT refs, hybrid, talents FROM wc.serve_talent_page_rows
			WHERE source_game = $1 ORDER BY idx`, source)
		if err != nil {
			return err
		}
		defer rows.Close()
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

func (s *Store) GearPage(ctx context.Context, source string) (*GearPacked, error) {
	out := &GearPacked{}
	err := s.readOnly(ctx, func(tx pgx.Tx) error {
		keyed, lastT, err := keyedPage(ctx, tx, source, "gear")
		if err != nil {
			return err
		}
		if keyed {
			return keyedGearPage(ctx, tx, source, lastT, out)
		}
		if out.PackedSummary, err = pageSummary(ctx, tx, source, "gear"); err != nil {
			return err
		}
		if out.Values, err = pageValues(ctx, tx, "gear_page_values", source); err != nil {
			return err
		}
		rows, err := tx.Query(ctx, `SELECT coalesce(item_id, 0), coalesce(name, ''), coalesce(quality, -1), coalesce(icon, '')
			FROM wc.serve_gear_page_items WHERE source_game = $1 ORDER BY idx`, source)
		if err != nil {
			return err
		}
		for rows.Next() {
			var it GearItem
			if err := rows.Scan(&it.ID, &it.Name, &it.Quality, &it.Icon); err != nil {
				rows.Close()
				return err
			}
			out.Items = append(out.Items, it)
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return err
		}
		rows.Close()
		rows, err = tx.Query(ctx, `SELECT refs, slots, items, enchants FROM wc.serve_gear_page_rows
			WHERE source_game = $1 ORDER BY idx`, source)
		if err != nil {
			return err
		}
		defer rows.Close()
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

func pageSummary(ctx context.Context, tx pgx.Tx, source, page string) (PackedSummary, error) {
	out := PackedSummary{Coverage: map[string]int64{}, Sources: map[string]int64{}}
	err := tx.QueryRow(ctx, `SELECT last_t FROM wc.serve_talent_gear_meta
		WHERE source_game = $1 AND page = $2`, source, page).Scan(&out.LastT)
	if errors.Is(err, pgx.ErrNoRows) {
		return out, ErrNotFound
	}
	if err != nil {
		return out, err
	}
	for _, spec := range []struct {
		table string
		into  map[string]int64
	}{
		{"talent_gear_coverage", out.Coverage},
		{"talent_gear_sources", out.Sources},
	} {
		rows, err := tx.Query(ctx, `SELECT key, n FROM wc.serve_`+spec.table+`
			WHERE source_game = $1 AND page = $2 ORDER BY pos`, source, page)
		if err != nil {
			return out, err
		}
		for rows.Next() {
			var k string
			var n int64
			if err := rows.Scan(&k, &n); err != nil {
				rows.Close()
				return out, err
			}
			spec.into[k] = n
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return out, err
		}
		rows.Close()
	}
	return out, nil
}

func pageValues(ctx context.Context, tx pgx.Tx, table, source string) (map[string][]string, error) {
	vals := map[string][]string{}
	rows, err := tx.Query(ctx, `SELECT field, val FROM wc.serve_`+table+`
		WHERE source_game = $1 ORDER BY field, idx`, source)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var f, v string
		if err := rows.Scan(&f, &v); err != nil {
			return nil, err
		}
		vals[f] = append(vals[f], v)
	}
	return vals, rows.Err()
}
