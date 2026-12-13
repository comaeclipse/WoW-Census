package serve

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// PackParityResult summarizes an exact read-only comparison between keyed
// wc.serve_pack_row/dict and the full-build readers in one REPEATABLE READ
// snapshot.
type PackParityResult struct {
	Edition        string
	TalentsRefRows int
	TalentsGotRows int
	TalentsMatch   bool
	TalentsDiff    string
	GearRefRows    int
	GearGotRows    int
	GearItemsRef   int
	GearItemsGot   int
	GearMatch      bool
	GearDiff       string
	RefHash        string
	GotHash        string
}

// VerifyPackParity compares keyed wc.serve_pack_row/dict (regardless of
// published flag) against readTalentBuilds / readGearBuilds inside a single
// READ ONLY REPEATABLE READ transaction.
func VerifyPackParity(ctx context.Context, pool *pgxpool.Pool, edition string) (PackParityResult, error) {
	res := PackParityResult{Edition: edition}
	err := pgx.BeginTxFunc(ctx, pool, pgx.TxOptions{
		IsoLevel:   pgx.RepeatableRead,
		AccessMode: pgx.ReadOnly,
	}, func(tx pgx.Tx) error {
		_, tp, names, err := readTalentBuilds(ctx, tx, edition)
		if err != nil {
			return fmt.Errorf("readTalentBuilds: %w", err)
		}
		_, gp, err := readGearBuilds(ctx, tx, edition, false)
		if err != nil {
			return fmt.Errorf("readGearBuilds: %w", err)
		}
		refT := canonTalentPack(tp, names)
		refG, refItems := canonGearPack(gp)

		gotT, err := readKeyedTalentCanon(ctx, tx, edition)
		if err != nil {
			return fmt.Errorf("readKeyedTalent: %w", err)
		}
		gotG, gotItems, err := readKeyedGearCanon(ctx, tx, edition)
		if err != nil {
			return fmt.Errorf("readKeyedGear: %w", err)
		}

		res.TalentsRefRows = len(refT) - 1
		res.TalentsGotRows = len(gotT) - 1
		res.GearRefRows = len(refG) - 1
		res.GearGotRows = len(gotG) - 1
		res.GearItemsRef = len(refItems)
		res.GearItemsGot = len(gotItems)

		res.TalentsMatch, res.TalentsDiff = diffLines(refT, gotT)
		gMatch, gDiff := diffLines(refG, gotG)
		iMatch, iDiff := diffLines(refItems, gotItems)
		res.GearMatch = gMatch && iMatch
		if !gMatch {
			res.GearDiff = gDiff
		} else if !iMatch {
			res.GearDiff = "items: " + iDiff
		}

		rh := sha256.Sum256([]byte(strings.Join(refT, "\n") + "\n---\n" + strings.Join(refG, "\n") + "\n---\n" + strings.Join(refItems, "\n")))
		gh := sha256.Sum256([]byte(strings.Join(gotT, "\n") + "\n---\n" + strings.Join(gotG, "\n") + "\n---\n" + strings.Join(gotItems, "\n")))
		res.RefHash = hex.EncodeToString(rh[:8])
		res.GotHash = hex.EncodeToString(gh[:8])
		return nil
	})
	return res, err
}

func diffLines(a, b []string) (bool, string) {
	n := len(a)
	if len(b) < n {
		n = len(b)
	}
	for i := 0; i < n; i++ {
		if a[i] != b[i] {
			return false, fmt.Sprintf("line %d: ref=%q got=%q", i, a[i], b[i])
		}
	}
	if len(a) != len(b) {
		return false, fmt.Sprintf("len ref=%d got=%d", len(a), len(b))
	}
	return true, ""
}

func canonTalentPack(p talentPack, names []string) []string {
	out := make([]string, 0, len(p.rows)+1)
	out = append(out, fmt.Sprintf("inspect=%d armory=%d", p.inspect, p.armory))
	vals := p.values.vals
	val := func(f string, refs []int32, i int) string {
		if i >= len(refs) || refs[i] < 0 || int(refs[i]) >= len(vals[f]) {
			return "-"
		}
		return vals[f][refs[i]]
	}
	for _, r := range p.rows {
		ts := make([]string, len(r.talents))
		for i, t := range r.talents {
			ts[i] = fmt.Sprintf("#%d:%s", t, names[t])
		}
		out = append(out, fmt.Sprintf("%s|%s|%s|%s|%s|%v|%s",
			val("classFile", r.refs, 0), val("race", r.refs, 1),
			val("faction", r.refs, 3), val("classification", r.refs, 4),
			val("provenance", r.refs, 5), r.hybrid, strings.Join(ts, ",")))
	}
	return out
}

