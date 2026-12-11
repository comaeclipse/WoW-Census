package web

import (
	"context"
	_ "embed"
	"encoding/json"
	"log"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"wowcensus.io/go-site/internal/store"
)

// Talent and gear samples for editions without stored pages: a port of Inspects.php describe_build(),
// Data.php normalize_inspect_rows(), character_armory_records(), merge_talent_records().

var (
	//go:embed data/forever-talents.json
	foreverTalentsJSON []byte
	//go:embed data/tbc-talents.json
	tbcTalentsJSON []byte
	//go:embed data/classic-talents.json
	classicTalentsJSON []byte
	//go:embed data/mop-talent-icons.json
	mopTalentIconsJSON []byte
	//go:embed data/retail-talent-icons.json
	retailTalentIconsJSON []byte
)

type catNode struct {
	Node      int    `json:"node"`
	ClassFile string `json:"classFile"`
	Branch    string `json:"branch"`
	Tab       int    `json:"tab"`
	Spell     int    `json:"spell"`
	Max       int    `json:"max"`
	Icon      string `json:"icon"`
}

type heroTree struct {
	Name  string `json:"name"`
	Icon  string `json:"icon"`
	Nodes []int  `json:"nodes"`
}

type talentCatalogs struct {
	forever, tbc, classic map[int]catNode
	mop, retail           map[string]string
	heroChoices           map[string][]string
	heroTrees             map[string]heroTree
}

var catalogsOnce sync.Once
var catalogs talentCatalogs

func loadCatalogs() *talentCatalogs {
	catalogsOnce.Do(func() {
		index := func(raw []byte) map[int]catNode {
			var c struct{ Nodes []catNode }
			_ = json.Unmarshal(raw, &c)
			m := map[int]catNode{}
			for _, n := range c.Nodes {
				m[n.Node] = n
			}
			return m
		}
		catalogs.forever, catalogs.tbc, catalogs.classic = index(foreverTalentsJSON), index(tbcTalentsJSON), index(classicTalentsJSON)
		var mop struct{ Spells map[string]string }
		_ = json.Unmarshal(mopTalentIconsJSON, &mop)
		catalogs.mop = mop.Spells
		var retail struct {
			Spells      map[string]string
			HeroChoices map[string][]json.Number
			HeroTrees   map[string]heroTree
		}
		_ = json.Unmarshal(retailTalentIconsJSON, &retail)
		catalogs.retail, catalogs.heroTrees = retail.Spells, retail.HeroTrees
		catalogs.heroChoices = map[string][]string{}
		for k, ids := range retail.HeroChoices {
			for _, id := range ids {
				catalogs.heroChoices[k] = append(catalogs.heroChoices[k], id.String())
			}
		}
	})
	return &catalogs
}

var foreverTreeNames = map[string]map[int]string{"DRUID": {281: "Feral Combat"}, "WARLOCK": {302: "Affliction", 303: "Demonology"}}

var specNames = map[string]map[int]string{
	"WARRIOR": {71: "Arms", 72: "Fury", 73: "Protection"}, "PALADIN": {65: "Holy", 66: "Protection", 70: "Retribution"},
	"HUNTER": {253: "Beast Mastery", 254: "Marksmanship", 255: "Survival"}, "ROGUE": {259: "Assassination", 260: "Outlaw", 261: "Subtlety"},
	"PRIEST": {256: "Discipline", 257: "Holy", 258: "Shadow"}, "DEATHKNIGHT": {250: "Blood", 251: "Frost", 252: "Unholy"},
	"SHAMAN": {262: "Elemental", 263: "Enhancement", 264: "Restoration"}, "MAGE": {62: "Arcane", 63: "Fire", 64: "Frost"},
	"WARLOCK": {265: "Affliction", 266: "Demonology", 267: "Destruction"}, "MONK": {268: "Brewmaster", 269: "Windwalker", 270: "Mistweaver"},
	"DRUID":       {102: "Balance", 103: "Feral", 104: "Guardian", 105: "Restoration"},
	"DEMONHUNTER": {577: "Havoc", 581: "Vengeance"}, "EVOKER": {1467: "Devastation", 1468: "Preservation", 1473: "Augmentation"},
}

