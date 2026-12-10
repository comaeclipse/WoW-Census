package web

import (
	"bytes"
	"context"
	"encoding/json"
	"math"
	"math/big"
	"net/http"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"wowcensus.io/go-site/internal/store"
)

// The race and class profile pages (Wow2008.php races_page / classes_page, Profiles.php class_profile,
// RaceProfile.php race_profile_data).

// jkv / jobj is a JSON object that keeps its key order.
type jkv struct {
	K string
	V any
}
type jobj []jkv

func (o jobj) MarshalJSON() ([]byte, error) {
	var b bytes.Buffer
	b.WriteByte('{')
	for i, kv := range o {
		if i > 0 {
			b.WriteByte(',')
		}
		k, _ := json.Marshal(kv.K)
		b.Write(k)
		b.WriteByte(':')
		v, err := json.Marshal(kv.V)
		if err != nil {
			return nil, err
		}
		b.Write(v)
	}
	b.WriteByte('}')
	return b.Bytes(), nil
}

type raceDef struct {
	Race, Label, Slug, Plural, Faction string
}

var raceSets = func() map[string][]raceDef {
	h := raceDef{"Human", "", "", "Humans", "Alliance"}
	dw := raceDef{"Dwarf", "", "", "Dwarves", "Alliance"}
	g := raceDef{"Gnome", "", "", "Gnomes", "Alliance"}
	ne := raceDef{"Night Elf", "", "", "Night Elves", "Alliance"}
	o := raceDef{"Orc", "", "", "Orcs", "Horde"}
	u := raceDef{"Undead", "", "", "Undead", "Horde"}
	ta := raceDef{"Tauren", "", "", "Tauren", "Horde"}
	tr := raceDef{"Troll", "", "", "Trolls", "Horde"}
	dr := raceDef{"Draenei", "", "", "Draenei", "Alliance"}
	be := raceDef{"Blood Elf", "", "", "Blood Elves", "Horde"}
	wo := raceDef{"Worgen", "", "", "Worgen", "Alliance"}
	gob := raceDef{"Goblin", "", "", "Goblins", "Horde"}
	pa := raceDef{"Pandaren", "", "", "Pandaren", "Both"}
	classic := []raceDef{h, dw, g, ne, o, u, ta, tr}
	beta := []raceDef{h, dw, g, {"High Order Skyborne", "Alliance Skyborne", "skyborne", "Skyborne", "Alliance"}, ne, o, u, ta,
		{"Windshaper Skyborne", "Horde Skyborne", "", "Skyborne", "Horde"}, tr}
	return map[string][]raceDef{
		"classic-beta": beta, "forever": beta,
		"classic-progression": {h, dw, g, ne, dr, o, u, ta, tr, be},
		"classic":             classic, "sod": classic, "hardcore": classic,
		"mop-classic": {h, dw, g, ne, dr, wo, pa, o, u, ta, tr, be, gob},
		"retail": {h, dw, g, ne, dr, wo, {"Void Elf", "", "", "Void Elves", "Alliance"}, {"Lightforged Draenei", "", "", "Lightforged Draenei", "Alliance"},
			{"Dark Iron Dwarf", "", "", "Dark Iron Dwarves", "Alliance"}, {"Kul Tiran", "", "", "Kul Tirans", "Alliance"},
			{"Mechagnome", "", "", "Mechagnomes", "Alliance"}, pa, {"Dracthyr", "", "", "Dracthyr", "Both"}, {"Earthen", "", "", "Earthen", "Both"},
			{"Haranir", "", "", "Haranir", "Both"}, o, u, ta, tr, be, gob, {"Nightborne", "", "", "Nightborne", "Horde"},
			{"Highmountain Tauren", "", "", "Highmountain Tauren", "Horde"}, {"Mag'har Orc", "", "maghar-orc", "Mag'har Orcs", "Horde"},
			{"Zandalari Troll", "", "", "Zandalari Trolls", "Horde"}, {"Vulpera", "", "", "Vulpera", "Horde"}},
	}
}()

var reProfSpaces = regexp.MustCompile(`\s+`)

func (d raceDef) label() string {
	if d.Label != "" {
		return d.Label
	}
	return d.Race
}

func (d raceDef) slug() string {
	if d.Slug != "" {
		return d.Slug
	}
	return reProfSpaces.ReplaceAllString(strings.ToLower(d.label()), "-")
}

func classSlug(cf string) string {
	return reProfSpaces.ReplaceAllString(strings.ToLower(className(cf)), "-")
}

