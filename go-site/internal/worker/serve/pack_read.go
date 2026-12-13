package serve

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"

	"wowcensus.io/go-site/internal/web"
)

// Readers for the talent and gear pages. With keys nil a reader reads the
// full build's window (the newest 20,000 Armory profiles, the newest 10,000
// inspected guids); with keys it reads exactly those source keys, which the
// keyed fold uses for one window member at a time. Both orders are explicit
// and total, so the full build and the fold place every row the same way.

// Window sizes (variables so tests can shrink them).
var (
	armoryPackLimit  = 20000
	inspectPackLimit = 10000
)

// Talent page modes and gear page modes; inspects are always part 1.
const (
	modeSeen    = "seen"
	modeRaw     = "raw"
	modeApplied = "applied"
	modeArmory  = "armory"
)

const inspectHasGear = `gear_json IS NOT NULL AND btrim(gear_json) NOT IN ('', '[]', 'null')`

// rankOrd orders ranks descending as fixed-width text.
func rankOrd(rank int64) string {
	return fmt.Sprintf("%016x", ^(uint64(rank) ^ (1 << 63)))
}

// charOrd orders characters by region, then numeric id.
func charOrd(region string, id int64) string {
	return region + ":" + fmt.Sprintf("%020d", id)
}

func charKey(region string, id int64) string {
	return region + ":" + strconv.FormatInt(id, 10)
}

func splitCharKeys(keys []string) (regions []string, ids []int64) {
	for _, k := range keys {
		i := strings.LastIndexByte(k, ':')
		if i <= 0 {
			continue
		}
		id, err := strconv.ParseInt(k[i+1:], 10, 64)
		if err != nil {
			continue
		}
		regions = append(regions, k[:i])
		ids = append(ids, id)
	}
	return regions, ids
}

// profileWindow is the Armory profile set as subquery s (region,
// character_id, class_id, race_name, faction, level, rank). For editions other
// than forever, $1 is the edition.
func profileWindow(edition string, keys []string) (string, []any) {
	cols := `region, character_id, class_id, race_name, faction, level, wc.serve_pack_rank(last_login_at, false) AS rank`
	order := `ORDER BY last_login_at DESC NULLS LAST, (region || ':' || character_id) COLLATE "C"`
	if edition == "forever" {
		if keys == nil {
			return `(SELECT ` + cols + ` FROM marketlens_import.forever_armory_profiles ` + order + ` LIMIT $1) s`,
				[]any{armoryPackLimit}
		}
		r, ids := splitCharKeys(keys)
		return `(SELECT ` + cols + ` FROM marketlens_import.forever_armory_profiles
			WHERE (region, character_id) IN (SELECT r, c FROM unnest($1::text[], $2::bigint[]) u(r, c))) s`, []any{r, ids}
	}
	if keys == nil {
		return `(SELECT ` + cols + ` FROM marketlens_import.character_armory_profiles WHERE source_game = $1 ` + order + ` LIMIT $2) s`,
			[]any{edition, armoryPackLimit}
	}
	r, ids := splitCharKeys(keys)
	return `(SELECT ` + cols + ` FROM marketlens_import.character_armory_profiles
		WHERE source_game = $1 AND (region, character_id) IN (SELECT r, c FROM unnest($2::text[], $3::bigint[]) u(r, c))) s`,
		[]any{edition, r, ids}
}

func addPacked(out *talentPack, names *[]string, nameAt map[string]int32, c Contribution, faction string, part int16, key, ord string) {
	idx := make([]int32, 0, len(c.Talents))
	for _, t := range c.Talents {
		if t.Name == "" {
			continue
		}
		at, ok := nameAt[t.Name]
		if !ok {
			at = int32(len(*names))
			nameAt[t.Name] = at
			*names = append(*names, t.Name)
		}
		idx = append(idx, at)
	}
	tree := c.buildTree()
	armory := strings.Contains(strings.ToLower(c.Provenance), "armory")
	out.rows = append(out.rows, talentBuild{
		part: part, key: key, ord: ord, armory: armory,
		refs: []int32{
			out.values.id("classFile", c.ClassFile), out.values.id("race", c.Race), -1, out.values.id("faction", faction),
			out.values.id("classification", tree), out.values.id("provenance", c.Provenance),
		},
		hybrid:  strings.EqualFold(tree, "hybrid"),
		talents: idx,
		level:   c.Level,
	})
	if armory {
		out.armory++
	} else {
		out.inspect++
	}
}

