package serve

import (
	"context"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"wowcensus.io/go-site/internal/worker/feed"
)

// gearSlotNo is the slot number the gear page groups by.
var gearSlotNo = map[string]int32{
	"HEAD": 1, "NECK": 2, "SHOULDER": 3, "SHIRT": 4, "CHEST": 5, "WAIST": 6, "LEGS": 7, "FEET": 8,
	"WRIST": 9, "HANDS": 10, "FINGER_1": 11, "FINGER_2": 12, "TRINKET_1": 13, "TRINKET_2": 14,
	"BACK": 15, "CLOAK": 15, "MAIN_HAND": 16, "MAINHAND": 16, "WEAPON": 16, "TWOHWEAPON": 16,
	"OFF_HAND": 17, "OFFHAND": 17, "HOLDABLE": 17, "SHIELD": 17, "RANGED": 18, "TABARD": 19,
}

func packPages(ctx context.Context, pool *pgxpool.Pool) (int64, error) {
	rows, err := pool.Query(ctx, `SELECT edition FROM (
		SELECT edition FROM wc_serve.profile_seen
		UNION SELECT edition FROM wc.serve_item_applied
		UNION SELECT source_game FROM marketlens_import.character_armory_builds
		UNION SELECT source_game FROM marketlens_import.character_inspects
		UNION SELECT 'forever' WHERE EXISTS (SELECT 1 FROM marketlens_import.forever_armory_profiles)
	) e ORDER BY edition`)
	if err != nil {
		return 0, err
	}
	editions, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return 0, err
	}
	var n int64
	for _, ed := range editions {
		var wrote int64
		err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
			var err error
			wrote, err = packEdition(ctx, tx, ed)
			return err
		})
		if err != nil {
			return n, err
		}
		n += wrote
	}
	return n, nil
}

type dict struct {
	vals map[string][]string
	idx  map[string]map[string]int
}

func newDict() *dict {
	return &dict{vals: map[string][]string{}, idx: map[string]map[string]int{}}
}

func (d *dict) id(field, val string) int32 {
	if val == "" {
		return -1
	}
	if d.idx[field] == nil {
		d.idx[field] = map[string]int{}
	}
	if i, ok := d.idx[field][val]; ok {
		return int32(i)
	}
	i := len(d.vals[field])
	d.vals[field] = append(d.vals[field], val)
	d.idx[field][val] = i
	return int32(i)
}

type talentBuild struct {
	refs    []int32
	hybrid  bool
	talents []int32
	level   int
}

type talentPack struct {
	rows            []talentBuild
	values          *dict
	inspect, armory int64
}

type gearBuild struct {
	refs                   []int32
	level                  int
	slots, items, enchants []int32
}

type gearItem struct {
	id      int
	name    string
	quality int
}

type gearPack struct {
	rows            []gearBuild
	items           []gearItem
	values          *dict
	inspect, armory int64
}

func packEdition(ctx context.Context, tx pgx.Tx, edition string) (int64, error) {
	talents, names, err := readTalentBuilds(ctx, tx, edition)
	if err != nil {
		return 0, err
	}
	gear, err := readGearBuilds(ctx, tx, edition)
	if err != nil {
		return 0, err
	}
	for _, table := range []string{
		"wc.serve_talent_gear_meta", "wc.serve_talent_gear_coverage", "wc.serve_talent_gear_sources",
		"wc.serve_talent_page_values", "wc.serve_talent_page_names", "wc.serve_talent_page_rows",
		"wc.serve_gear_page_values", "wc.serve_gear_page_items", "wc.serve_gear_page_runes", "wc.serve_gear_page_rows",
	} {
		if _, err := tx.Exec(ctx, `DELETE FROM `+table+` WHERE source_game = $1`, edition); err != nil {
			return 0, err
		}
	}
	now := time.Now().Unix()
	if len(talents.rows) > 0 {
		if err := writeTalents(ctx, tx, edition, now, talents, names); err != nil {
			return 0, err
		}
	}
	if len(gear.rows) > 0 {
		if err := writeGear(ctx, tx, edition, now, gear); err != nil {
			return 0, err
		}
	}
	if err := feed.Invalidate(ctx, tx, "page", []string{"skin:talents:" + edition, "skin:gear:" + edition}); err != nil {
		return 0, err
	}
	return int64(len(talents.rows) + len(gear.rows)), nil
}

func backfillDone(ctx context.Context, tx pgx.Tx, edition string) bool {
	var done bool
	err := tx.QueryRow(ctx, `SELECT done FROM wc.serve_item_backfill WHERE edition = $1`, edition).Scan(&done)
	return err == nil && done
}