var raceIcon = map[string]string{
	"Human": "achievement_character_human_male", "Dwarf": "achievement_character_dwarf_male",
	"Gnome": "achievement_character_gnome_male", "Night Elf": "achievement_character_nightelf_male",
	"Orc": "achievement_character_orc_male", "Tauren": "achievement_character_tauren_male",
	"Troll": "achievement_character_troll_male", "Undead": "achievement_character_undead_male",
	"Scourge":   "achievement_character_undead_male",
	"Blood Elf": "achievement_character_bloodelf_male", "Draenei": "achievement_character_draenei_male",
	"Goblin": "race_goblin_male", "Pandaren": "race_pandaren_male", "Worgen": "race_worgen_male",
	"Nightborne": "achievement_alliedrace_nightborne", "Highmountain Tauren": "achievement_alliedrace_highmountaintauren",
	"Void Elf": "achievement_alliedrace_voidelf", "Lightforged Draenei": "achievement_alliedrace_lightforgeddraenei",
	"Dark Iron Dwarf": "achievement_alliedrace_darkirondwarf", "Mag'har Orc": "achievement_alliedrace_magharorc",
	"Kul Tiran": "achievement_alliedrace_kultiranhuman", "Zandalari Troll": "achievement_alliedrace_zandalaritroll",
	"Mechagnome": "achievement_alliedrace_mechagnome", "Vulpera": "achievement_alliedrace_vulpera",
	"Dracthyr": "race_dracthyr_male", "Earthen": "race_earthendwarf_male", "Haranir": "race_harronir_male",
	"High Order Skyborne": "achievement_character_bloodelf_male", "Windshaper Skyborne": "achievement_character_bloodelf_male",
}

var classTreeIcons = map[string][]string{
	"PALADIN":     {"spell_holy_holybolt", "spell_holy_devotionaura", "spell_holy_auraoflight"},
	"DRUID":       {"spell_nature_starfall", "ability_racial_bearform", "spell_nature_healingtouch"},
	"HUNTER":      {"ability_hunter_beasttaming", "ability_marksmanship", "ability_hunter_swiftstrike"},
	"SHAMAN":      {"spell_nature_lightning", "spell_nature_lightningshield", "spell_nature_magicimmunity"},
	"PRIEST":      {"spell_holy_wordfortitude", "spell_holy_guardianspirit", "spell_shadow_shadowwordpain"},
	"ROGUE":       {"ability_rogue_eviscerate", "ability_backstab", "ability_stealth"},
	"MAGE":        {"spell_holy_magicalsentry", "spell_fire_firebolt02", "spell_frost_frostbolt02"},
	"WARLOCK":     {"spell_shadow_deathcoil", "spell_shadow_metamorphosis", "spell_shadow_rainoffire"},
	"WARRIOR":     {"ability_warrior_savageblow", "ability_warrior_innerrage", "inv_shield_06"},
	"DEATHKNIGHT": {"classicon_deathknight", "classicon_deathknight", "classicon_deathknight"},
	"MONK":        {"classicon_monk", "classicon_monk", "classicon_monk"},
	"DEMONHUNTER": {"classicon_demonhunter", "classicon_demonhunter"},
	"EVOKER":      {"classicon_evoker", "classicon_evoker", "classicon_evoker"},
}

func specIcon(tree, cf string) string {
	for i, t := range classTreeNames[cf] {
		if t == tree && i < len(classTreeIcons[cf]) {
			return classTreeIcons[cf][i]
		}
	}
	switch tree + ":" + cf {
	case "Feral:DRUID":
		return "ability_druid_catform"
	case "Guardian:DRUID":
		return "ability_racial_bearform"
	case "Outlaw:ROGUE":
		return "ability_rogue_waylay"
	}
	return "classicon_" + strings.ToLower(cf)
}

var tankSpecs = map[string]bool{"Protection": true, "Blood": true, "Guardian": true, "Brewmaster": true, "Vengeance": true}

func isModern(source string) bool { return source == "retail" || source == "mop-classic" }

// pctRound is Js.php pct_round: Math.round(100 * a / b).
func pctRound(a, b int) int {
	if b == 0 {
		return 0
	}
	return jsRound(100 * float64(a) / float64(b))
}

// jsRound is Js.php js_round (Math.round).
func jsRound(x float64) int {
	r := math.Floor(x)
	if x-r >= 0.5 {
		r++
	}
	return int(r)
}

// phpPct is PHP round() of a percentage, half away from zero.
func phpPct(a, b int) int {
	if b == 0 {
		return 0
	}
	return int(math.Round(100 * float64(a) / float64(b)))
}