// classTreeNames is CLASS_TREES' tree names.
var classTreeNames = map[string][]string{
	"PALADIN": {"Holy", "Protection", "Retribution"}, "DRUID": {"Balance", "Feral Combat", "Restoration"},
	"HUNTER": {"Beast Mastery", "Marksmanship", "Survival"}, "SHAMAN": {"Elemental", "Enhancement", "Restoration"},
	"PRIEST": {"Discipline", "Holy", "Shadow"}, "ROGUE": {"Assassination", "Combat", "Subtlety"}, "MAGE": {"Arcane", "Fire", "Frost"},
	"WARLOCK": {"Affliction", "Demonology", "Destruction"}, "WARRIOR": {"Arms", "Fury", "Protection"},
	"DEATHKNIGHT": {"Blood", "Frost", "Unholy"}, "MONK": {"Brewmaster", "Windwalker", "Mistweaver"},
	"DEMONHUNTER": {"Havoc", "Vengeance"}, "EVOKER": {"Devastation", "Preservation", "Augmentation"},
}

// listTalent is one selected talent as inspects and the Armory report it.
type listTalent struct {
	Node   string // js_string of the node id
	NodeN  int
	Tree   string
	Spell  *int
	Branch string
	Name   string
	Rank   int
	Max    int
}

type sampleTalent struct {
	Node, Name, Icon, Branch, Tree string
	Rank, Max                      int
}

type sampleGear struct {
	Slot    int
	ID      int64
	Name    string
	Quality *int
	Enchant bool
	Icon    string
	Rune    string // Season of Discovery rune engraved on the item (Data.php gear_rune)
}

var reRuneSkip = regexp.MustCompile(`[\d+<>]`)

// gearRune is Data.php gear_rune(): the last plain green line of an engraved SoD item.
func gearRune(it map[string]any) string {
	switch jint(it, "slot") {
	case 4, 16, 17, 18, 19:
		return ""
	}
	lines, _ := it["green"].([]any)
	found := ""
	for _, l := range lines {
		line, ok := l.(string)
		if !ok {
			continue
		}
		line = strings.Trim(line, " \t\n\r\x0B\x00")
		if line == "" || reRuneSkip.MatchString(line) || strings.HasPrefix(line, "Set:") {
			continue
		}
		found = string(firstN([]rune(line), 60))
	}
	return found
}

type sampleRecord struct {
	Name, RawName, ClassFile, Race, Realm, Region, Faction, CharacterKey, Provenance string
	Level                                                                            int
	Time                                                                             int64
	Classification                                                                   string
	Hybrid                                                                           bool
	Talents                                                                          []sampleTalent
	Points                                                                           []treePoints
	Gear                                                                             []sampleGear
}

type sampleSet struct {
	Records                 []sampleRecord
	LastT                   int64
	InspectUsed, ArmoryUsed int64
}

// treePoints is one entry of describe_build's orderedPoints.
type treePoints struct {
	Tree   string
	Points int
}

// SelectedTalent is one selected node as an inspect or an Armory build reports it.
type SelectedTalent struct {
	Node         string
	NodeN        int
	Tree, Branch string
	Name         string
	Spell        *int
	Rank, Max    int
}

// ClassifiedTalent is that node after describe_build, including the catalog icon.
type ClassifiedTalent struct {
	Node, Name, Icon, Branch string
	Rank, Max                int
}

// ClassifiedPoints is one tree's spent points.
type ClassifiedPoints struct {
	Tree   string
	Points int
}