func readTalentBuilds(ctx context.Context, tx pgx.Tx, edition string) (talentPack, []string, error) {
	if backfillDone(ctx, tx, edition) {
		out, names, err := readProfileSeenTalents(ctx, tx, edition)
		if err != nil || len(out.rows) > 0 {
			return out, names, err
		}
		return readArmoryTalents(ctx, tx, edition)
	}
	out, names, err := readArmoryTalents(ctx, tx, edition)
	if err != nil || len(out.rows) > 0 {
		return out, names, err
	}
	return readProfileSeenTalents(ctx, tx, edition)
}

func readProfileSeenTalents(ctx context.Context, tx pgx.Tx, edition string) (talentPack, []string, error) {
	rows, err := tx.Query(ctx, `SELECT class_file, race, tree, provenance, level, talent_name
		FROM wc_serve.profile_seen WHERE edition = $1 ORDER BY key COLLATE "C"`, edition)
	if err != nil {
		return talentPack{}, nil, err
	}
	defer rows.Close()
	d := newDict()
	var names []string
	nameAt := map[string]int32{}
	out := talentPack{values: d}
	for rows.Next() {
		var cf, race, tree, prov string
		var level int
		var talentNames []string
		if err := rows.Scan(&cf, &race, &tree, &prov, &level, &talentNames); err != nil {
			return talentPack{}, nil, err
		}
		idx := make([]int32, 0, len(talentNames))
		for _, n := range talentNames {
			if n == "" {
				continue
			}
			at, ok := nameAt[n]
			if !ok {
				at = int32(len(names))
				nameAt[n] = at
				names = append(names, n)
			}
			idx = append(idx, at)
		}
		out.rows = append(out.rows, talentBuild{
			refs: []int32{
				d.id("classFile", cf), d.id("race", race), -1, -1,
				d.id("classification", tree), d.id("provenance", prov),
			},
			hybrid:  strings.EqualFold(tree, "hybrid"),
			talents: idx,
			level:   level,
		})
		if strings.Contains(strings.ToLower(prov), "armory") {
			out.armory++
		} else {
			out.inspect++
		}
	}
	if err := rows.Err(); err != nil {
		return talentPack{}, nil, err
	}
	return out, names, nil
}