// fixed1 is js_num(js_fixed(x, 1)): toFixed(1), whose exact binary ties round away from zero.
func fixed1(x float64) float64 {
	s := strconv.FormatFloat(x, 'f', 1, 64)
	t := new(big.Float).SetPrec(256).SetFloat64(math.Abs(x))
	t.Mul(t, new(big.Float).SetPrec(256).SetInt64(10))
	i, _ := t.Int(nil)
	frac := new(big.Float).SetPrec(256).Sub(t, new(big.Float).SetPrec(256).SetInt(i))
	if frac.Cmp(big.NewFloat(0.5)) == 0 {
		v := (float64(i.Int64()) + 1) / 10
		if x < 0 {
			v = -v
		}
		return v
	}
	f, _ := strconv.ParseFloat(s, 64)
	return f
}

// lowerMedian is Profiles.php median(): the lower middle of the known levels.
func lowerMedian(levels []int) *int {
	var a []int
	for _, l := range levels {
		if l > 0 {
			a = append(a, l)
		}
	}
	if len(a) == 0 {
		return nil
	}
	sort.Ints(a)
	v := a[(len(a)-1)/2]
	return &v
}

func keptForProfile(r sampleRecord, modern bool) bool {
	if modern {
		return r.Classification != "" && r.Classification != "Unknown build"
	}
	return len(r.Talents) > 0
}

// ---- class profiles

type cpTalentStat struct {
	Name, Icon string
	Max, N     int
	Pct        int
	AvgRank    float64
}

type profTree struct {
	Tree    string
	N       int
	MedLv   *int
	Talents []cpTalentStat
}

type classProfile struct {
	N               int
	Trees           []profTree
	Hybrid, Unknow  int
	Inspect, Armory int // builds by provenance
}

func classProfileOf(records []sampleRecord, cf, source string) classProfile {
	modern := isModern(source)
	var rows []sampleRecord
	for _, r := range records {
		if r.ClassFile == cf && keptForProfile(r, modern) {
			rows = append(rows, r)
		}
	}
	var known []string
	switch {
	case modern && source == "mop-classic" && cf == "ROGUE":
		known = []string{"Assassination", "Combat", "Subtlety"}
	case modern && cf == "DRUID":
		known = []string{"Balance", "Feral", "Guardian", "Restoration"}
	case modern && cf == "ROGUE":
		known = []string{"Assassination", "Outlaw", "Subtlety"}
	default:
		known = classTreeNames[cf]
	}
	if known == nil {
		set := map[string]bool{}
		for _, r := range rows {
			for _, t := range r.Talents {
				if t.Branch != "" && !set[t.Branch] {
					set[t.Branch] = true
					known = append(known, t.Branch)
				}
			}
		}
		sort.Strings(known)
	}
	type node struct {
		node, name, icon, tree string
		max                    int
	}
	var nodes []node
	seen := map[string]bool{}
	for _, r := range rows {
		for _, t := range r.Talents {
			tree, key := t.Branch, "n"+t.Node
			if modern {
				tree = r.Classification
				key = tree + ":" + t.Node
			}
			if seen[key] {
				continue
			}
			seen[key] = true
			icon := t.Icon
			if icon == "" {
				icon = "inv_misc_questionmark"
			}
			nodes = append(nodes, node{t.Node, t.Name, icon, tree, t.Max})
		}
	}
	p := classProfile{N: len(rows)}
	for _, r := range rows {
		if r.Provenance == "armory" {
			p.Armory++
		} else {
			p.Inspect++
		}
	}
	for _, tree := range known {
		type pick struct{ n, ranks int }
		picks := map[string]*pick{}
		var levels []int
		members := 0
		for _, r := range rows {
			if r.Classification != tree {
				continue
			}
			members++
			levels = append(levels, r.Level)
			unique := map[string]sampleTalent{}
			var order []string
			for _, t := range r.Talents {
				if _, ok := unique[t.Node]; !ok {
					order = append(order, t.Node)
				}
				unique[t.Node] = t
			}
			for _, k := range order {
				t := unique[k]
				if !modern && t.Branch != tree {
					continue
				}
				if picks[k] == nil {
					picks[k] = &pick{}
				}
				picks[k].n++
				picks[k].ranks += t.Rank
			}
		}
		var tal []cpTalentStat
		for _, n := range nodes {
			if n.tree != tree {
				continue
			}
			pk := picks[n.node]
			if pk == nil {
				pk = &pick{}
			}
			avg := 0.0
			if pk.n > 0 {
				avg = fixed1(float64(pk.ranks) / float64(pk.n))
			}
			tal = append(tal, cpTalentStat{Name: n.name, Icon: n.icon, Max: n.max, N: pk.n, Pct: pctRound(pk.n, members), AvgRank: avg})
		}
		sort.SliceStable(tal, func(i, j int) bool {
			if tal[i].N != tal[j].N {
				return tal[i].N > tal[j].N
			}
			return jsLess(tal[i].Name, tal[j].Name)
		})
		p.Trees = append(p.Trees, profTree{Tree: tree, N: members, MedLv: lowerMedian(levels), Talents: tal})
	}
	knownSet := map[string]bool{}
	for _, k := range known {
		knownSet[k] = true
	}
	for _, r := range rows {
		if strings.Contains(r.Classification, "/") {
			p.Hybrid++
		} else if !knownSet[r.Classification] {
			p.Unknow++
		}
	}
	return p
}