// ClassifyBuild is describe_build(): the spec or tree name, the icon for each
// selected talent, and the points spent in each tree.
func ClassifyBuild(edition, classFile string, specID *int, list []SelectedTalent) (string, []ClassifiedTalent, []ClassifiedPoints) {
	in := make([]listTalent, len(list))
	for i, t := range list {
		in[i] = listTalent{Node: t.Node, NodeN: t.NodeN, Tree: t.Tree, Spell: t.Spell, Branch: t.Branch, Name: t.Name, Rank: t.Rank, Max: t.Max}
	}
	name, _, talents, points := describeBuild(classFile, specID, in, edition)
	out := make([]ClassifiedTalent, len(talents))
	for i, t := range talents {
		out[i] = ClassifiedTalent{Node: t.Node, Name: t.Name, Icon: t.Icon, Branch: t.Branch, Rank: t.Rank, Max: t.Max}
	}
	spent := make([]ClassifiedPoints, len(points))
	for i, p := range points {
		spent[i] = ClassifiedPoints{Tree: p.Tree, Points: p.Points}
	}
	return name, out, spent
}

// TalentsFromNodes parses an inspect nodes_json document.
func TalentsFromNodes(raw string) []SelectedTalent {
	list := listFromNodes(raw)
	out := make([]SelectedTalent, len(list))
	for i, t := range list {
		out[i] = SelectedTalent{Node: t.Node, NodeN: t.NodeN, Tree: t.Tree, Branch: t.Branch, Name: t.Name, Spell: t.Spell, Rank: t.Rank, Max: t.Max}
	}
	return out
}

func describeBuild(cf string, specID *int, list []listTalent, source string) (string, bool, []sampleTalent, []treePoints) {
	cat := loadCatalogs()
	forever := source == "classic-beta" || source == "forever"
	specBased := source == "retail" || source == "mop-classic"
	listed := map[string]bool{}
	for _, t := range list {
		listed[t.Node] = true
	}
	points := map[string]int{}
	var order []string
	unresolved := 0
	var talents []sampleTalent
	for _, t := range list {
		var mapped *catNode
		if forever {
			if c, ok := cat.forever[t.NodeN]; ok && c.ClassFile == cf && c.Max == t.Max && (t.Spell == nil || *t.Spell == 0 || c.Spell == *t.Spell) {
				mapped = &c
			}
		}
		branch := ""
		if mapped != nil {
			branch = foreverTreeNames[mapped.ClassFile][mapped.Tab]
			if branch == "" {
				branch = mapped.Branch
			}
		} else if !forever {
			branch = t.Branch
		}
		if branch != "" {
			if _, ok := points[branch]; !ok {
				order = append(order, branch)
			}
			points[branch] += t.Rank
		} else {
			unresolved++
		}
		icon := ""
		if mapped != nil {
			icon = mapped.Icon
		}
		if icon == "" {
			var c catNode
			var ok bool
			switch source {
			case "classic-progression":
				c, ok = cat.tbc[t.NodeN]
			case "classic", "sod", "hardcore":
				c, ok = cat.classic[t.NodeN]
			}
			if ok && c.ClassFile == cf && c.Max == t.Max {
				icon = c.Icon
			}
		}
		if icon == "" && t.Spell != nil {
			if source == "mop-classic" {
				icon = cat.mop[strconv.Itoa(*t.Spell)]
			} else if source == "retail" {
				icon = cat.retail[strconv.Itoa(*t.Spell)]
			}
		}
		st := sampleTalent{Node: t.Node, Name: t.Name, Icon: icon, Rank: t.Rank, Max: t.Max, Branch: branch, Tree: t.Tree}
		if branch == "" {
			if specBased && t.Tree != "" && t.Tree != "0" {
				st.Branch = "Tree " + t.Tree
			} else {
				st.Branch = "Unmapped talent"
			}
		}
		if source == "retail" && t.Spell == nil {
			for _, id := range cat.heroChoices[t.Node] {
				hero := cat.heroTrees[id]
				took := false
				for _, n := range hero.Nodes {
					if listed[strconv.Itoa(n)] {
						took = true
						break
					}
				}
				if !took {
					continue
				}
				st.Node, st.Name, st.Icon = "hero:"+id, hero.Name, hero.Icon
				break
			}
		}
		talents = append(talents, st)
	}
	sort.SliceStable(order, func(i, j int) bool {
		if points[order[i]] != points[order[j]] {
			return points[order[i]] > points[order[j]]
		}
		return jsLess(order[i], order[j])
	})
	ordered := make([]treePoints, len(order))
	for i, b := range order {
		ordered[i] = treePoints{b, points[b]}
	}
	total := 0
	for _, t := range list {
		total += t.Rank
	}
	spec := ""
	if specID != nil {
		spec = specNames[cf][*specID]
	}
	eraValid := source != "mop-classic" || (cf != "DEMONHUNTER" && cf != "EVOKER")
	switch {
	case specBased:
		if spec != "" && eraValid {
			if source == "mop-classic" && *specID == 260 {
				return "Combat", false, talents, ordered
			}
			return spec, false, talents, ordered
		}
		return "Unknown build", false, talents, ordered
	case unresolved > 0 || len(order) == 0:
		return "Unknown build", false, talents, ordered
	}
	top := points[order[0]]
	parts := []string{order[0]}
	for _, b := range order[1:] {
		if total > 0 && float64(points[b])/float64(total) >= 0.25 && top-points[b] <= 10 {
			parts = append(parts, b)
		}
	}
	return strings.Join(parts, "/"), len(parts) > 1, talents, ordered
}

