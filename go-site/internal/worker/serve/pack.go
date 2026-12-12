package serve

import (
	"context"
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

// Each built row carries its source key (profile key, identity, guid or
// region:character_id) and its place in the full build's order: part, then
// ord in byte order. The keyed fold (pack_fold.go) stores rows by key.
type talentBuild struct {
	part     int16
	key, ord string
	armory   bool
	refs     []int32
	hybrid   bool
	talents  []int32
	level    int
}

type talentPack struct {
	rows            []talentBuild
	values          *dict
	inspect, armory int64
}

type gearBuild struct {
	part                   int16
	key, ord               string
	refs                   []int32
	level                  int
	slots, items, enchants []int32
}

type gearItem struct {
	id      int
	name    string
	quality int
}

// gearPack numbers items by id at first use (the full build's dictionary), or
// by full content when exact (the keyed fold, whose page reader picks each
// id's first use itself).
type gearPack struct {
	rows            []gearBuild
	items           []gearItem
	values          *dict
	inspect, armory int64
	exact           bool
	byID            map[int]int32
	byItem          map[gearItem]int32
}

func newGearPack(exact bool) *gearPack {
	return &gearPack{values: newDict(), exact: exact, byID: map[int]int32{}, byItem: map[gearItem]int32{}}
}

func (p *gearPack) item(it gearItem) int32 {
	if p.exact {
		if at, ok := p.byItem[it]; ok {
			return at
		}
		at := int32(len(p.items))
		p.byItem[it] = at
		p.items = append(p.items, it)
		return at
	}
	if at, ok := p.byID[it.id]; ok {
		return at
	}
	at := int32(len(p.items))
	p.byID[it.id] = at
	p.items = append(p.items, it)
	return at
}

func packEdition(ctx context.Context, tx pgx.Tx, edition string) (int64, error) {
	_, talents, names, err := readTalentBuilds(ctx, tx, edition)
	if err != nil {
		return 0, err
	}
	_, gear, err := readGearBuilds(ctx, tx, edition, false)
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

func writeGear(ctx context.Context, tx pgx.Tx, edition string, now int64, pack *gearPack) error {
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