// foreverClassProfiles reads forever_class_profile_rollup.profiles into the same shape.
func foreverClassProfiles(raw []byte) (map[string]classProfile, error) {
	var in map[string]struct {
		N     int `json:"n"`
		Trees []struct {
			Tree    string `json:"tree"`
			N       int    `json:"n"`
			MedLv   *int   `json:"medLv"`
			Talents []struct {
				Name    string  `json:"name"`
				Icon    *string `json:"icon"`
				Max     int     `json:"max"`
				N       int     `json:"n"`
				Pct     int     `json:"pct"`
				AvgRank float64 `json:"avgRank"`
			} `json:"talents"`
		} `json:"trees"`
		Hybrid  int `json:"hybrid"`
		Unknown int `json:"unknown"`
		Sources struct {
			Inspect int `json:"inspect"`
			Armory  int `json:"armory"`
		} `json:"sources"`
	}
	if err := json.Unmarshal(raw, &in); err != nil {
		return nil, err
	}
	out := map[string]classProfile{}
	for cf, c := range in {
		p := classProfile{N: c.N, Hybrid: c.Hybrid, Unknow: c.Unknown, Inspect: c.Sources.Inspect, Armory: c.Sources.Armory}
		for _, t := range c.Trees {
			tr := profTree{Tree: t.Tree, N: t.N, MedLv: t.MedLv}
			for _, x := range t.Talents {
				icon := ""
				if x.Icon != nil {
					icon = *x.Icon
				}
				tr.Talents = append(tr.Talents, cpTalentStat{Name: x.Name, Icon: icon, Max: x.Max, N: x.N, Pct: x.Pct, AvgRank: x.AvgRank})
			}
			p.Trees = append(p.Trees, tr)
		}
		out[cf] = p
	}
	return out, nil
}

func nullStr(s string) any {
	if s == "" {
		return nil
	}
	return s
}

// classesData is classes_page()'s CLASS_DATA.
func classesData(ed *store.Edition, model map[string]classProfile) jobj {
	var cd jobj
	var order []string
	for _, cf := range profileClassList(ed.Key) {
		c, ok := model[cf]
		if !ok {
			continue
		}
		slug := classSlug(cf)
		n := c.N
		split := [][]any{}
		for _, t := range c.Trees {
			split = append(split, []any{t.Tree, t.N, phpPct(t.N, n)})
		}
		if c.Hybrid > 0 {
			split = append(split, []any{"Hybrid", c.Hybrid, phpPct(c.Hybrid, n)})
		}
		specs := []any{}
		for _, t := range c.Trees {
			tal := [][]any{}
			for _, x := range t.Talents {
				if x.N <= 0 {
					continue
				}
				if len(tal) == 25 {
					break
				}
				tal = append(tal, []any{x.Name, x.Pct, nullStr(x.Icon)})
			}
			specs = append(specs, jobj{{"tree", t.Tree}, {"icon", specIcon(t.Tree, cf)}, {"n", t.N}, {"pct", phpPct(t.N, n)},
				{"talents", tal}, {"median", t.MedLv}})
		}
		cd = append(cd, jkv{slug, jobj{{"slug", slug}, {"name", className(cf)}, {"sample", n}, {"split", split}, {"specs", specs},
			{"path", "/" + ed.Dir + "/" + slug + "/"}}})
		order = append(order, slug)
	}
	if cd == nil {
		cd = jobj{}
	}
	return jobj{{"classes", cd}, {"order", order}}
}

// kn is a name and count, kept in first-seen order.
type kn struct {
	Key string
	N   int
}

// ---- race profiles

type rpTalent struct {
	Name, Icon, Tree string
	Pct, Max         int
	AvgRank          float64
}

type rpClass struct {
	CF    string
	N     int
	Spec  []kn // spec -> builds, first-seen order
	Tal   []rpTalent
	Trees []struct {
		Tree string
		Avg  float64
	}
	MedLv *int
}