var reRealmPrefix = regexp.MustCompile(`^realm:`)
var reFactionSuffix = regexp.MustCompile(`-(Alliance|Horde)$`)

func sv(p *string) string {
	if p == nil {
		return ""
	}
	return *p
}

func listFromNodes(raw string) []listTalent {
	var nodes []map[string]any
	_ = json.Unmarshal([]byte(raw), &nodes)
	var out []listTalent
	for _, n := range nodes {
		t := listTalent{Node: jsString(n["node"]), Tree: jsString(n["tree"]), Branch: jstr(n, "branch"), Name: jstr(n, "name"),
			Rank: jint(n, "rank"), Max: jint(n, "max")}
		t.NodeN, _ = strconv.Atoi(t.Node)
		if f, ok := jnum(n, "spell"); ok {
			v := int(f)
			t.Spell = &v
		}
		out = append(out, t)
	}
	return out
}

// jsString is js_string(): numbers without trailing zeros, strings as is, null as "".
func jsString(v any) string {
	switch x := v.(type) {
	case string:
		return x
	case float64:
		return strconv.FormatFloat(x, 'f', -1, 64)
	case bool:
		if x {
			return "true"
		}
		return "false"
	}
	return ""
}

func inspectRecords(source string, rows []store.InspectRow) []sampleRecord {
	out := make([]sampleRecord, 0, len(rows))
	for _, r := range rows {
		var spec *int
		if r.SpecID != nil {
			v := int(*r.SpecID)
			spec = &v
		}
		cf := sv(r.ClassFile)
		classification, hybrid, talents, ordered := describeBuild(cf, spec, listFromNodes(sv(r.NodesJSON)), source)
		game := r.Game
		realm := sv(r.Realm)
		if realm == "" && game != nil {
			realm = reFactionSuffix.ReplaceAllString(reRealmPrefix.ReplaceAllString(*game, ""), "")
		}
		faction := sv(r.Faction)
		if faction == "" {
			if m := reFactionSuffix.FindStringSubmatch(sv(game)); m != nil {
				faction = m[1]
			}
		}
		var gear []sampleGear
		if g := sv(r.GearJSON); g != "" {
			var items []map[string]any
			_ = json.Unmarshal([]byte(g), &items)
			for _, it := range items {
				sg := sampleGear{Slot: jint(it, "slot"), Name: jstr(it, "name"), Enchant: jtrue(it, "enchant")}
				id, _ := jnum(it, "id")
				sg.ID = int64(id)
				if q, ok := jnum(it, "quality"); ok {
					v := int(q)
					sg.Quality = &v
				}
				if source == "sod" {
					sg.Rune = gearRune(it)
				}
				gear = append(gear, sg)
			}
		}
		level := 0
		if r.Level != nil {
			level = int(*r.Level)
		}
		out = append(out, sampleRecord{Name: sv(r.Name), RawName: sv(r.RawName), ClassFile: cf, Race: sv(r.Race), Realm: realm,
			Region: sv(r.Region), Faction: faction, CharacterKey: sv(r.CharacterKey), Provenance: "inspect", Level: level,
			Time: r.CapturedAt, Classification: classification, Hybrid: hybrid, Talents: talents, Points: ordered, Gear: gear})
	}
	return out
}