// readTalentBuilds is the full build's talents page and the mode it chose.
func readTalentBuilds(ctx context.Context, tx pgx.Tx, edition string) (string, talentPack, []string, error) {
	raw := func() (talentPack, []string, error) {
		out := talentPack{values: newDict()}
		var names []string
		nameAt := map[string]int32{}
		if err := readRawTalents(ctx, tx, edition, nil, &out, &names, nameAt); err != nil {
			return talentPack{}, nil, err
		}
		if err := readInspectTalents(ctx, tx, edition, nil, &out, &names, nameAt); err != nil {
			return talentPack{}, nil, err
		}
		return out, names, nil
	}
	seen := func() (talentPack, []string, error) {
		out := talentPack{values: newDict()}
		var names []string
		err := readSeenTalents(ctx, tx, edition, nil, &out, &names, map[string]int32{})
		return out, names, err
	}
	if backfillDone(ctx, tx, edition) {
		out, names, err := seen()
		if err != nil || len(out.rows) > 0 {
			return modeSeen, out, names, err
		}
		out, names, err = raw()
		return modeRaw, out, names, err
	}
	out, names, err := raw()
	if err != nil || len(out.rows) > 0 {
		return modeRaw, out, names, err
	}
	out, names, err = seen()
	if err == nil && len(out.rows) > 0 {
		return modeSeen, out, names, nil
	}
	return modeRaw, out, names, err
}

// readGearBuilds is the full build's gear page and the mode it chose.
func readGearBuilds(ctx context.Context, tx pgx.Tx, edition string, exact bool) (string, *gearPack, error) {
	pack := newGearPack(exact)
	mode := modeApplied
	if backfillDone(ctx, tx, edition) {
		if err := readAppliedGear(ctx, tx, edition, nil, pack); err != nil {
			return "", nil, err
		}
		if pack.armory == 0 {
			mode = modeArmory
			if err := readArmoryGear(ctx, tx, edition, nil, pack); err != nil {
				return "", nil, err
			}
		}
	} else {
		mode = modeArmory
		if err := readArmoryGear(ctx, tx, edition, nil, pack); err != nil {
			return "", nil, err
		}
		if pack.armory == 0 {
			if err := readAppliedGear(ctx, tx, edition, nil, pack); err != nil {
				return "", nil, err
			}
			if pack.armory > 0 {
				mode = modeApplied
			}
		}
	}
	if err := readInspectGear(ctx, tx, edition, nil, pack); err != nil {
		return "", nil, err
	}
	return mode, pack, nil
}

// readSeenTalents reads profile_seen rows (part 0 in mode seen).
func readSeenTalents(ctx context.Context, tx pgx.Tx, edition string, keys []string, out *talentPack, names *[]string, nameAt map[string]int32) error {
	q := `SELECT key, class_file, race, tree, provenance, level, talent_name
		FROM wc_serve.profile_seen WHERE edition = $1`
	args := []any{edition}
	if keys != nil {
		q += ` AND key = ANY($2)`
		args = append(args, keys)
	}
	rows, err := tx.Query(ctx, q+` ORDER BY key COLLATE "C"`, args...)
	if err != nil {
		return err
	}
	defer rows.Close()
	d := out.values
	for rows.Next() {
		var key, cf, race, tree, prov string
		var level int
		var talentNames []string
		if err := rows.Scan(&key, &cf, &race, &tree, &prov, &level, &talentNames); err != nil {
			return err
		}
		idx := make([]int32, 0, len(talentNames))
		for _, n := range talentNames {
			if n == "" {
				continue
			}
			at, ok := nameAt[n]
			if !ok {
				at = int32(len(*names))
				nameAt[n] = at
				*names = append(*names, n)
			}
			idx = append(idx, at)
		}
		armory := strings.Contains(strings.ToLower(prov), "armory")
		out.rows = append(out.rows, talentBuild{
			key: key, ord: key, armory: armory,
			refs: []int32{
				d.id("classFile", cf), d.id("race", race), -1, -1,
				d.id("classification", tree), d.id("provenance", prov),
			},
			hybrid:  strings.EqualFold(tree, "hybrid"),
			talents: idx,
			level:   level,
		})
		if armory {
			out.armory++
		} else {
			out.inspect++
		}
	}
	return rows.Err()
}

