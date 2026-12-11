package serve

import (
	"context"
	"encoding/json"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"

	"wowcensus.io/go-site/internal/web"
)

// The talent and gear pages show the newest profiles, the same bound PHP uses.
const (
	armoryPackLimit  = 20000
	inspectPackLimit = 10000
)

func addPacked(out *talentPack, names *[]string, nameAt map[string]int32, c Contribution, faction string) {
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
	out.rows = append(out.rows, talentBuild{
		refs: []int32{
			out.values.id("classFile", c.ClassFile), out.values.id("race", c.Race), -1, out.values.id("faction", faction),
			out.values.id("classification", tree), out.values.id("provenance", c.Provenance),
		},
		hybrid:  strings.EqualFold(tree, "hybrid"),
		talents: idx,
		level:   c.Level,
	})
	if strings.Contains(strings.ToLower(c.Provenance), "armory") {
		out.armory++
	} else {
		out.inspect++
	}
}

func readArmoryTalents(ctx context.Context, tx pgx.Tx, edition string) (talentPack, []string, error) {
	if edition == "forever" {
		return readForeverTalents(ctx, tx)
	}
	d := newDict()
	out := talentPack{values: d}
	var names []string
	nameAt := map[string]int32{}
	if err := readArmoryBuildRows(ctx, tx, edition, &out, &names, nameAt); err != nil {
		return talentPack{}, nil, err
	}
	if err := readInspectRows(ctx, tx, edition, &out, &names, nameAt); err != nil {
		return talentPack{}, nil, err
	}
	return out, names, nil
}