var armorySlots = map[string]int{"HEAD": 1, "NECK": 2, "SHOULDER": 3, "SHIRT": 4, "CHEST": 5, "WAIST": 6, "LEGS": 7, "FEET": 8, "WRIST": 9,
	"HANDS": 10, "FINGER_1": 11, "FINGER_2": 12, "TRINKET_1": 13, "TRINKET_2": 14, "BACK": 15, "MAIN_HAND": 16, "OFF_HAND": 17, "RANGED": 18, "TABARD": 19}

func armoryGearList(items []any) []sampleGear {
	var out []sampleGear
	for _, it := range items {
		slot, ok := armorySlots[jstr(it, "slot", "type")]
		id := jint(it, "item", "id")
		if !ok || id == 0 {
			continue
		}
		g := sampleGear{Slot: slot, ID: int64(id), Name: jstr(it, "name"), Enchant: jtrue(it, "enchantments")}
		if g.Name == "" {
			g.Name = "Item " + strconv.Itoa(id)
		}
		if q, ok := foreverQuality[jstr(it, "quality", "type")]; ok {
			g.Quality = &q
		}
		out = append(out, g)
	}
	return out
}

func armoryRecords(source string, rows []store.ArmorySampleRow, inspects []sampleRecord) []sampleRecord {
	retail := source == "retail"
	cat := loadCatalogs()
	var catalog map[int]catNode
	switch source {
	case "classic-progression":
		catalog = cat.tbc
	case "classic", "sod", "hardcore":
		catalog = cat.classic
	}
	// inspect_talent_nodes(): the first inspected tree and max rank of each class's node.
	type seen struct {
		tree string
		max  int
	}
	seenNodes := map[string]seen{}
	if !retail {
		for _, r := range inspects {
			for _, t := range r.Talents {
				k := r.ClassFile + "\t" + t.Node
				if _, ok := seenNodes[k]; !ok {
					seenNodes[k] = seen{t.Tree, t.Max}
				}
			}
		}
	}
	var out []sampleRecord
	for _, r := range rows {
		cf := ""
		if r.ClassID != nil {
			cf = classFiles[*r.ClassID]
		}
		if cf == "" {
			continue
		}
		var specs any = jmap{}
		if r.Specs != nil {
			specs = jparse(*r.Specs)
		} else {
			specs = armoryBuildSpecs(r)
		}
		var spec *int
		if id := jint(specs, "active_specialization", "id"); id != 0 {
			spec = &id
		}
		var list []listTalent
		if retail {
			loadout := retailLoadout(asMap(specs))
			for _, kb := range [][2]string{{"selected_class_talents", "Class"},
				{"selected_spec_talents", orDefault(jstr(specs, "active_specialization", "name"), "Specialization")},
				{"selected_hero_talents", orDefault(jstr(loadout, "selected_hero_talent_tree", "name"), "Hero")}} {
				for _, t := range jarr(loadout, kb[0]) {
					rank := 1
					if f, ok := jnum(t, "rank"); ok {
						rank = int(f)
					} else if f, ok := jnum(t, "default_points"); ok {
						rank = int(f)
					}
					if rank < 1 {
						rank = 1
					}
					node := jsString(jget(t, "id"))
					if jget(t, "id") == nil {
						node = jsString(jget(t, "tooltip", "talent", "id"))
					}
					lt := listTalent{Node: node, Rank: rank, Max: rank, Branch: kb[1], Tree: kb[0]}
					lt.NodeN, _ = strconv.Atoi(node)
					if f, ok := jnum(t, "tooltip", "spell_tooltip", "spell", "id"); ok {
						v := int(f)
						lt.Spell = &v
					}
					lt.Name = jstr(t, "tooltip", "talent", "name")
					if lt.Name == "" {
						lt.Name = orDefault(jstr(t, "tooltip", "spell_tooltip", "spell", "name"), "Unknown talent")
					}
					list = append(list, lt)
				}
			}
		} else {
			var ct []map[string]any
			_ = json.Unmarshal([]byte(sv(r.ClassicTalents)), &ct)
			for _, t := range ct {
				if t["n"] == nil {
					continue
				}
				node := jint(t, "n")
				rank := 1
				if f, ok := jnum(t, "r"); ok {
					rank = int(f)
				}
				if rank < 1 {
					rank = 1
				}
				ns := strconv.Itoa(node)
				known := seenNodes[cf+"\t"+ns]
				lt := listTalent{Node: ns, NodeN: node, Tree: known.tree, Branch: jsString(t["b"]), Name: orDefault(jstr(t, "nm"), "Unknown talent"), Rank: rank}
				zero := 0
				lt.Spell = &zero
				if source == "mop-classic" && t["s"] != nil {
					s := jint(t, "s")
					lt.Spell = &s
				}
				if c, ok := catalog[node]; ok && c.ClassFile == cf {
					lt.Max = c.Max
				} else if known.max != 0 {
					lt.Max = known.max
				} else {
					lt.Max = rank
				}
				list = append(list, lt)
			}
		}
		classification, hybrid, talents, ordered := describeBuild(cf, spec, list, source)
		var gear []sampleGear
		if r.TypedGear != nil {
			var items []any
			_ = json.Unmarshal([]byte(*r.TypedGear), &items)
			gear = armoryGearList(items)
		} else {
			gear = armoryGearList(jarr(jparse(sv(r.Equipment)), "equipped_items"))
		}
		var t int64
		switch {
		case r.LastLogin != nil:
			t = r.LastLogin.Unix()
		case r.SnapshotAt != nil:
			t = r.SnapshotAt.Unix()
		case r.Fetched != nil:
			t = r.Fetched.Unix()
		}
		level := 0
		if r.Level != nil {
			level = *r.Level
		}
		out = append(out, sampleRecord{Name: sv(r.Name), ClassFile: cf, Race: sv(r.Race), Realm: sv(r.Realm), Region: r.Region,
			Faction: sv(r.Faction), CharacterKey: "armory:" + source + ":" + r.Region + ":" + strconv.FormatInt(r.CharacterID, 10),
			Provenance: "armory", Level: level, Time: t, Classification: classification, Hybrid: hybrid, Talents: talents, Points: ordered, Gear: gear})
	}
	return out
}