type raceProfile struct {
	N               int
	Classes         []rpClass
	MedLv           *int
	Inspect, Armory int // builds by provenance
}

func addCount(l []kn, k string, n int) []kn {
	for i := range l {
		if l[i].Key == k {
			l[i].N += n
			return l
		}
	}
	return append(l, kn{k, n})
}

func raceProfileOf(records []sampleRecord, race, source string) raceProfile {
	modern := isModern(source)
	var rows []sampleRecord
	var classOrder []string
	seenClass := map[string]bool{}
	var all []int
	for _, r := range records {
		if r.Race == race && keptForProfile(r, modern) {
			rows = append(rows, r)
			all = append(all, r.Level)
			if !seenClass[r.ClassFile] {
				seenClass[r.ClassFile] = true
				classOrder = append(classOrder, r.ClassFile)
			}
		}
	}
	p := raceProfile{N: len(rows), MedLv: lowerMedian(all)}
	for _, r := range rows {
		if r.Provenance == "armory" {
			p.Armory++
		} else {
			p.Inspect++
		}
	}
	for _, cf := range classOrder {
		c := rpClass{CF: cf}
		type tstat struct {
			name, icon, tree string
			n, ranks, max    int
			specs            []kn
		}
		tm := map[string]*tstat{}
		var tmOrder []string
		var tree []kn
		var levels []int
		for _, r := range rows {
			if r.ClassFile != cf {
				continue
			}
			c.N++
			levels = append(levels, r.Level)
			name := r.Classification
			if name == "" {
				name = "Unknown build"
			}
			c.Spec = addCount(c.Spec, name, 1)
			if !modern {
				for _, pt := range r.Points {
					tree = addCount(tree, pt.Tree, pt.Points)
				}
			}
			unique := map[string]sampleTalent{}
			var order []string
			for _, t := range r.Talents {
				if _, ok := unique[t.Node]; !ok {
					order = append(order, t.Node)
				}
				unique[t.Node] = t
			}
			for _, k := range order {
				t := unique[k]
				if modern && reNodeName.MatchString(t.Name) {
					continue
				}
				key := "n" + k
				if tm[key] == nil {
					icon := t.Icon
					if icon == "" {
						icon = "inv_misc_questionmark"
					}
					br := t.Branch
					if br == "" {
						br = "Unmapped"
					}
					tm[key] = &tstat{name: t.Name, icon: icon, tree: br, max: t.Max}
					tmOrder = append(tmOrder, key)
				}
				tm[key].n++
				tm[key].ranks += t.Rank
				if modern {
					tm[key].specs = addCount(tm[key].specs, name, 1)
				}
			}
		}
		list := make([]*tstat, 0, len(tmOrder))
		for _, k := range tmOrder {
			list = append(list, tm[k])
		}
		sort.SliceStable(list, func(i, j int) bool {
			if list[i].n != list[j].n {
				return list[i].n > list[j].n
			}
			return jsLess(list[i].name, list[j].name)
		})
		if len(list) > 6 {
			list = list[:6]
		}
		for _, t := range list {
			tr := t.tree
			if modern {
				if len(t.specs) > 1 {
					tr = "Shared"
				} else {
					tr = t.specs[0].Key
				}
			}
			c.Tal = append(c.Tal, rpTalent{Name: t.name, Icon: t.icon, Tree: tr, Pct: pctRound(t.n, c.N), Max: t.max,
				AvgRank: fixed1(float64(t.ranks) / float64(t.n))})
		}
		sort.SliceStable(tree, func(i, j int) bool { return tree[i].N > tree[j].N })
		for _, t := range tree {
			c.Trees = append(c.Trees, struct {
				Tree string
				Avg  float64
			}{t.Key, fixed1(float64(t.N) / float64(c.N))})
		}
		c.MedLv = lowerMedian(levels)
		p.Classes = append(p.Classes, c)
	}
	return p
}

var reNodeName = regexp.MustCompile(`^node \d+$`)