func readArmoryBuildRows(ctx context.Context, tx pgx.Tx, edition string, out *talentPack, names *[]string, nameAt map[string]int32) error {
	rows, err := tx.Query(ctx, `SELECT s.class_id, s.race_name, s.faction, s.level,
			b.active_spec_id, b.active_spec_name, b.spec_id, b.class_tree, b.hero_tree,
			b.trees, b.entries, b.refs, b.ranks
		FROM (
			SELECT class_id, race_name, faction, level, region, character_id
			FROM marketlens_import.character_armory_profiles
			WHERE source_game = $1
			ORDER BY last_login_at DESC NULLS LAST
			LIMIT $2
		) s
		JOIN LATERAL (
			SELECT active_spec_id, active_spec_name, spec_id, class_tree, hero_tree, trees, entries, refs, ranks
			FROM marketlens_import.character_armory_builds b
			WHERE b.source_game = $1 AND b.region = s.region AND b.character_id = s.character_id
			ORDER BY b.snapshot_at DESC
			LIMIT 1
		) b ON true`, edition, armoryPackLimit)
	if err != nil {
		if missingRelation(err) {
			return nil
		}
		return err
	}
	type raw struct {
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
		if err := rows.Scan(&r.classID, &r.race, &r.faction, &r.level, &r.active, &r.activeName, &r.spec, &r.classTree, &r.heroTree,
			&r.trees, &r.entries, &r.refs, &r.ranks); err != nil {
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
		addPacked(out, names, nameAt, c, textOf(r.faction))
	}
	return nil
}

func readInspectRows(ctx context.Context, tx pgx.Tx, edition string, out *talentPack, names *[]string, nameAt map[string]int32) error {
	rows, err := tx.Query(ctx, `SELECT class_file, coalesce(race, ''), coalesce(faction, ''), coalesce(game, ''), level, raw_spec_id, nodes_json
		FROM (
			SELECT DISTINCT ON (guid) class_file, race, faction, game, level, raw_spec_id, nodes_json, inspected_at
			FROM marketlens_import.character_inspects
			WHERE source_game = $1
			ORDER BY guid, inspected_at DESC
		) i
		ORDER BY inspected_at DESC
		LIMIT $2`, edition, inspectPackLimit)
	if err != nil {
		if missingRelation(err) {
			return nil
		}
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var cf, race, fac, game, nodes string
		var level, spec *int64
		if err := rows.Scan(&cf, &race, &fac, &game, &level, &spec, &nodes); err != nil {
			return err
		}
		if fac == "" {
			if strings.HasSuffix(game, "-Alliance") {
				fac = "Alliance"
			} else if strings.HasSuffix(game, "-Horde") {
				fac = "Horde"
			}
		}
		var specID *int
		if spec != nil {
			v := int(*spec)
			specID = &v
		}
		name, talents, points := web.ClassifyBuild(edition, cf, specID, web.TalentsFromNodes(nodes))
		c := Contribution{ClassFile: cf, Race: race, Classification: name, Provenance: "inspect", Level: intOf64(level),
			Talents: toTalents(talents), Points: toPoints(points)}
		if !c.kept(edition) {
			continue
		}
		addPacked(out, names, nameAt, c, fac)
	}
	return rows.Err()
}

func readForeverTalents(ctx context.Context, tx pgx.Tx) (talentPack, []string, error) {
	rows, err := tx.Query(ctx, `SELECT s.region, s.character_id, coalesce(s.class_id, 0), coalesce(s.race_name, ''), coalesce(s.faction, ''), coalesce(s.level, 0),
			coalesce(t.specialization_name, ''), coalesce(t.talent_name, '')
		FROM (
			SELECT region, character_id, class_id, race_name, faction, level
			FROM marketlens_import.forever_armory_profiles
			ORDER BY last_login_at DESC NULLS LAST
			LIMIT $1
		) s
		JOIN LATERAL (
			SELECT max(snapshot_at) AS snapshot_at
			FROM marketlens_import.forever_armory_talents t
			WHERE t.region = s.region AND t.character_id = s.character_id
		) l ON l.snapshot_at IS NOT NULL
		JOIN marketlens_import.forever_armory_talents t
		  ON t.region = s.region AND t.character_id = s.character_id AND t.snapshot_at = l.snapshot_at AND t.is_active
		WHERE t.talent_name IS NOT NULL
		ORDER BY s.region, s.character_id, t.talent_index`, armoryPackLimit)
	if err != nil {
		if missingRelation(err) {
			return talentPack{}, nil, nil
		}
		return talentPack{}, nil, err
	}
	d := newDict()
	out := talentPack{values: d}
	var names []string
	nameAt := map[string]int32{}
	var cur, curFac string
	var c Contribution
	flush := func() {
		if cur == "" || !c.kept("forever") {
			return
		}
		addPacked(&out, &names, nameAt, c, curFac)
	}
	for rows.Next() {
		var region, race, fac, spec, talent string
		var charID int64
		var classID, level int
		if err := rows.Scan(&region, &charID, &classID, &race, &fac, &level, &spec, &talent); err != nil {
			rows.Close()
			return talentPack{}, nil, err
		}
		id := region + "\t" + strconv.FormatInt(charID, 10)
		if id != cur {
			flush()
			cur, curFac = id, fac
			c = Contribution{ClassFile: classFile[classID], Race: race, Classification: spec, Provenance: "armory", Level: level}
		}
		if talent != "" {
			c.Talents = append(c.Talents, Talent{Name: talent, Rank: 1, Max: 1})
		}
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return talentPack{}, nil, err
	}
	rows.Close()
	flush()
	if err := readInspectRows(ctx, tx, "forever", &out, &names, nameAt); err != nil {
		return talentPack{}, nil, err
	}
	return out, names, nil
}

func readArmoryGear(ctx context.Context, tx pgx.Tx, edition string, pack *gearPack, itemAt map[int]int32) error {
	q := `SELECT s.region || ':' || s.character_id::text, g.item_id,
			coalesce(nullif(g.slot_type, ''), nullif(g.slot_name, ''), ''),
			coalesce(v.name, ''), coalesce(v.quality, ''),
			coalesce(s.class_id, 0), coalesce(s.race_name, ''), coalesce(s.faction, ''), coalesce(s.level, 0),
			coalesce(cardinality(g.enchants), 0) > 0
		FROM (
			SELECT region, character_id, class_id, race_name, faction, level
			FROM marketlens_import.character_armory_profiles
			WHERE source_game = $1
			ORDER BY last_login_at DESC NULLS LAST
			LIMIT $2
		) s
		JOIN marketlens_import.character_armory_gear g
		  ON g.source_game = $1 AND g.region = s.region AND g.character_id = s.character_id
		LEFT JOIN marketlens_import.armory_item_variants v ON v.variant_id = g.variant_id
		ORDER BY s.region, s.character_id, g.item_id`
	args := []any{edition, armoryPackLimit}
	if edition == "forever" {
		q = `SELECT s.region || ':' || s.character_id::text, g.item_id,
				coalesce(nullif(g.slot_type, ''), nullif(g.slot_name, ''), ''),
				coalesce(v.name, ''), coalesce(v.quality, ''),
				coalesce(s.class_id, 0), coalesce(s.race_name, ''), coalesce(s.faction, ''), coalesce(s.level, 0),
				coalesce(cardinality(g.enchants), 0) > 0
			FROM (
				SELECT region, character_id, class_id, race_name, faction, level
				FROM marketlens_import.forever_armory_profiles
				ORDER BY last_login_at DESC NULLS LAST
				LIMIT $1
			) s
			JOIN marketlens_import.forever_armory_gear g USING (region, character_id)
			LEFT JOIN marketlens_import.forever_armory_item_variants v ON v.variant_id = g.variant_id
			ORDER BY s.region, s.character_id, g.item_id`
		args = []any{armoryPackLimit}
	}
	rows, err := tx.Query(ctx, q, args...)
	if err != nil {
		if missingRelation(err) {
			return nil
		}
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
		var ident, slot, name, quality, race, fac string
		var itemID, classID, level int
		var ench bool
		if err := rows.Scan(&ident, &itemID, &slot, &name, &quality, &classID, &race, &fac, &level, &ench); err != nil {
			return err
		}
		if ident != cur {
			flush()
			cur = ident
			build = gearBuild{refs: []int32{pack.values.id("classFile", classFile[classID]), pack.values.id("race", race), -1, pack.values.id("faction", fac)}, level: level}
		}
		slotNo, ok := gearSlotNo[strings.ToUpper(slot)]
		if !ok {
			continue
		}
		at, seen := itemAt[itemID]
		if !seen {
			at = int32(len(pack.items))
			itemAt[itemID] = at
			pack.items = append(pack.items, gearItem{itemID, name, qualityOf(quality)})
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

func readInspectGear(ctx context.Context, tx pgx.Tx, edition string, pack *gearPack, itemAt map[int]int32) error {
	rows, err := tx.Query(ctx, `SELECT coalesce(class_file, ''), coalesce(race, ''), coalesce(faction, ''), coalesce(game, ''), coalesce(level, 0), gear_json
		FROM (
			SELECT DISTINCT ON (guid) class_file, race, faction, game, level, gear_json, inspected_at
			FROM marketlens_import.character_inspects
			WHERE source_game = $1
			  AND gear_json IS NOT NULL AND btrim(gear_json) NOT IN ('', '[]', 'null')
			ORDER BY guid, inspected_at DESC NULLS LAST
		) i
		ORDER BY inspected_at DESC NULLS LAST
		LIMIT $2`, edition, inspectPackLimit)
	if err != nil {
		if missingRelation(err) {
			return nil
		}
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var cf, race, fac, game, raw string
		var level int
		if err := rows.Scan(&cf, &race, &fac, &game, &level, &raw); err != nil {
			return err
		}
		if fac == "" {
			if strings.HasSuffix(game, "-Alliance") {
				fac = "Alliance"
			} else if strings.HasSuffix(game, "-Horde") {
				fac = "Horde"
			}
		}
		var items []map[string]any
		if err := json.Unmarshal([]byte(raw), &items); err != nil || len(items) == 0 {
			continue
		}
		build := gearBuild{
			refs:  []int32{pack.values.id("classFile", cf), pack.values.id("race", race), -1, pack.values.id("faction", fac)},
			level: level,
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
			at, seen := itemAt[itemID]
			if !seen {
				at = int32(len(pack.items))
				itemAt[itemID] = at
				pack.items = append(pack.items, gearItem{itemID, name, quality})
			}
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

func inspectGearSlot(v any) int32 {
	switch x := v.(type) {
	case float64:
		n := int32(x)
		if n >= 1 && n <= 19 {
			return n
		}
	case string:
		if n, err := strconv.Atoi(strings.TrimSpace(x)); err == nil && n >= 1 && n <= 19 {
			return int32(n)
		}
		if n, ok := gearSlotNo[strings.ToUpper(strings.TrimSpace(x))]; ok {
			return n
		}
	}
	return 0
}

func inspectGearInt(v any) int {
	switch x := v.(type) {
	case float64:
		return int(x)
	case string:
		n, _ := strconv.Atoi(strings.TrimSpace(x))
		return n
	}
	return 0
}

func inspectGearQuality(v any) (int, bool) {
	switch x := v.(type) {
	case float64:
		return int(x), true
	case string:
		if strings.TrimSpace(x) != "" {
			return qualityOf(x), true
		}
	}
	return 0, false
}

func inspectGearEnchant(v any) bool {
	switch x := v.(type) {
	case bool:
		return x
	case float64:
		return x != 0
	case string:
		return x != "" && x != "0"
	case nil:
		return false
	}
	return true
}