func canonGearPack(p *gearPack) ([]string, []string) {
	out := make([]string, 0, len(p.rows)+1)
	out = append(out, fmt.Sprintf("inspect=%d armory=%d", p.inspect, p.armory))
	vals := p.values.vals
	val := func(f string, refs []int32, i int) string {
		if i >= len(refs) || refs[i] < 0 || int(refs[i]) >= len(vals[f]) {
			return "-"
		}
		return vals[f][refs[i]]
	}
	for _, r := range p.rows {
		gs := make([]string, len(r.slots))
		for i, s := range r.slots {
			it := p.items[r.items[i]]
			gs[i] = fmt.Sprintf("%d:#%d:%d:%s:%d:%d", s, r.items[i], it.id, it.name, it.quality, r.enchants[i])
		}
		out = append(out, fmt.Sprintf("%s|%s|%s|%s",
			val("classFile", r.refs, 0), val("race", r.refs, 1),
			val("faction", r.refs, 3), strings.Join(gs, ",")))
	}
	items := make([]string, len(p.items))
	for i, it := range p.items {
		items[i] = fmt.Sprintf("%d:%s:%d", it.id, it.name, it.quality)
	}
	return out, items
}

func readPackDictMap(ctx context.Context, tx pgx.Tx, edition, page string) (map[string]map[int32]string, error) {
	rows, err := tx.Query(ctx, `SELECT kind, idx, k FROM wc.serve_pack_dict WHERE source_game = $1 AND page = $2`, edition, page)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	d := map[string]map[int32]string{}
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

func readKeyedTalentCanon(ctx context.Context, tx pgx.Tx, edition string) ([]string, error) {
	d, err := readPackDictMap(ctx, tx, edition, "talents")
	if err != nil {
		return nil, err
	}
	rows, err := tx.Query(ctx, `SELECT armory, refs, hybrid, talents FROM wc.serve_pack_row
		WHERE source_game = $1 AND page = 'talents' ORDER BY part, ord`, edition)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	nameAt := map[string]int32{}
	var names []string
	var body []string
	var inspect, armory int64
	val := func(f string, refs []int32, i int) string {
		if i >= len(refs) || refs[i] < 0 {
			return "-"
		}
		if v, ok := d[f][refs[i]]; ok {
			return v
		}
		return "-"
	}
	for rows.Next() {
		var isArmory, hybrid bool
		var refs, talents []int32
		if err := rows.Scan(&isArmory, &refs, &hybrid, &talents); err != nil {
			return nil, err
		}
		ts := make([]string, len(talents))
		for i, t := range talents {
			name := d["name"][t]
			at, ok := nameAt[name]
			if !ok {
				at = int32(len(names))
				nameAt[name] = at
				names = append(names, name)
			}
			ts[i] = fmt.Sprintf("#%d:%s", at, name)
		}
		body = append(body, fmt.Sprintf("%s|%s|%s|%s|%s|%v|%s",
			val("classFile", refs, 0), val("race", refs, 1),
			val("faction", refs, 3), val("classification", refs, 4),
			val("provenance", refs, 5), hybrid, strings.Join(ts, ",")))
		if isArmory {
			armory++
		} else {
			inspect++
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	out := make([]string, 0, len(body)+1)
	out = append(out, fmt.Sprintf("inspect=%d armory=%d", inspect, armory))
	return append(out, body...), nil
}

func readKeyedGearCanon(ctx context.Context, tx pgx.Tx, edition string) ([]string, []string, error) {
	d, err := readPackDictMap(ctx, tx, edition, "gear")
	if err != nil {
		return nil, nil, err
	}
	rows, err := tx.Query(ctx, `SELECT armory, refs, slots, items, enchants FROM wc.serve_pack_row
		WHERE source_game = $1 AND page = 'gear' ORDER BY part, ord`, edition)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	itemAt := map[int]int32{}
	var items []gearItem
	var body []string
	var inspect, armory int64
	val := func(f string, refs []int32, i int) string {
		if i >= len(refs) || refs[i] < 0 {
			return "-"
		}
		if v, ok := d[f][refs[i]]; ok {
			return v
		}
		return "-"
	}
	for rows.Next() {
		var isArmory bool
		var refs, slots, itemRefs, enchants []int32
		if err := rows.Scan(&isArmory, &refs, &slots, &itemRefs, &enchants); err != nil {
			return nil, nil, err
		}
		gs := make([]string, len(slots))
		for i, s := range slots {
			parts := strings.SplitN(d["item"][itemRefs[i]], "\t", 3)
			var it gearItem
			if len(parts) == 3 {
				it.id, _ = strconv.Atoi(parts[0])
				it.quality, _ = strconv.Atoi(parts[1])
				it.name = parts[2]
			}
			at, ok := itemAt[it.id]
			if !ok {
				at = int32(len(items))
				itemAt[it.id] = at
				items = append(items, it)
			}
			first := items[at]
			gs[i] = fmt.Sprintf("%d:#%d:%d:%s:%d:%d", s, at, first.id, first.name, first.quality, enchants[i])
		}
		body = append(body, fmt.Sprintf("%s|%s|%s|%s",
			val("classFile", refs, 0), val("race", refs, 1),
			val("faction", refs, 3), strings.Join(gs, ",")))
		if isArmory {
			armory++
		} else {
			inspect++
		}
	}
	if err := rows.Err(); err != nil {
		return nil, nil, err
	}
	out := make([]string, 0, len(body)+1)
	out = append(out, fmt.Sprintf("inspect=%d armory=%d", inspect, armory))
	out = append(out, body...)
	itemStrs := make([]string, len(items))
	for i, it := range items {
		itemStrs[i] = fmt.Sprintf("%d:%s:%d", it.id, it.name, it.quality)
	}
	return out, itemStrs, nil
}