// racesData is races_page()'s RACE_DATA.
func racesData(ed *store.Edition, model map[string]raceProfile) jobj {
	var rd jobj
	var order []string
	for _, def := range raceSets[ed.Key] {
		d, ok := model[def.Race]
		if !ok {
			continue
		}
		slug := def.slug()
		sample := d.N
		type spec struct {
			spec, cls string
			n, pct    int
		}
		var specs []spec
		var hybrids [][]any
		var mix [][]any
		type cls struct {
			obj jobj
			n   int
			cls string
			pct int
		}
		var classes []cls
		for _, c := range d.Classes {
			name := className(c.CF)
			mix = append(mix, []any{name, phpPct(c.N, sample)})
			hyb := 0
			split := [][]any{}
			for _, sp := range c.Spec {
				if strings.Contains(sp.Key, "/") || sp.Key == "Unknown build" {
					hyb += sp.N
					continue
				}
				specs = append(specs, spec{sp.Key, name, sp.N, phpPct(sp.N, sample)})
				split = append(split, []any{sp.Key, phpPct(sp.N, c.N)})
			}
			if hyb > 0 {
				hybrids = append(hybrids, []any{name, hyb, phpPct(hyb, sample)})
				split = append(split, []any{"Hybrid", phpPct(hyb, c.N)})
			}
			trees := [][]any{}
			for _, t := range c.Trees {
				trees = append(trees, []any{t.Tree, t.Avg})
			}
			tal := [][]any{}
			for _, t := range c.Tal {
				tal = append(tal, []any{t.Name, t.Tree, t.Pct, t.AvgRank, t.Max, nullStr(t.Icon)})
			}
			classes = append(classes, cls{jobj{{"cls", name}, {"n", c.N}, {"pct", phpPct(c.N, sample)}, {"split", split}, {"trees", trees},
				{"talents", tal}, {"median", c.MedLv}}, c.N, name, phpPct(c.N, sample)})
		}
		sort.SliceStable(specs, func(i, j int) bool {
			if specs[i].n != specs[j].n {
				return specs[i].n > specs[j].n
			}
			return specs[i].spec+specs[i].cls < specs[j].spec+specs[j].cls
		})
		sort.SliceStable(hybrids, func(i, j int) bool { return hybrids[i][1].(int) > hybrids[j][1].(int) })
		sort.SliceStable(mix, func(i, j int) bool { return mix[i][1].(int) > mix[j][1].(int) })
		sort.SliceStable(classes, func(i, j int) bool { return classes[i].n > classes[j].n })
		tiles := jobj{}
		if len(classes) > 0 {
			tiles = append(tiles, jkv{"Top class", []any{classes[0].cls, commas(int64(classes[0].n)) + " of " + commas(int64(sample)) + " · " + strconv.Itoa(classes[0].pct) + "%"}})
		}
		if len(specs) > 0 {
			tiles = append(tiles, jkv{"Top spec", []any{specs[0].spec, commas(int64(specs[0].n)) + " players · " + strconv.Itoa(specs[0].pct) + "%"}})
		}
		for _, sp := range specs {
			if tankSpecs[sp.spec] {
				s := sp.spec
				if s == "Protection" {
					s = "Prot"
				}
				tiles = append(tiles, jkv{"Top tank spec", []any{s + " " + sp.cls, commas(int64(sp.n)) + " inspected"}})
				break
			}
		}
		if d.MedLv != nil {
			tiles = append(tiles, jkv{"Median level", []any{strconv.Itoa(*d.MedLv), nil}})
		}
		specRows := [][]any{}
		for i, sp := range specs {
			if i == 12 {
				break
			}
			specRows = append(specRows, []any{sp.spec, sp.cls, sp.n, sp.pct})
		}
		if hybrids == nil {
			hybrids = [][]any{}
		}
		if mix == nil {
			mix = [][]any{}
		}
		clsObjs := []any{}
		for _, c := range classes {
			clsObjs = append(clsObjs, c.obj)
		}
		display := def.label()
		if def.Race == "High Order Skyborne" || def.Race == "Windshaper Skyborne" {
			display = "Skyborne"
		}
		fk := "N"
		switch def.Faction {
		case "Alliance":
			fk = "A"
		case "Horde":
			fk = "H"
		}
		rd = append(rd, jkv{slug, jobj{{"slug", slug}, {"name", display}, {"plural", def.Plural}, {"faction", fk}, {"icon", nullStr(raceIcon[def.Race])},
			{"sample", sample}, {"tiles", tiles}, {"specs", specRows}, {"hybrids", hybrids}, {"classMix", mix}, {"classes", clsObjs},
			{"path", "/" + ed.Dir + "/" + slug + "/"}}})
		order = append(order, slug)
	}
	if rd == nil {
		rd = jobj{}
	}
	tp, lc := 51, 60
	if ed.Key == "classic-progression" {
		tp, lc = 61, 70
	}
	return jobj{{"races", rd}, {"order", order}, {"treePoints", tp}, {"levelCap", lc}}
}

