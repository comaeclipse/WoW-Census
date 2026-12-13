package store

import (
	"context"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"
)

// Keyed talent and gear pages (migration 3013, serve_pack_fold). Rows are
// stored by source key in the full build's order and reference
// content-keyed dictionaries; this numbers the dictionaries by first use in
// row order, as the full build did, so pages render the same. An edition is
// served from here once the fold has built it.

var packTalentFields = []string{"classFile", "race", "", "faction", "classification", "provenance"}
var packGearFields = []string{"classFile", "race", "", "faction"}

// keyedPage reports whether the fold has built this page, and its time.
func keyedPage(ctx context.Context, tx pgx.Tx, source, page string) (bool, int64, error) {
	var exists bool
	if err := tx.QueryRow(ctx, `SELECT to_regclass('wc.serve_pack_state') IS NOT NULL`).Scan(&exists); err != nil || !exists {
		return false, 0, err
	}
	var lastT int64
	err := tx.QueryRow(ctx, `SELECT last_t FROM wc.serve_pack_state WHERE source_game = $1 AND page = $2 AND published = true`, source, page).Scan(&lastT)
	if err == pgx.ErrNoRows {
		return false, 0, nil
	}
	return err == nil, lastT, err
}

type packDict map[string]map[int32]string

func readPackDict(ctx context.Context, tx pgx.Tx, source, page string) (packDict, error) {
	rows, err := tx.Query(ctx, `SELECT kind, idx, k FROM wc.serve_pack_dict WHERE source_game = $1 AND page = $2`, source, page)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	d := packDict{}
	for rows.Next() {
		var kind, k string
		var idx int32
		if err := rows.Scan(&kind, &idx, &k); err != nil {
			return nil, err
		}
		if d[kind] == nil {
			d[kind] = map[int32]string{}
		}
		d[kind][idx] = k
	}
	return d, rows.Err()
}

// renumber hands out output indexes by first use.
type renumber struct {
	at   map[string]int32
	list []string
}

func (r *renumber) id(v string) int32 {
	if r.at == nil {
		r.at = map[string]int32{}
	}
	if i, ok := r.at[v]; ok {
		return i
	}
	i := int32(len(r.list))
	r.at[v] = i
	r.list = append(r.list, v)
	return i
}

func remapRefs(d packDict, fields []string, refs []int32, vals map[string]*renumber) []int32 {
	out := make([]int32, len(refs))
	for i, ref := range refs {
		out[i] = -1
		if i >= len(fields) || fields[i] == "" || ref < 0 {
			continue
		}
		v, ok := d[fields[i]][ref]
		if !ok {
			continue
		}
		f := fields[i]
		if vals[f] == nil {
			vals[f] = &renumber{}
		}
		out[i] = vals[f].id(v)
	}
	return out
}

func packValues(vals map[string]*renumber) map[string][]string {
	out := map[string][]string{}
	for f, r := range vals {
		out[f] = r.list
	}
	return out
}

func packSummary(lastT, inspect, armory int64) PackedSummary {
	return PackedSummary{LastT: lastT,
		Coverage: map[string]int64{"inspectUsed": inspect, "armoryUsed": armory},
		Sources:  map[string]int64{"inspect": inspect, "armory": armory}}
}

func keyedTalentPage(ctx context.Context, tx pgx.Tx, source string, lastT int64, out *TalentPacked) error {
	d, err := readPackDict(ctx, tx, source, "talents")
	if err != nil {
		return err
	}
	rows, err := tx.Query(ctx, `SELECT armory, refs, hybrid, talents FROM wc.serve_pack_row
		WHERE source_game = $1 AND page = 'talents' ORDER BY part, ord`, source)
	if err != nil {
		return err
	}
	defer rows.Close()
	vals := map[string]*renumber{}
	names := &renumber{}
	var inspect, armory int64
	for rows.Next() {
		var isArmory, hybrid bool
		var refs, talents []int32
		if err := rows.Scan(&isArmory, &refs, &hybrid, &talents); err != nil {
			return err
		}
		r := TalentRow{Refs: remapRefs(d, packTalentFields, refs, vals), Hybrid: hybrid, Talents: make([]int32, len(talents))}
		for i, t := range talents {
			r.Talents[i] = names.id(d["name"][t])
		}
		out.Rows = append(out.Rows, r)
		if isArmory {
			armory++
		} else {
			inspect++
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	if len(out.Rows) == 0 {
		return ErrNotFound
	}
	out.PackedSummary = packSummary(lastT, inspect, armory)
	out.Values = packValues(vals)
	out.Names = names.list
	return nil
}

func keyedGearPage(ctx context.Context, tx pgx.Tx, source string, lastT int64, out *GearPacked) error {
	d, err := readPackDict(ctx, tx, source, "gear")
	if err != nil {
		return err
	}
	// Keep one ordered result in the existing repeatable-read transaction.
	// Each fetch retains the role's statement timeout even when decoding
	// the entire Retail roster takes longer. Rollback closes the cursor.
	_, err = tx.Exec(ctx, `DECLARE gear_rows NO SCROLL CURSOR FOR
		SELECT armory, refs, slots, items, enchants FROM wc.serve_pack_row
		WHERE source_game = $1 AND page = 'gear' ORDER BY part, ord`, source)
	if err != nil {
		return err
	}
	vals := map[string]*renumber{}
	itemAt := map[int64]int32{}
	refAt := map[int32]int32{}
	var inspect, armory int64
	for {
		rows, err := tx.Query(ctx, "FETCH FORWARD 4096 FROM gear_rows")
		if err != nil {
			return err
		}
		before := len(out.Rows)
		for rows.Next() {
			var isArmory bool
			var refs, items []int32
			r := GearRow{}
			if err := rows.Scan(&isArmory, &refs, &r.Slots, &items, &r.Enchants); err != nil {
				return err
			}
			r.Refs = remapRefs(d, packGearFields, refs, vals)
			r.Items = items
			for i, ref := range items {
				if at, ok := refAt[ref]; ok {
					r.Items[i] = at
					continue
				}
				it := parsePackItem(d["item"][ref])
				at, ok := itemAt[it.ID]
				if !ok {
					at = int32(len(out.Items))
					itemAt[it.ID] = at
					out.Items = append(out.Items, it)
				}
				refAt[ref] = at
				r.Items[i] = at
			}
			out.Rows = append(out.Rows, r)
			if isArmory {
				armory++
			} else {
				inspect++
			}
		}
		if err := rows.Err(); err != nil {
			return err
		}
		if len(out.Rows) == before {
			break
		}
	}
	if len(out.Rows) == 0 {
		return ErrNotFound
	}
	out.PackedSummary = packSummary(lastT, inspect, armory)
	out.Values = packValues(vals)
	return nil
}

// parsePackItem reads an item key: item_id TAB quality TAB name.
func parsePackItem(k string) GearItem {
	parts := strings.SplitN(k, "\t", 3)
	var it GearItem
	if len(parts) == 3 {
		it.ID, _ = strconv.ParseInt(parts[0], 10, 64)
		it.Quality, _ = strconv.Atoi(parts[1])
		it.Name = parts[2]
	}
	return it
}