func writeTalents(ctx context.Context, tx pgx.Tx, edition string, now int64, pack talentPack, names []string) error {
	if _, err := tx.Exec(ctx, `INSERT INTO wc.serve_talent_gear_meta (source_game, page, last_t) VALUES ($1,'talents',$2)`, edition, now); err != nil {
		return err
	}
	for pos, kv := range []struct {
		k, src string
		n      int64
	}{
		{"inspectUsed", "inspect", pack.inspect},
		{"armoryUsed", "armory", pack.armory},
	} {
		if _, err := tx.Exec(ctx, `INSERT INTO wc.serve_talent_gear_coverage (source_game, page, pos, key, n)
			VALUES ($1,'talents',$2,$3,$4)`, edition, pos, kv.k, kv.n); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO wc.serve_talent_gear_sources (source_game, page, pos, key, n)
			VALUES ($1,'talents',$2,$3,$4)`, edition, pos, kv.src, kv.n); err != nil {
			return err
		}
	}
	if err := writeValues(ctx, tx, "wc.serve_talent_page_values", edition, pack.values); err != nil {
		return err
	}
	for i, n := range names {
		if _, err := tx.Exec(ctx, `INSERT INTO wc.serve_talent_page_names (source_game, idx, name) VALUES ($1,$2,$3)`, edition, i, n); err != nil {
			return err
		}
	}
	for i, row := range pack.rows {
		if _, err := tx.Exec(ctx, `INSERT INTO wc.serve_talent_page_rows (source_game, idx, refs, level, hybrid, talents)
			VALUES ($1,$2,$3,$4,$5,$6)`, edition, i, row.refs, row.level, row.hybrid, row.talents); err != nil {
			return err
		}
	}
	return nil
}

func readGearBuilds(ctx context.Context, tx pgx.Tx, edition string) (gearPack, error) {
	pack := gearPack{values: newDict()}
	itemAt := map[int]int32{}
	if backfillDone(ctx, tx, edition) {
		if err := readAppliedGear(ctx, tx, edition, &pack, itemAt); err != nil {
			return gearPack{}, err
		}
		if pack.armory == 0 {
			if err := readArmoryGear(ctx, tx, edition, &pack, itemAt); err != nil {
				return gearPack{}, err
			}
		}
	} else {
		if err := readArmoryGear(ctx, tx, edition, &pack, itemAt); err != nil {
			return gearPack{}, err
		}
		if pack.armory == 0 {
			if err := readAppliedGear(ctx, tx, edition, &pack, itemAt); err != nil {
				return gearPack{}, err
			}
		}
	}
	if err := readInspectGear(ctx, tx, edition, &pack, itemAt); err != nil {
		return gearPack{}, err
	}
	return pack, nil
}

func readAppliedGear(ctx context.Context, tx pgx.Tx, edition string, pack *gearPack, itemAt map[int]int32) error {
	rows, err := tx.Query(ctx, `SELECT identity, item_id, slot, name, quality, class_file, race, faction, level, enchanted
		FROM wc.serve_item_applied WHERE edition = $1 ORDER BY identity, item_id`, edition)
	if err != nil {
		return err
	}
	defer rows.Close()
	var cur string
	var build gearBuild
	flush := func() {
		if cur == "" {
			return
		}
		if build.slots == nil {
			build.slots, build.items, build.enchants = []int32{}, []int32{}, []int32{}
		}
		pack.rows = append(pack.rows, build)
		pack.armory++
	}
	for rows.Next() {
		var ident, slot, name, cf, race, fac string
		var itemID, quality, level int
		var ench bool
		if err := rows.Scan(&ident, &itemID, &slot, &name, &quality, &cf, &race, &fac, &level, &ench); err != nil {
			return err
		}
		if ident != cur {
			flush()
			cur = ident
			build = gearBuild{refs: []int32{pack.values.id("classFile", cf), pack.values.id("race", race), -1, pack.values.id("faction", fac)}, level: level}
		}
		slotNo, ok := gearSlotNo[strings.ToUpper(slot)]
		if !ok {
			continue
		}
		at, seen := itemAt[itemID]
		if !seen {
			at = int32(len(pack.items))
			itemAt[itemID] = at
			pack.items = append(pack.items, gearItem{itemID, name, quality})
		}
		e := int32(0)
		if ench {
			e = 1
		}
		build.slots = append(build.slots, slotNo)
		build.items = append(build.items, at)
		build.enchants = append(build.enchants, e)
		if level > build.level {
			build.level = level
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	flush()
	return nil
}

func writeGear(ctx context.Context, tx pgx.Tx, edition string, now int64, pack gearPack) error {
	d := pack.values
	if d == nil {
		d = newDict()
	}
	if _, err := tx.Exec(ctx, `INSERT INTO wc.serve_talent_gear_meta (source_game, page, last_t) VALUES ($1,'gear',$2)`, edition, now); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `INSERT INTO wc.serve_talent_gear_sources (source_game, page, pos, key, n) VALUES
		($1,'gear',0,'inspect',$2), ($1,'gear',1,'armory',$3)`, edition, pack.inspect, pack.armory); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `INSERT INTO wc.serve_talent_gear_coverage (source_game, page, pos, key, n) VALUES
		($1,'gear',0,'inspectUsed',$2), ($1,'gear',1,'armoryUsed',$3)`, edition, pack.inspect, pack.armory); err != nil {
		return err
	}
	if err := writeValues(ctx, tx, "wc.serve_gear_page_values", edition, d); err != nil {
		return err
	}
	for i, it := range pack.items {
		if _, err := tx.Exec(ctx, `INSERT INTO wc.serve_gear_page_items (source_game, idx, item_id, name, quality, icon)
			VALUES ($1,$2,$3,$4,$5,'')`, edition, i, it.id, it.name, it.quality); err != nil {
			return err
		}
	}
	for i, row := range pack.rows {
		if _, err := tx.Exec(ctx, `INSERT INTO wc.serve_gear_page_rows
			(source_game, idx, refs, level, slots, items, enchants, runes)
			VALUES ($1,$2,$3,$4,$5,$6,$7,'{}')`,
			edition, i, row.refs, row.level, row.slots, row.items, row.enchants); err != nil {
			return err
		}
	}
	return nil
}

func writeValues(ctx context.Context, tx pgx.Tx, table, edition string, d *dict) error {
	for field, vals := range d.vals {
		for i, v := range vals {
			if _, err := tx.Exec(ctx, `INSERT INTO `+table+` (source_game, field, idx, val) VALUES ($1,$2,$3,$4)`,
				edition, field, i, v); err != nil {
				return err
			}
		}
	}
	return nil
}