// foreverRaceProfiles is Edition.php forever_race_profiles_stored().
func foreverRaceProfiles(st *store.ForeverRaceTables) map[string]raceProfile {
	out := map[string]raceProfile{}
	for _, def := range raceSets["forever"] {
		out[def.Race] = raceProfile{}
	}
	idx := map[string]map[string]int{}
	for _, c := range st.Classes {
		p, ok := out[c.Race]
		if !ok {
			continue
		}
		p.N += c.N
		p.Inspect += c.InspectN
		p.Armory += c.ArmoryN
		if idx[c.Race] == nil {
			idx[c.Race] = map[string]int{}
		}
		idx[c.Race][c.ClassFile] = len(p.Classes)
		p.Classes = append(p.Classes, rpClass{CF: c.ClassFile, N: c.N, MedLv: c.MedianLevel})
		out[c.Race] = p
	}
	get := func(race, cf string) *rpClass {
		i, ok := idx[race][cf]
		if !ok {
			return nil
		}
		return &out[race].Classes[i]
	}
	for _, s := range st.Specs {
		if c := get(s.Race, s.ClassFile); c != nil {
			c.Spec = append(c.Spec, kn{s.Spec, s.N})
		}
	}
	for _, t := range st.Talents {
		if c := get(t.Race, t.ClassFile); c != nil {
			c.Tal = append(c.Tal, rpTalent{Name: t.Name, Icon: t.Icon, Tree: t.Tree, Pct: t.Pct, Max: t.Max, AvgRank: t.AvgRank})
		}
	}
	for _, t := range st.Trees {
		if c := get(t.Race, t.ClassFile); c != nil {
			c.Trees = append(c.Trees, struct {
				Tree string
				Avg  float64
			}{t.Tree, t.Avg})
		}
	}
	byRace := map[string][][2]int{}
	var races []string
	for _, l := range st.Levels {
		if _, ok := byRace[l.Race]; !ok {
			races = append(races, l.Race)
		}
		byRace[l.Race] = append(byRace[l.Race], [2]int{l.Level, l.N})
	}
	for _, race := range races {
		p, ok := out[race]
		if !ok {
			continue
		}
		sum := 0
		for _, x := range byRace[race] {
			sum += x[1]
		}
		target, seen := (sum-1)/2, 0
		for _, x := range byRace[race] {
			if seen += x[1]; seen > target {
				lv := x[0]
				p.MedLv = &lv
				break
			}
		}
		out[race] = p
	}
	return out
}

// ---- sample memo: talents, gear, races and classes share one load per edition.

type sampleMemo struct {
	mu   sync.Mutex
	sets map[string]*memoEntry
}

type memoEntry struct {
	once sync.Once
	at   time.Time
	set  *sampleSet
	err  error
}

var samplesMemo = sampleMemo{sets: map[string]*memoEntry{}}

const sampleMemoTTL = 20 * time.Minute

func (s *Server) samplesFor(ctx context.Context, source string) (*sampleSet, error) {
	samplesMemo.mu.Lock()
	e := samplesMemo.sets[source]
	if e == nil || (!e.at.IsZero() && time.Since(e.at) > sampleMemoTTL) {
		e = &memoEntry{}
		samplesMemo.sets[source] = e
	}
	samplesMemo.mu.Unlock()
	e.once.Do(func() {
		e.set, e.err = s.loadSamples(context.WithoutCancel(ctx), source)
		e.at = time.Now()
		if e.err != nil {
			samplesMemo.mu.Lock()
			if samplesMemo.sets[source] == e {
				delete(samplesMemo.sets, source)
			}
			samplesMemo.mu.Unlock()
		}
	})
	return e.set, e.err
}

// ---- handlers

type profileBody struct {
	Ed     *store.Edition
	Combat string
}

// profileRoutes lists an edition's race and class pages (/tbc/human/, /tbc/paladin/) with their handlers.
func (s *Server) profileRoutes(ed store.Edition) map[string]http.HandlerFunc {
	out := map[string]http.HandlerFunc{}
	if !talentPages[ed.Key] {
		return out
	}
	for _, def := range raceSets[ed.Key] {
		def, slug := def, def.slug()
		out["/"+slug] = func(w http.ResponseWriter, r *http.Request) {
			e, err := s.edition(r)
			if err != nil {
				s.fail(w, r, err)
				return
			}
			s.racePage(w, r, e, slug, def)
		}
	}
	for _, cf := range profileClassList(ed.Key) {
		cf, slug := cf, classSlug(cf)
		out["/"+slug] = func(w http.ResponseWriter, r *http.Request) {
			e, err := s.edition(r)
			if err != nil {
				s.fail(w, r, err)
				return
			}
			s.classPage(w, r, e, slug, cf)
		}
	}
	return out
}