func asMap(v any) jmap {
	if m, ok := v.(map[string]any); ok {
		return m
	}
	return jmap{}
}

// armoryBuildSpecs is armory_build_specs(): the specializations shape from the typed build columns.
func armoryBuildSpecs(r store.ArmorySampleRow) any {
	if r.ActiveSpecID == nil && r.ActiveSpecName == nil && r.BuildTalents == nil && (r.HasLoadout == nil || !*r.HasLoadout) {
		return jmap{}
	}
	loadout := jmap{"selected_hero_talent_tree": jmap{"name": nilOr(r.HeroTree)}}
	keys := []string{"selected_class_talents", "selected_spec_talents", "selected_hero_talents"}
	var bt [][]any
	_ = json.Unmarshal([]byte(sv(r.BuildTalents)), &bt)
	for _, x := range bt {
		if len(x) < 8 {
			continue
		}
		tree, _ := x[0].(float64)
		if int(tree) < 0 || int(tree) > 2 {
			continue
		}
		k := keys[int(tree)]
		list, _ := loadout[k].([]any)
		loadout[k] = append(list, jmap{"id": x[1], "rank": x[2], "default_points": x[3], "tooltip": jmap{
			"talent": jmap{"id": x[4], "name": x[5]}, "spell_tooltip": jmap{"spell": jmap{"id": x[6], "name": x[7]}}}})
	}
	var specs []any
	if r.HasLoadout != nil && *r.HasLoadout {
		specs = []any{jmap{"loadouts": []any{loadout}}}
	}
	var id any
	if r.ActiveSpecID != nil {
		id = float64(*r.ActiveSpecID)
	}
	return jmap{"active_specialization": jmap{"id": id, "name": nilOr(r.ActiveSpecName)}, "specializations": specs}
}