// readRawTalents reads Armory builds (part 0 in mode raw).
func readRawTalents(ctx context.Context, tx pgx.Tx, edition string, keys []string, out *talentPack, names *[]string, nameAt map[string]int32) error {
	if edition == "forever" {
		return readForeverTalents(ctx, tx, keys, out, names, nameAt)
	}
	from, args := profileWindow(edition, keys)
	rows, err := tx.Query(ctx, `SELECT s.region, s.character_id, s.rank, s.class_id, s.race_name, s.faction, s.level,
			b.active_spec_id, b.active_spec_name, b.spec_id, b.class_tree, b.hero_tree,
			b.trees, b.entries, b.refs, b.ranks
		FROM `+from+`
		JOIN LATERAL (
			SELECT active_spec_id, active_spec_name, spec_id, class_tree, hero_tree, trees, entries, refs, ranks
			FROM marketlens_import.character_armory_builds b
			WHERE b.source_game = $1 AND b.region = s.region AND b.character_id = s.character_id
			ORDER BY b.snapshot_at DESC
			LIMIT 1
		) b ON true
		ORDER BY s.rank DESC, (s.region || ':' || s.character_id) COLLATE "C"`, args...)
	if err != nil {
		if missingRelation(err) {
			return nil
		}
		return err
	}
	type raw struct {
		region                          string
		charID, rank                    int64
		classID                         *int
		race, faction                   *string
		level                           *int
		active, spec                    *int
		activeName, classTree, heroTree *string
		trees, ranks                    []int16
		entries, refs                   []int32
	}
	var list []raw
	seenRef := map[int32]bool{}
	var all []int32
	for rows.Next() {
		var r raw
		if err := rows.Scan(&r.region, &r.charID, &r.rank, &r.classID, &r.race, &r.faction, &r.level, &r.active, &r.activeName, &r.spec,
			&r.classTree, &r.heroTree, &r.trees, &r.entries, &r.refs, &r.ranks); err != nil {
			rows.Close()
			return err
		}
		for _, id := range r.refs {
			if !seenRef[id] {
				seenRef[id] = true
				all = append(all, id)
			}
		}
		list = append(list, r)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return err
	}
	rows.Close()
	refNames, err := talentRefs(ctx, tx, all)
	if err != nil {
		if missingRelation(err) {
			refNames = map[int32]refName{}
		} else {
			return err
		}
	}
	for _, r := range list {
		specID := r.active
		if specID == nil {
			specID = r.spec
		}
		picked := buildTalents(r.trees, r.entries, r.refs, r.ranks, refNames, textOf(r.activeName), textOf(r.classTree), textOf(r.heroTree))
		name, talents, points := web.ClassifyBuild(edition, classOf(r.classID), specID, picked)
		c := Contribution{ClassFile: classOf(r.classID), Race: textOf(r.race), Classification: name, Provenance: "armory",
			Level: intOf(r.level), Talents: toTalents(talents), Points: toPoints(points)}
		if !c.kept(edition) {
			continue
		}
		key := charKey(r.region, r.charID)
		addPacked(out, names, nameAt, c, textOf(r.faction), 0, key, rankOrd(r.rank)+key)
	}
	return nil
}