func (s *Server) classPage(w http.ResponseWriter, r *http.Request, ed store.Edition, slug, cf string) {
	data, err := cached(s, w, r, "skin:classes:"+ed.Key, func(ctx context.Context) (string, error) {
		var model map[string]classProfile
		if ed.Key == "forever" {
			raw, err := s.store.ForeverClassRollup(ctx)
			if err != nil {
				return "", err
			}
			if model, err = foreverClassProfiles(raw); err != nil {
				return "", err
			}
		} else {
			set, err := s.samplesFor(ctx, ed.Key)
			if err != nil {
				return "", err
			}
			model = map[string]classProfile{}
			for _, c := range profileClassList(ed.Key) {
				model[c] = classProfileOf(set.Records, c, ed.Key)
			}
		}
		return jsData(classesData(&ed, model)), nil
	})
	if err != nil {
		s.fail(w, r, err)
		return
	}
	combat := ""
	if ed.Key == dungeonSource {
		mode, level := r.URL.Query().Get("combat"), 0
		if mode != "PvP" && mode != "Healing" {
			mode = "PvE"
		}
		if n, err := strconv.Atoi(r.URL.Query().Get("combat_level")); err == nil && n >= 1 && n <= 100 {
			level = n
		}
		combat, err = cached(s, w, r, "skin:classcombat:"+cf+":"+mode+":"+strconv.Itoa(level), func(ctx context.Context) (string, error) {
			ix, err := s.bestiary(ctx)
			if err != nil {
				return "", err
			}
			return s.classCombat(ctx, ix, cf, "/"+ed.Dir+"/"+slug+"/", mode, level)
		})
		if err != nil {
			s.fail(w, r, err)
			return
		}
	}
	g := gameLabel(&ed)
	s.render(w, r, view{tmpl: "classes", title: g + " " + className(cf) + " Talents – WoWCensus", pageKey: "classes", ed: &ed,
		ogNoDesc: true, canonical: "/" + ed.Dir + "/" + slug + "/", markdown: "/" + ed.Dir + "/" + slug + "/index.md",
		body: profileBody{&ed, combat}, script: "classes", vars: map[string]string{"data": data, "asset": AssetVersion},
		desc:  className(cf) + " talents in " + g + " from sampled in-game inspections and last-logout Armory profiles, ranked by how often each build appears.",
		route: map[string]any{"edition": ed.Key, "page": "classes", "base": "/" + ed.Dir + "/", "initial": slug, "queryUrls": false}})
}

func (s *Server) racePage(w http.ResponseWriter, r *http.Request, ed store.Edition, slug string, def raceDef) {
	data, err := cached(s, w, r, "skin:races:"+ed.Key, func(ctx context.Context) (string, error) {
		var model map[string]raceProfile
		if ed.Key == "forever" {
			st, err := s.store.ForeverRaceProfileTables(ctx)
			if err != nil {
				return "", err
			}
			model = foreverRaceProfiles(st)
		} else {
			set, err := s.samplesFor(ctx, ed.Key)
			if err != nil {
				return "", err
			}
			model = map[string]raceProfile{}
			for _, d := range raceSets[ed.Key] {
				model[d.Race] = raceProfileOf(set.Records, d.Race, ed.Key)
			}
		}
		return jsData(racesData(&ed, model)), nil
	})
	if err != nil {
		s.fail(w, r, err)
		return
	}
	g := gameLabel(&ed)
	s.render(w, r, view{tmpl: "races", title: g + " " + def.label() + " Specs & Talents – WoWCensus", pageKey: "races", ed: &ed,
		rawTitle: true, ogNoDesc: true, canonical: "/" + ed.Dir + "/" + slug + "/", markdown: "/" + ed.Dir + "/" + slug + "/index.md",
		body: profileBody{Ed: &ed}, script: "races", vars: map[string]string{"data": data},
		desc:  def.label() + " class builds in " + g + ": popular specs and talents from sampled in-game inspections and last-logout Armory profiles.",
		route: map[string]any{"edition": ed.Key, "page": "races", "base": "/" + ed.Dir + "/", "initial": slug, "queryUrls": false}})
}

// gameLabel is PROFILE_GAMES' gameLabel.
func gameLabel(e *store.Edition) string {
	switch e.Key {
	case "forever":
		return "WoW: Forever"
	case "classic-beta":
		return "WoW: Forever (Beta)"
	case "classic-progression":
		return "TBC Anniversary"
	case "classic":
		return "Classic Era"
	case "sod":
		return "Season of Discovery"
	case "hardcore":
		return "Classic Hardcore"
	case "mop-classic":
		return "Mists of Pandaria Classic"
	}
	return e.Label
}