func nilOr(p *string) any {
	if p == nil {
		return nil
	}
	return *p
}

func sampleIdentity(r sampleRecord) string {
	name, realm, region := strings.TrimSpace(r.Name), strings.TrimSpace(r.Realm), strings.ToLower(r.Region)
	if name == "" || realm == "" || region == "" {
		return ""
	}
	return region + "|" + strings.ToLower(realm) + "|" + strings.ToLower(name)
}

// mergeSamples keeps one record per character: a readable build over an unreadable one, else the newer.
func mergeSamples(inspects, armory []sampleRecord) []sampleRecord {
	type slot struct {
		rec   sampleRecord
		valid bool
	}
	idx := map[string]int{}
	var list []slot
	add := func(r sampleRecord) {
		id := sampleIdentity(r)
		if id == "" {
			id = r.Provenance + ":" + r.CharacterKey
			if r.CharacterKey == "" {
				id = r.Provenance + ":" + strconv.Itoa(len(list))
			}
		}
		valid := len(r.Talents) > 0 && r.Classification != "Unknown build"
		i, ok := idx[id]
		if !ok {
			idx[id] = len(list)
			list = append(list, slot{r, valid})
			return
		}
		old := list[i]
		if (valid && !old.valid) || (valid == old.valid && r.Time > old.rec.Time) {
			if len(r.Gear) == 0 && len(old.rec.Gear) > 0 {
				r.Gear = old.rec.Gear
			}
			list[i] = slot{r, valid}
		} else if len(old.rec.Gear) == 0 && len(r.Gear) > 0 {
			list[i].rec.Gear = r.Gear
		}
	}
	for _, r := range inspects {
		add(r)
	}
	for _, r := range armory {
		add(r)
	}
	out := make([]sampleRecord, len(list))
	for i, s := range list {
		out[i] = s.rec
	}
	return out
}

func (s *Server) loadSamples(ctx context.Context, source string) (*sampleSet, error) {
	t0 := time.Now()
	ins, err := s.store.InspectSamples(ctx, source)
	if err != nil {
		return nil, err
	}
	t1 := time.Now()
	inspects := inspectRecords(source, ins.Rows)
	t2 := time.Now()
	rows, err := s.store.ArmorySamples(ctx, source)
	if err != nil {
		return nil, err
	}
	t3 := time.Now()
	armory := armoryRecords(source, rows, inspects)
	set := &sampleSet{Records: mergeSamples(inspects, armory), LastT: ins.LastT}
	log.Printf("samples %s: inspects %d in %s, classify %s, armory %d in %s, classify+merge %s", source, len(ins.Rows),
		t1.Sub(t0).Round(time.Millisecond), t2.Sub(t1).Round(time.Millisecond), len(rows), t3.Sub(t2).Round(time.Millisecond),
		time.Since(t3).Round(time.Millisecond))
	for _, r := range set.Records {
		if r.Provenance == "armory" {
			set.ArmoryUsed++
		} else {
			set.InspectUsed++
		}
		if r.Time > set.LastT {
			set.LastT = r.Time
		}
	}
	return set, nil
}