func readForeverTalents(ctx context.Context, tx pgx.Tx, keys []string, out *talentPack, names *[]string, nameAt map[string]int32) error {
	from, args := profileWindow("forever", keys)
	rows, err := tx.Query(ctx, `SELECT s.region, s.character_id, coalesce(s.class_id, 0), coalesce(s.race_name, ''), coalesce(s.faction, ''), coalesce(s.level, 0),
			coalesce(t.specialization_name, ''), coalesce(t.talent_name, '')
		FROM `+from+`
		JOIN LATERAL (
			SELECT max(snapshot_at) AS snapshot_at
			FROM marketlens_import.forever_armory_talents t
			WHERE t.region = s.region AND t.character_id = s.character_id
		) l ON l.snapshot_at IS NOT NULL
		JOIN marketlens_import.forever_armory_talents t
		  ON t.region = s.region AND t.character_id = s.character_id AND t.snapshot_at = l.snapshot_at AND t.is_active
		WHERE t.talent_name IS NOT NULL
		ORDER BY s.region, s.character_id, t.talent_index, t.group_index, t.specialization_index`, args...)
	if err != nil {
		if missingRelation(err) {
			return nil
		}
		return err
	}
	defer rows.Close()
	var curRegion, curFac string
	var curID int64
	started := false
	var c Contribution
	flush := func() {
		if !started || !c.kept("forever") {
			return
		}
		addPacked(out, names, nameAt, c, curFac, 0, charKey(curRegion, curID), charOrd(curRegion, curID))
	}
	for rows.Next() {
		var region, race, fac, spec, talent string
		var charID int64
		var classID, level int
		if err := rows.Scan(&region, &charID, &classID, &race, &fac, &level, &spec, &talent); err != nil {
			return err
		}
		if !started || region != curRegion || charID != curID {
			flush()
			started, curRegion, curID, curFac = true, region, charID, fac
			c = Contribution{ClassFile: classFile[classID], Race: race, Classification: spec, Provenance: "armory", Level: level}
		}
		if talent != "" {
			c.Talents = append(c.Talents, Talent{Name: talent, Rank: 1, Max: 1})
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	flush()
	return nil
}

// inspectWindow selects each guid's newest inspect (newest with gear when
// gear) and orders as the full build did; keys restricts it to those guids.
func inspectWindow(cols, edition string, keys []string, gear bool) (string, []any) {
	pick, order, rank, filter := `inspected_at DESC`, `inspected_at DESC`, `true`, ``
	if gear {
		pick, order, rank, filter = `inspected_at DESC NULLS LAST`, `inspected_at DESC NULLS LAST`, `false`, ` AND `+inspectHasGear
	}
	args := []any{edition, inspectPackLimit}
	if keys != nil {
		filter += ` AND guid = ANY($3)`
		args = append(args, keys)
	}
	return `SELECT guid, wc.serve_pack_rank(inspected_at, ` + rank + `), ` + cols + `
		FROM (
			SELECT DISTINCT ON (guid) guid, ` + cols + `, inspected_at
			FROM marketlens_import.character_inspects
			WHERE source_game = $1` + filter + `
			ORDER BY guid, ` + pick + `, captured_at DESC
		) i
		ORDER BY ` + order + `, guid COLLATE "C"
		LIMIT $2`, args
}

func readInspectTalents(ctx context.Context, tx pgx.Tx, edition string, keys []string, out *talentPack, names *[]string, nameAt map[string]int32) error {
	q, args := inspectWindow(`class_file, race, faction, game, level, raw_spec_id, nodes_json`, edition, keys, false)
	rows, err := tx.Query(ctx, q, args...)
	if err != nil {
		if missingRelation(err) {
			return nil
		}
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var guid string
		var rank int64
		var cf, race, fac, game, nodes *string
		var level, spec *int64
		if err := rows.Scan(&guid, &rank, &cf, &race, &fac, &game, &level, &spec, &nodes); err != nil {
			return err
		}
		faction := inspectFaction(textOf(fac), textOf(game))
		var specID *int
		if spec != nil {
			v := int(*spec)
			specID = &v
		}
		name, talents, points := web.ClassifyBuild(edition, textOf(cf), specID, web.TalentsFromNodes(textOf(nodes)))
		c := Contribution{ClassFile: textOf(cf), Race: textOf(race), Classification: name, Provenance: "inspect", Level: intOf64(level),
			Talents: toTalents(talents), Points: toPoints(points)}
		if !c.kept(edition) {
			continue
		}
		addPacked(out, names, nameAt, c, faction, 1, guid, rankOrd(rank)+guid)
	}
	return rows.Err()
}

func inspectFaction(fac, game string) string {
	if fac == "" {
		if strings.HasSuffix(game, "-Alliance") {
			return "Alliance"
		} else if strings.HasSuffix(game, "-Horde") {
			return "Horde"
		}
	}
	return fac
}

// readAppliedGear reads serve_item_applied (part 0 in mode applied).
func readAppliedGear(ctx context.Context, tx pgx.Tx, edition string, keys []string, pack *gearPack) error {
	q := `SELECT identity, item_id, slot, name, quality, class_file, race, faction, level, enchanted
		FROM wc.serve_item_applied WHERE edition = $1`
	args := []any{edition}
	if keys != nil {
		q += ` AND identity = ANY($2)`
		args = append(args, keys)
	}
	rows, err := tx.Query(ctx, q+` ORDER BY identity COLLATE "C", item_id`, args...)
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
			build = gearBuild{key: ident, ord: ident,
				refs: []int32{pack.values.id("classFile", cf), pack.values.id("race", race), -1, pack.values.id("faction", fac)}, level: level}
		}
		slotNo, ok := gearSlotNo[strings.ToUpper(slot)]
		if !ok {
			continue
		}
		at := pack.item(gearItem{itemID, name, quality})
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

// readArmoryGear reads the Armory window's gear (part 0 in mode armory).
func readArmoryGear(ctx context.Context, tx pgx.Tx, edition string, keys []string, pack *gearPack) error {
	from, args := profileWindow(edition, keys)
	join := `JOIN marketlens_import.character_armory_gear g
		  ON g.source_game = $1 AND g.region = s.region AND g.character_id = s.character_id
		LEFT JOIN marketlens_import.armory_item_variants v ON v.variant_id = g.variant_id`
	if edition == "forever" {
		join = `JOIN marketlens_import.forever_armory_gear g ON g.region = s.region AND g.character_id = s.character_id
			LEFT JOIN marketlens_import.forever_armory_item_variants v ON v.variant_id = g.variant_id`
	}
	rows, err := tx.Query(ctx, `SELECT s.region, s.character_id, g.item_id,
			coalesce(nullif(g.slot_type, ''), nullif(g.slot_name, ''), ''),
			coalesce(v.name, ''), coalesce(v.quality, ''),
			coalesce(s.class_id, 0), coalesce(s.race_name, ''), coalesce(s.faction, ''), coalesce(s.level, 0),
			coalesce(cardinality(g.enchants), 0) > 0
		FROM `+from+`
		`+join+`
		ORDER BY s.region, s.character_id, g.item_id, g.ord`, args...)
	if err != nil {
		if missingRelation(err) {
			return nil
		}
		return err
	}
	defer rows.Close()
	var curRegion string
	var curID int64
	started := false
	var build gearBuild
	flush := func() {
		if !started {
			return
		}
		if build.slots == nil {
			build.slots, build.items, build.enchants = []int32{}, []int32{}, []int32{}
		}
		pack.rows = append(pack.rows, build)
		pack.armory++
	}
	for rows.Next() {
		var region, slot, name, quality, race, fac string
		var charID int64
		var itemID, classID, level int
		var ench bool
		if err := rows.Scan(&region, &charID, &itemID, &slot, &name, &quality, &classID, &race, &fac, &level, &ench); err != nil {
			return err
		}
		if !started || region != curRegion || charID != curID {
			flush()
			started, curRegion, curID = true, region, charID
			build = gearBuild{key: charKey(region, charID), ord: charOrd(region, charID),
				refs: []int32{pack.values.id("classFile", classFile[classID]), pack.values.id("race", race), -1, pack.values.id("faction", fac)}, level: level}
		}
		slotNo, ok := gearSlotNo[strings.ToUpper(slot)]
		if !ok {
			continue
		}
		at := pack.item(gearItem{itemID, name, qualityOf(quality)})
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

// readInspectGear reads the newest inspect with gear per guid (part 1).
func readInspectGear(ctx context.Context, tx pgx.Tx, edition string, keys []string, pack *gearPack) error {
	q, args := inspectWindow(`class_file, race, faction, game, level, gear_json`, edition, keys, true)
	rows, err := tx.Query(ctx, q, args...)
	if err != nil {
		if missingRelation(err) {
			return nil
		}
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var guid string
		var rank int64
		var cf, race, fac, game, raw *string
		var level *int64
		if err := rows.Scan(&guid, &rank, &cf, &race, &fac, &game, &level, &raw); err != nil {
			return err
		}
		var items []map[string]any
		if err := json.Unmarshal([]byte(textOf(raw)), &items); err != nil || len(items) == 0 {
			continue
		}
		build := gearBuild{part: 1, key: guid, ord: rankOrd(rank) + guid,
			refs:  []int32{pack.values.id("classFile", textOf(cf)), pack.values.id("race", textOf(race)), -1, pack.values.id("faction", inspectFaction(textOf(fac), textOf(game)))},
			level: intOf64(level),
		}
		for _, it := range items {
			slotNo := inspectGearSlot(it["slot"])
			itemID := inspectGearInt(it["id"])
			if slotNo == 0 || itemID <= 0 {
				continue
			}
			name, _ := it["name"].(string)
			if name == "" {
				name = "item:" + strconv.Itoa(itemID)
			}
			quality := 1
			if q, ok := inspectGearQuality(it["quality"]); ok {
				quality = q
			}
			at := pack.item(gearItem{itemID, name, quality})
			e := int32(0)
			if inspectGearEnchant(it["enchant"]) {
				e = 1
			}
			build.slots = append(build.slots, slotNo)
			build.items = append(build.items, at)
			build.enchants = append(build.enchants, e)
		}
		if len(build.slots) == 0 {
			continue
		}
		pack.rows = append(pack.rows, build)
		pack.inspect++
	}
	return rows.Err()
}
