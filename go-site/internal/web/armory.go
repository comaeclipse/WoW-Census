package web

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"html"
	"html/template"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"wowcensus.io/go-site/internal/store"
)

// Character pages at /<edition>/character/<12-digit id>/: the Battle.net Armory snapshot drawn as the
// in-game character sheet. Ported from laragon-php/src/ForeverCharacters.php (forever_character_model),
// ArmoryCharacters.php (armory_character_model) and wow2008/pages/character.php.

var classFiles = map[int]string{1: "WARRIOR", 2: "PALADIN", 3: "HUNTER", 4: "ROGUE", 5: "PRIEST", 6: "DEATHKNIGHT", 7: "SHAMAN",
	8: "MAGE", 9: "WARLOCK", 10: "MONK", 11: "DRUID", 12: "DEMONHUNTER", 13: "EVOKER"}

// classMeta is CLASS_META: class file -> name, colour.
var classMeta = map[string][2]string{
	"WARRIOR": {"Warrior", "C79C6E"}, "PALADIN": {"Paladin", "F58CBA"}, "HUNTER": {"Hunter", "ABD473"}, "ROGUE": {"Rogue", "FFF569"},
	"PRIEST": {"Priest", "FFFFFF"}, "SHAMAN": {"Shaman", "0070DE"}, "MAGE": {"Mage", "69CCF0"}, "WARLOCK": {"Warlock", "9482C9"},
	"DRUID": {"Druid", "FF7D0A"}, "DEATHKNIGHT": {"Death Knight", "C41F3B"}, "MONK": {"Monk", "00FF96"},
	"DEMONHUNTER": {"Demon Hunter", "A330C9"}, "EVOKER": {"Evoker", "33937F"},
}

var foreverQuality = map[string]int{"POOR": 0, "COMMON": 1, "UNCOMMON": 2, "RARE": 3, "EPIC": 4, "LEGENDARY": 5, "ARTIFACT": 6, "HEIRLOOM": 7}
var foreverGearSlots = []string{"HEAD", "NECK", "SHOULDER", "BACK", "CHEST", "SHIRT", "TABARD", "WRIST", "HANDS", "WAIST", "LEGS", "FEET",
	"FINGER_1", "FINGER_2", "TRINKET_1", "TRINKET_2", "MAIN_HAND", "OFF_HAND", "RANGED"}
var foreverRulesetTypes = map[string]string{"Normal": "PvE", "PvP": "PvP", "Roleplay": "RP", "Roleplay PvP": "RP-PvP"}

// editionBranch is EDITIONS[*]['branch']: which item icon/name cache an edition shares.
var editionBranch = map[string]string{"forever": "forever", "classic-beta": "forever", "classic-progression": "tbc", "classic": "classic",
	"sod": "classic", "hardcore": "classic", "mop-classic": "mop-classic", "retail": ""}

// ---------------------------------------------------------------- item icon caches (tools/item-icons/*.json)

var itemIcons = struct {
	sync.Mutex
	dir string
	m   map[string]map[string]string
}{m: map[string]map[string]string{}}

// SetItemIconDir points the item icon caches at tools/item-icons (WC_ITEM_ICON_DIR).
func SetItemIconDir(dir string) { itemIcons.dir = dir }

func iconCache(name string) map[string]string {
	itemIcons.Lock()
	defer itemIcons.Unlock()
	if m, ok := itemIcons.m[name]; ok {
		return m
	}
	m := map[string]string{}
	if raw, err := os.ReadFile(filepath.Join(itemIcons.dir, name+".json")); err == nil {
		var any map[string]any
		if json.Unmarshal(raw, &any) == nil {
			for k, v := range any {
				if s, ok := v.(string); ok {
					m[k] = s
				}
			}
		}
	}
	itemIcons.m[name] = m
	return m
}

// iconLookup is PHP's `$a + $b`: the first cache that has the item wins.
func iconLookup(id int, caches ...string) string {
	k := strconv.Itoa(id)
	for _, c := range caches {
		if v := iconCache(c)[k]; v != "" {
			return v
		}
	}
	return ""
}

// ---------------------------------------------------------------- game text

var (
	reAtlas   = regexp.MustCompile(`(?i)\|A:([^:|]+)[^|]*\|a`)
	reQTier   = regexp.MustCompile(`(?i)Quality(?:-(\d+))?-Tier(\d)`)
	reTexture = regexp.MustCompile(`(?i)\|T[^|]*\|t`)
	reLinkH   = regexp.MustCompile(`\|H[^|]*\|h`)
	reColor   = regexp.MustCompile(`(?i)\|c(?:[0-9a-f]{8}|n[^:|]*:)`)
	reSpaces  = regexp.MustCompile(`\s{2,}`)
)

// wowMarkupParts strips the client's inline escapes; tier is the crafted-quality [tier, top tier] or nil.
func wowMarkupParts(s string) (string, []int) {
	var tier []int
	s = reAtlas.ReplaceAllStringFunc(s, func(m string) string {
		name := reAtlas.FindStringSubmatch(m)[1]
		if q := reQTier.FindStringSubmatch(name); q != nil {
			n, _ := strconv.Atoi(q[2])
			top := 3
			if q[1] == "12" {
				top = 2
			}
			tier = []int{n, top}
		}
		return ""
	})
	s = reTexture.ReplaceAllString(s, "")
	s = reLinkH.ReplaceAllString(s, "")
	s = strings.ReplaceAll(s, "|h", "")
	s = reColor.ReplaceAllString(s, "")
	s = strings.ReplaceAll(s, "|r", "")
	s = strings.ReplaceAll(s, "|n", " ")
	s = strings.ReplaceAll(s, "||", "|")
	return strings.TrimSpace(reSpaces.ReplaceAllString(s, " ")), tier
}

func wowText(s string) string {
	t, tier := wowMarkupParts(s)
	if tier != nil {
		return t + " (Tier " + strconv.Itoa(tier[0]) + ")"
	}
	return t
}

func wowTextHTML(s string) string {
	t, tier := wowMarkupParts(s)
	if tier == nil {
		return html.EscapeString(t)
	}
	rank := "bronze"
	if tier[0] >= tier[1] {
		rank = "gold"
	} else if tier[0] == tier[1]-1 {
		rank = "silver"
	}
	n := strconv.Itoa(tier[0])
	return html.EscapeString(t) + ` <span class="wow-tier ` + rank + `" title="Quality tier ` + n + `">` + n + `</span>`
}

// ---------------------------------------------------------------- loose JSON access

type jmap = map[string]any

func jparse(s string) jmap {
	var m jmap
	if s == "" || json.Unmarshal([]byte(s), &m) != nil {
		return jmap{}
	}
	return m
}

func jget(v any, path ...string) any {
	for _, k := range path {
		m, ok := v.(map[string]any)
		if !ok {
			return nil
		}
		v = m[k]
	}
	return v
}

func jstr(v any, path ...string) string {
	switch x := jget(v, path...).(type) {
	case string:
		return x
	case float64:
		return strconv.FormatFloat(x, 'f', -1, 64)
	}
	return ""
}

func jnum(v any, path ...string) (float64, bool) {
	switch x := jget(v, path...).(type) {
	case float64:
		return x, true
	case string:
		f, err := strconv.ParseFloat(x, 64)
		return f, err == nil
	case bool:
		if x {
			return 1, true
		}
		return 0, true
	}
	return 0, false
}

func jint(v any, path ...string) int {
	f, _ := jnum(v, path...)
	return int(f)
}

func jarr(v any, path ...string) []any {
	a, _ := jget(v, path...).([]any)
	return a
}

func jtrue(v any, path ...string) bool {
	switch x := jget(v, path...).(type) {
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

// ---------------------------------------------------------------- page model

type cpGear struct {
	Slot, Name, Type, IconURL, URL string
	ID, Quality                    int
	ItemLevel                      *int
	Lines, Enchants                []string
}

type cpTalent struct {
	Name, Desc string
	Rank       int
}

type cpTree struct {
	Name    string
	Points  int
	Talents []cpTalent
}

type cpProf struct {
	Name, Kind          string
	Skill, Max, Recipes int
}

type cpMap struct {
	Name              string
	Played, Won, Lost int
}

type cpPet struct {
	Name, Creature, Level string
	Active                bool
}

type cpRep struct {
	Name, Standing        string
	Tier, Value, Max, Raw int
}

type kv struct{ K, V string }

type cpStatGroup struct {
	Name string
	Rows []kv
}

type armoryCharacter struct {
	Source, Edition, ID, Region, Name, First, Race, Class, CF, Faction, Guild, GuildURL, Ruleset string
	Level, ItemLevel                                                                             *int
	Achievements                                                                                 int
	LastLogin                                                                                    *time.Time
	Fetched                                                                                      time.Time
	Title, Render, Avatar                                                                        string
	Gear                                                                                         []cpGear
	Trees                                                                                        []cpTree
	Build, MainTree, ActiveSpec                                                                  string
	Professions                                                                                  []cpProf
	ProfessionsAvailable                                                                         bool
	PvPRank, HKs                                                                                 int
	PvPMaps                                                                                      []cpMap
	Stats                                                                                        []cpStatGroup
	Reputations                                                                                  []cpRep
	Mounts, Titles                                                                               []string
	Pets                                                                                         []cpPet
}

func intPtr(n int) *int { return &n }

// gearLines are an Armory equipment entry's tooltip lines: armor, stats, spell descriptions.
func gearLines(it any) []string {
	var lines []string
	if s := jstr(it, "armor", "display", "display_string"); s != "" {
		lines = append(lines, s)
	}
	for _, st := range jarr(it, "stats") {
		if s := jstr(st, "display", "display_string"); s != "" {
			lines = append(lines, s)
		}
	}
	for _, sp := range jarr(it, "spells") {
		if s := jstr(sp, "description"); s != "" {
			lines = append(lines, s)
		}
	}
	return lines
}

func mediaURL(id int) string {
	if m := iconCache("forever-media")[strconv.Itoa(id)]; m != "" {
		return "https://render.worldofwarcraft.com/forever-eu/icons/56/" + m + ".jpg"
	}
	return ""
}

func buildForeverCharacter(ctx context.Context, st *store.Store, c *store.ArmoryCharacter) (*armoryCharacter, error) {
	p, s := c.Profile, c.Snapshot
	m := &armoryCharacter{Source: "forever", Edition: "WoW: Forever", ID: p.PublicID, Region: p.Region, Name: p.Name, First: p.First,
		Level: p.Level, Race: p.RaceName, Class: p.ClassName, CF: classFiles[p.ClassID], Faction: p.Faction, Guild: p.Guild,
		Achievements: len(jarr(jparse(s.Achievements), "achievements")), LastLogin: p.LastLogin, Fetched: s.At}
	m.Ruleset = p.Ruleset
	if t, ok := foreverRulesetTypes[p.Ruleset]; ok {
		m.Ruleset = t
	}

	// Gear: the raw equipment response, or the typed rows in the same shape.
	bySlot := map[string]cpGear{}
	addGear := func(slotType string, g cpGear) { bySlot[slotType] = g }
	if s.Equipment != "" {
		for _, it := range jarr(jparse(s.Equipment), "equipped_items") {
			id := jint(it, "item", "id")
			g := cpGear{Slot: jstr(it, "slot", "name"), ID: id, Name: jstr(it, "name"), Quality: qualityOf(jstr(it, "quality", "type")),
				Lines: gearLines(it)}
			if g.Name == "" {
				g.Name = "Item " + strconv.Itoa(id)
			}
			if lv := jint(it, "level", "value"); lv > 1 {
				g.ItemLevel = intPtr(lv)
			}
			g.Type = jstr(it, "inventory_type", "name")
			if sub := jstr(it, "item_subclass", "name"); sub != "" && sub != "Miscellaneous" {
				g.Type += " · " + sub
			}
			g.Type = strings.TrimSpace(g.Type)
			for _, e := range jarr(it, "enchantments") {
				if d := jstr(e, "display_string"); d != "" {
					g.Enchants = append(g.Enchants, d)
				}
			}
			addGear(jstr(it, "slot", "type"), g)
		}
	} else {
		for _, r := range c.Gear {
			g := cpGear{Slot: r.SlotName, ID: r.ItemID, Name: r.Name, Quality: qualityOf(r.Quality), Lines: nonEmpty(r.Lines...),
				Enchants: nonEmpty(r.Enchants...)}
			if g.Name == "" {
				g.Name = "Item " + strconv.Itoa(r.ItemID)
			}
			if r.ItemLevel != nil && *r.ItemLevel > 1 {
				g.ItemLevel = intPtr(*r.ItemLevel)
			}
			g.Type = r.InventoryType
			if r.Subclass != nil && *r.Subclass != "Miscellaneous" {
				g.Type += " · " + *r.Subclass
			}
			g.Type = strings.TrimSpace(g.Type)
			addGear(r.SlotType, g)
		}
	}
	for _, slot := range foreverGearSlots {
		g, ok := bySlot[slot]
		if !ok {
			continue
		}
		if icon := iconLookup(g.ID, "forever", "classic"); icon != "" {
			g.IconURL = "/assets/images/wow/icons/large/" + icon + ".jpg"
		} else {
			g.IconURL = mediaURL(g.ID)
		}
		g.URL = "/forever/item/" + strconv.Itoa(g.ID)
		m.Gear = append(m.Gear, g)
	}

	// Talents: the active specialization group's trees.
	type spec struct {
		name    string
		spent   int
		talents []cpTalent
	}
	var groups [][]spec
	var activeIdx = -1
	if s.Specs != "" {
		for gi, g := range jarr(jparse(s.Specs), "specialization_groups") {
			var specs []spec
			for _, sp := range jarr(g, "specializations") {
				x := spec{name: jstr(sp, "specialization_name"), spent: jint(sp, "spent_points")}
				if x.name == "" {
					x.name = jstr(sp, "specialization", "name")
				}
				for _, t := range jarr(sp, "talents") {
					x.talents = append(x.talents, talentFromJSON(t, 0))
				}
				specs = append(specs, x)
			}
			groups = append(groups, specs)
			if jtrue(g, "is_active") {
				activeIdx = gi
			}
		}
	} else if len(c.Talents) > 0 {
		gIndex := map[int]int{}
		sIndex := map[[2]int]int{}
		for _, t := range c.Talents {
			gi, ok := gIndex[t.Group]
			if !ok {
				gi = len(groups)
				gIndex[t.Group] = gi
				groups = append(groups, nil)
			}
			if t.Active {
				activeIdx = gi
			}
			si, ok := sIndex[[2]int{t.Group, t.Spec}]
			if !ok {
				si = len(groups[gi])
				sIndex[[2]int{t.Group, t.Spec}] = si
				x := spec{name: t.SpecName}
				if t.Spent != nil {
					x.spent = *t.Spent
				}
				groups[gi] = append(groups[gi], x)
			}
			var tal *cpTalent
			if t.TalentJSON != "" && t.TalentJSON != "null" {
				x := talentFromJSON(jparse(t.TalentJSON), 0)
				tal = &x
			} else if t.HasTalent {
				name := t.TalentName
				if name == "" {
					name = t.SpellName
				}
				rank := 0
				if t.TalentRank != nil {
					rank = *t.TalentRank
				}
				tal = &cpTalent{Name: name, Rank: rank, Desc: t.Description}
			}
			if tal != nil {
				groups[gi][si].talents = append(groups[gi][si].talents, *tal)
			}
		}
	}
	if activeIdx < 0 && len(groups) > 0 {
		activeIdx = 0
	}
	if activeIdx >= 0 {
		for _, sp := range groups[activeIdx] {
			m.Trees = append(m.Trees, cpTree{Name: sp.name, Points: sp.spent, Talents: sp.talents})
		}
	}

	prof := jparse(s.Professions)
	for _, kind := range [][2]string{{"primaries", "Primary"}, {"secondaries", "Secondary"}} {
		for _, pr := range jarr(prof, kind[0]) {
			var tier any
			if ts := jarr(pr, "tiers"); len(ts) > 0 {
				tier = ts[0]
			}
			name := jstr(pr, "profession", "name")
			if name == "" {
				name = jstr(tier, "tier", "name")
			}
			m.Professions = append(m.Professions, cpProf{Name: name, Kind: kind[1], Skill: jint(tier, "skill_points"),
				Max: jint(tier, "max_skill_points"), Recipes: len(jarr(tier, "known_recipes"))})
		}
	}
	m.ProfessionsAvailable = true

	pvpFrom(m, jparse(s.PvP))

	stj := jparse(s.Statistics)
	eff := func(k string) *string {
		if f, ok := jnum(stj, k, "effective"); ok {
			v := commas(int64(f))
			return &v
		}
		return nil
	}
	pct := func(k string) *string {
		if f, ok := jnum(stj, k, "value"); ok {
			v := phpFloat(round2(f)) + "%"
			return &v
		}
		return nil
	}
	intAt := func(k string) *string {
		if f, ok := jnum(stj, k); ok {
			v := commas(int64(f))
			return &v
		}
		return nil
	}
	power := jstr(stj, "power_type", "name")
	if power == "" {
		power = "Power"
	}
	var regen *string
	if f, ok := jnum(stj, "mana_regen"); ok {
		v := phpFloat(math.Round(f*10) / 10)
		regen = &v
	}
	m.Stats = statGroups([]statGroup{
		{"Base", []statRow{{"Health", intAt("health")}, {power, intAt("power")}, {"Strength", eff("strength")}, {"Agility", eff("agility")},
			{"Stamina", eff("stamina")}, {"Intellect", eff("intellect")}, {"Spirit", eff("spirit")}, {"Armor", eff("armor")}}},
		{"Melee & Ranged", []statRow{{"Attack power", intAt("attack_power")}, {"Melee crit", pct("melee_crit")}, {"Ranged crit", pct("ranged_crit")},
			{"Dodge", pct("dodge")}, {"Parry", pct("parry")}, {"Block", pct("block")}}},
		{"Spell", []statRow{{"Spell power", intAt("spell_power")}, {"Healing", intAt("spell_healing")}, {"Spell crit", pct("spell_crit")},
			{"Mana regen", regen}}},
		{"Resistances", []statRow{{"Fire", eff("fire_resistance")}, {"Nature", eff("nature_resistance")}, {"Frost", eff("frost_resistance")},
			{"Shadow", eff("shadow_resistance")}, {"Arcane", eff("arcane_resistance")}}},
	})

	m.Reputations = repsFrom(jparse(s.Reputations), true)
	mediaFrom(m, jparse(s.Media))
	for _, x := range jarr(jparse(s.Mounts), "mounts") {
		if n := jstr(x, "mount", "name"); n != "" {
			m.Mounts = append(m.Mounts, n)
		}
	}
	for _, x := range jarr(jparse(s.Titles), "titles") {
		if n := jstr(x, "name"); n != "" {
			m.Titles = append(m.Titles, n)
		}
	}
	for _, x := range jarr(jparse(s.Pets), "hunter_pets") {
		m.Pets = append(m.Pets, cpPet{Name: jstr(x, "name"), Level: jstr(x, "level"), Creature: jstr(x, "creature", "name"), Active: jtrue(x, "is_active")})
	}
	m.Title = jstr(jparse(s.Profile), "active_title", "display_string")

	// The census guild page, when the census knows the guild in this region, realm type and faction.
	if t, ok := foreverRulesetTypes[p.Ruleset]; ok && p.Guild != "" && (p.Faction == "Alliance" || p.Faction == "Horde") {
		gid := guildHashID("forever", "forever:"+p.Region+":"+t+":"+p.Faction, p.Guild)
		if ok, err := st.CensusGuildKnown(ctx, "forever", gid); err != nil {
			return nil, err
		} else if ok {
			m.GuildURL = "/forever/guilds/" + gid + "/"
		}
	}

	m.ItemLevel = p.ItemLevel
	if m.ItemLevel == nil {
		sum, n := 0, 0
		for _, g := range m.Gear {
			if g.Slot != "Shirt" && g.Slot != "Tabard" && g.ItemLevel != nil && *g.ItemLevel != 0 {
				sum += *g.ItemLevel
				n++
			}
		}
		if n > 0 {
			m.ItemLevel = intPtr(int(math.Round(float64(sum) / float64(n))))
		}
	}
	finishTrees(m)
	return m, nil
}

func buildEditionCharacter(ctx context.Context, st *store.Store, ed store.Edition, c *store.ArmoryCharacter) (*armoryCharacter, error) {
	p, s := c.Profile, c.Snapshot
	m := &armoryCharacter{Source: ed.Key, Edition: ed.Label, ID: p.PublicID, Region: p.Region, Name: p.Name, First: p.First,
		Level: p.Level, Race: p.RaceName, Class: p.ClassName, CF: classFiles[p.ClassID], Faction: p.Faction, Guild: p.Guild,
		Ruleset: p.RealmName, ItemLevel: p.ItemLevel, LastLogin: p.LastLogin, Fetched: s.At, Title: c.Title}
	if m.Level == nil {
		m.Level = intPtr(0)
	}
	branch := editionBranch[ed.Key]
	if branch == "" {
		branch = "retail"
	}
	for _, r := range c.Gear {
		g := cpGear{Slot: r.SlotName, ID: r.ItemID, Name: r.Name, Quality: qualityOf(r.Quality), ItemLevel: r.ItemLevel,
			Lines: nonEmpty(r.Lines...), Enchants: nonEmpty(r.Enchants...), URL: "/" + ed.Dir + "/item/" + strconv.Itoa(r.ItemID)}
		if g.Name == "" {
			g.Name = "Item " + strconv.Itoa(r.ItemID)
		}
		g.Type = r.InventoryType
		if r.Subclass != nil && *r.Subclass != "" {
			g.Type += " · " + *r.Subclass
		}
		g.Type = strings.TrimSpace(g.Type)
		if icon := iconLookup(r.ItemID, ed.Key, branch); icon != "" {
			g.IconURL = "/assets/images/wow/icons/large/" + icon + ".jpg"
		}
		m.Gear = append(m.Gear, g)
	}

	specs := jparse(s.Specs)
	var active any
	for _, g := range jarr(specs, "specialization_groups") {
		if jtrue(g, "is_active") {
			active = g
		}
	}
	if gs := jarr(specs, "specialization_groups"); active == nil && len(gs) > 0 {
		active = gs[0]
	}
	defaultRank := 0
	activeSpecs := jarr(active, "specializations")
	if ed.Key == "mop-classic" && len(jarr(specs, "specializations")) > 0 {
		m.ActiveSpec = jstr(specs, "active_specialization", "name")
		activeID := jint(specs, "active_specialization", "id")
		list := jarr(specs, "specializations")
		sp := list[0]
		for _, cand := range list {
			if activeID != 0 && jint(cand, "specialization", "id") == activeID {
				sp = cand
				break
			}
		}
		activeSpecs = []any{sp}
		defaultRank = 1
	}
	for _, sp := range activeSpecs {
		var tals []cpTalent
		sum := 0
		for _, t := range jarr(sp, "talents") {
			x := talentFromJSON(t, defaultRank)
			tals = append(tals, x)
			sum += x.Rank
		}
		name := jstr(sp, "specialization_name")
		if name == "" {
			name = jstr(sp, "specialization", "name")
		}
		pts := sum
		if f, ok := jnum(sp, "spent_points"); ok {
			pts = int(f)
		}
		m.Trees = append(m.Trees, cpTree{Name: name, Points: pts, Talents: tals})
	}
	if ed.Key == "retail" {
		m.ActiveSpec = jstr(specs, "active_specialization", "name")
		loadout := retailLoadout(specs)
		var need []int
		for _, key := range []string{"selected_class_talents", "selected_spec_talents", "selected_hero_talents"} {
			for _, t := range jarr(loadout, key) {
				if _, has := jget(t, "tooltip", "spell_tooltip", "description").(string); !has {
					if id := jint(t, "tooltip", "spell_tooltip", "spell", "id"); id > 0 {
						need = append(need, id)
					}
				}
			}
		}
		texts, err := st.TalentTexts(ctx, need)
		if err != nil {
			return nil, err
		}
		m.Trees = nil
		names := [][2]string{
			{"selected_class_talents", orDefault(jstr(loadout, "selected_class_talent_tree", "name"), "Class")},
			{"selected_spec_talents", orDefault(jstr(specs, "active_specialization", "name"), "Specialization")},
			{"selected_hero_talents", orDefault(jstr(loadout, "selected_hero_talent_tree", "name"), "Hero")},
		}
		for _, kn := range names {
			var tals []cpTalent
			sum := 0
			for _, t := range jarr(loadout, kn[0]) {
				name := jstr(t, "tooltip", "talent", "name")
				if name == "" {
					name = jstr(t, "tooltip", "spell_tooltip", "spell", "name")
				}
				if name == "" {
					id := jstr(t, "id")
					if id == "" {
						id = "unknown"
					}
					name = "Talent node " + id
				}
				rank := 1
				if f, ok := jnum(t, "rank"); ok {
					rank = int(f)
				} else if f, ok := jnum(t, "default_points"); ok {
					rank = int(f)
				}
				if rank < 1 {
					rank = 1
				}
				desc, has := jget(t, "tooltip", "spell_tooltip", "description").(string)
				if !has {
					desc = texts[jint(t, "tooltip", "spell_tooltip", "spell", "id")]
				}
				tals = append(tals, cpTalent{Name: name, Rank: rank, Desc: desc})
				sum += rank
			}
			if len(tals) > 0 {
				m.Trees = append(m.Trees, cpTree{Name: kn[1], Points: sum, Talents: tals})
			}
		}
	}

	for _, pr := range c.Professions {
		kind := "Secondary"
		if pr.Kind == "primary" {
			kind = "Primary"
		}
		name := pr.Profession
		if name == "" {
			name = pr.Tier
		}
		m.Professions = append(m.Professions, cpProf{Name: name, Kind: kind, Skill: pr.Skill, Max: pr.Max, Recipes: pr.Recipes})
	}
	m.ProfessionsAvailable = c.HasProfessions
	pvpFrom(m, jparse(s.PvP))

	stj := jparse(s.Statistics)
	raw := func(k string) *string {
		if f, ok := jnum(stj, k); ok {
			v := phpNumber(f)
			return &v
		}
		return nil
	}
	eff := func(k string) *string {
		if f, ok := jnum(stj, k, "effective"); ok {
			v := commas(int64(f))
			return &v
		}
		return nil
	}
	pct := func(k string) *string {
		if f, ok := jnum(stj, k, "value"); ok {
			v := phpFloat(round2(f)) + "%"
			return &v
		}
		return nil
	}
	power := jstr(stj, "power_type", "name")
	if power == "" {
		power = "Power"
	}
	m.Stats = statGroups([]statGroup{
		{"Base", []statRow{{"Health", raw("health")}, {power, raw("power")}, {"Strength", eff("strength")}, {"Agility", eff("agility")},
			{"Stamina", eff("stamina")}, {"Intellect", eff("intellect")}, {"Armor", eff("armor")}}},
		{"Combat", []statRow{{"Attack power", raw("attack_power")}, {"Melee crit", pct("melee_crit")}, {"Ranged crit", pct("ranged_crit")},
			{"Spell power", raw("spell_power")}, {"Spell crit", pct("spell_crit")}, {"Dodge", pct("dodge")}, {"Parry", pct("parry")}}},
	})
	m.Reputations = repsFrom(jparse(s.Reputations), false)
	mediaFrom(m, jparse(s.Media))
	ach := jparse(s.Achievements)
	if f, ok := jnum(ach, "total_quantity"); ok {
		m.Achievements = int(f)
	} else {
		m.Achievements = len(jarr(ach, "achievements"))
	}
	finishTrees(m)
	return m, nil
}

func orDefault(s, d string) string {
	if s == "" {
		return d
	}
	return s
}

func retailLoadout(specs jmap) any {
	list := jarr(specs, "specializations")
	var active any
	if len(list) > 0 {
		active = list[0]
	}
	if _, ok := jnum(specs, "active_specialization", "id"); ok {
		activeID := jint(specs, "active_specialization", "id")
		for _, sp := range list {
			if activeID == jint(sp, "specialization", "id") {
				active = sp
				break
			}
		}
	}
	loadouts := jarr(active, "loadouts")
	for _, l := range loadouts {
		if jtrue(l, "is_active") {
			return l
		}
	}
	if len(loadouts) > 0 {
		return loadouts[0]
	}
	return jmap{}
}

func talentFromJSON(t any, defaultRank int) cpTalent {
	name := jstr(t, "talent", "name")
	if name == "" {
		name = jstr(t, "spell_tooltip", "spell", "name")
	}
	rank := defaultRank
	if f, ok := jnum(t, "talent_rank"); ok {
		rank = int(f)
	}
	return cpTalent{Name: name, Rank: rank, Desc: jstr(t, "spell_tooltip", "description")}
}

func finishTrees(m *armoryCharacter) {
	var pts []string
	best := -1
	for i, t := range m.Trees {
		pts = append(pts, strconv.Itoa(t.Points))
		if best < 0 || t.Points > m.Trees[best].Points {
			best = i
		}
	}
	m.Build = strings.Join(pts, " / ")
	if best >= 0 {
		m.MainTree = m.Trees[best].Name
	}
}

func qualityOf(t string) int {
	if q, ok := foreverQuality[t]; ok {
		return q
	}
	return 1
}

func pvpFrom(m *armoryCharacter, pv jmap) {
	m.PvPRank, m.HKs = jint(pv, "pvp_rank"), jint(pv, "honorable_kills")
	for _, x := range jarr(pv, "pvp_map_statistics") {
		m.PvPMaps = append(m.PvPMaps, cpMap{Name: jstr(x, "world_map", "name"), Played: jint(x, "match_statistics", "played"),
			Won: jint(x, "match_statistics", "won"), Lost: jint(x, "match_statistics", "lost")})
	}
}

func repsFrom(r jmap, byName bool) []cpRep {
	var out []cpRep
	for _, x := range jarr(r, "reputations") {
		out = append(out, cpRep{Name: jstr(x, "faction", "name"), Standing: jstr(x, "standing", "name"), Tier: jint(x, "standing", "tier"),
			Value: jint(x, "standing", "value"), Max: jint(x, "standing", "max"), Raw: jint(x, "standing", "raw")})
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].Raw != out[j].Raw {
			return out[i].Raw > out[j].Raw
		}
		return byName && out[i].Name < out[j].Name
	})
	return out
}

func mediaFrom(m *armoryCharacter, md jmap) {
	for _, a := range jarr(md, "assets") {
		switch jstr(a, "key") {
		case "main-raw":
			m.Render = jstr(a, "value")
		case "avatar":
			m.Avatar = jstr(a, "value")
		}
	}
}

type statRow struct {
	k string
	v *string
}
type statGroup struct {
	name string
	rows []statRow
}

// statGroups drops unknown and zero values, then empty groups (PHP's array_filter on both levels).
func statGroups(groups []statGroup) []cpStatGroup {
	var out []cpStatGroup
	for _, g := range groups {
		var rows []kv
		for _, r := range g.rows {
			if r.v == nil || *r.v == "0" || *r.v == "0%" {
				continue
			}
			rows = append(rows, kv{r.k, *r.v})
		}
		if len(rows) > 0 {
			out = append(out, cpStatGroup{g.name, rows})
		}
	}
	return out
}

func round2(f float64) float64 { return math.Round(f*100) / 100 }

// phpFloat prints a float the way PHP's string conversion does (no trailing zeros).
func phpFloat(f float64) string { return strconv.FormatFloat(f, 'f', -1, 64) }

// phpNumber is a raw JSON number as the 2008 skin prints it: whole numbers get thousands separators.
func phpNumber(f float64) string {
	if f == math.Trunc(f) {
		return commas(int64(f))
	}
	return phpFloat(f)
}

// guildHashID is guild_hash_id(): the 12-digit realm-free guild page id.
func guildHashID(source, scope, guild string) string {
	return hashID(source + "\n" + scope + "\n" + guild)
}

// hashID is PHP's (string)(100000000000 + hexdec(substr(sha256(s), 0, 13)) % 900000000000).
func hashID(s string) string {
	sum := sha256.Sum256([]byte(s))
	n, _ := strconv.ParseUint(hex.EncodeToString(sum[:])[:13], 16, 64)
	return strconv.FormatUint(100000000000+n%900000000000, 10)
}

// ---------------------------------------------------------------- rendering

var qualityClass = map[int]string{0: "q0", 1: "q1", 2: "q2", 3: "q3", 4: "q4", 5: "q5", 6: "q5", 7: "q5"}
var repTier = map[int]string{0: "#cc2222", 1: "#ff4400", 2: "#ff8800", 3: "#c8c800", 4: "#00b800", 5: "#00b880", 6: "#00b8b8", 7: "#00a0ff"}

type cpView struct {
	Level                                     string
	C                                         *armoryCharacter
	ClassColor, Kicker, TitleLine, ILvl       string
	TalentNote, HKs, HKNote, LastLogin, Fetch string
	Left, Right, Weapons                      []template.HTML
	Trees                                     []cpTreeView
	Profs                                     []cpProfView
	Reps                                      []cpRepView
	Strip                                     []kv
	StripCols                                 int
	MountCount                                int
	Achievements                              string
}

type cpTreeView struct {
	cpTree
	Width int
}
type cpProfView struct {
	cpProf
	Width   int
	Recipes string
}
type cpRepView struct {
	cpRep
	Color, Title string
	Width        int
}

func (s *Server) armoryCharacterView(m *armoryCharacter) cpView {
	v := cpView{C: m, ClassColor: "#C0C0C0", ILvl: "—", HKs: commas(int64(m.HKs)), HKNote: "lifetime", LastLogin: "—",
		Fetch: "Armory read " + m.Fetched.UTC().Format("Jan 2, 2006"), MountCount: len(m.Mounts), Achievements: commas(int64(m.Achievements))}
	if cm, ok := classMeta[m.CF]; ok {
		v.ClassColor = "#" + cm[1]
	}
	v.Kicker = strings.Join(nonEmpty(orDefault(m.Edition, "WoW: Forever"), strings.TrimSpace(strings.ToUpper(m.Region)+" "+m.Ruleset), m.Faction), " · ")
	if m.Level != nil {
		v.Level = strconv.Itoa(*m.Level)
	}
	if m.Title != "" {
		v.TitleLine = strings.ReplaceAll(m.Title, "{name}", m.First)
	}
	if m.ItemLevel != nil {
		v.ILvl = strconv.Itoa(*m.ItemLevel)
	}
	switch {
	case len(m.Trees) == 0:
		v.TalentNote = "talent data unavailable"
	case m.ActiveSpec != "":
		v.TalentNote = m.ActiveSpec
	case m.MainTree != "":
		v.TalentNote = "mostly " + m.MainTree
	default:
		v.TalentNote = "no points spent"
	}
	if m.PvPRank != 0 {
		v.HKNote = "PvP rank " + strconv.Itoa(m.PvPRank)
	}
	if m.LastLogin != nil {
		v.LastLogin = m.LastLogin.UTC().Format("Jan 2, 2006")
	}
	bySlot := map[string]cpGear{}
	for _, g := range m.Gear {
		bySlot[g.Slot] = g
	}
	slot := func(name string) template.HTML {
		g, ok := bySlot[name]
		if !ok {
			return template.HTML(`<div class="cp-slot cp-empty"><span class="cp-icon"></span><span class="cp-txt"><b>` + html.EscapeString(name) + `</b><small>Empty</small></span></div>`)
		}
		lines := make([]string, len(g.Lines))
		for i, l := range g.Lines {
			lines[i] = wowText(l)
		}
		ench := make([]string, len(g.Enchants))
		for i, e := range g.Enchants {
			ench[i] = wowText(e)
		}
		tip := map[string]any{"n": g.Name, "q": g.Quality, "t": g.Type, "i": g.ItemLevel, "l": lines, "x": ench}
		tipJSON, _ := json.Marshal(tip)
		img := ""
		if g.IconURL != "" {
			img = `<img src="` + html.EscapeString(g.IconURL) + `" alt="" loading="lazy">`
		}
		e := ""
		if len(g.Enchants) > 0 {
			e = ` · <em>` + wowTextHTML(strings.TrimPrefix(g.Enchants[0], "Enchanted: ")) + `</em>`
		}
		sub := html.EscapeString(name)
		if g.ItemLevel != nil && *g.ItemLevel != 0 {
			sub = `<span class="cp-ilvl">iLvl ` + strconv.Itoa(*g.ItemLevel) + `</span>`
		}
		qc := qualityClass[g.Quality]
		if qc == "" {
			qc = "q1"
		}
		return template.HTML(`<a class="cp-slot ` + qc + `" href="` + html.EscapeString(g.URL) + `" data-item="` + html.EscapeString(string(tipJSON)) +
			`" aria-label="` + html.EscapeString(name+": "+g.Name) + `"><span class="cp-icon">` + img + `</span><span class="cp-txt"><b>` +
			html.EscapeString(g.Name) + `</b><small>` + sub + e + `</small></span></a>`)
	}
	for _, n := range []string{"Head", "Neck", "Shoulders", "Back", "Chest", "Shirt", "Tabard", "Wrist"} {
		v.Left = append(v.Left, slot(n))
	}
	for _, n := range []string{"Hands", "Waist", "Legs", "Feet", "Ring 1", "Ring 2", "Trinket 1", "Trinket 2"} {
		v.Right = append(v.Right, slot(n))
	}
	for _, n := range []string{"Main Hand", "Off Hand", "Ranged"} {
		v.Weapons = append(v.Weapons, slot(n))
	}
	for _, t := range m.Trees {
		v.Trees = append(v.Trees, cpTreeView{t, int(math.Min(100, math.Round(float64(t.Points)/51*100)))})
	}
	for _, p := range m.Professions {
		w := 0
		if p.Max != 0 {
			w = int(math.Round(float64(p.Skill) / float64(p.Max) * 100))
		}
		rec := ""
		if p.Recipes != 0 {
			rec = commas(int64(p.Recipes))
		}
		v.Profs = append(v.Profs, cpProfView{p, w, rec})
	}
	for _, r := range m.Reputations {
		w := 100
		if r.Max != 0 {
			w = int(math.Min(100, math.Round(float64(r.Value)/float64(r.Max)*100)))
		}
		c := repTier[r.Tier]
		if c == "" {
			c = "#00b800"
		}
		v.Reps = append(v.Reps, cpRepView{r, c, commas(int64(r.Value)) + " / " + commas(int64(r.Max)), w})
	}
	// The bottom strip: health, the class's power, attack power, armor.
	stat := func(group, key string) (string, bool) {
		for _, g := range m.Stats {
			if g.Name == group {
				for _, r := range g.Rows {
					if r.K == key {
						return r.V, true
					}
				}
			}
		}
		return "", false
	}
	if x, ok := stat("Base", "Health"); ok {
		v.Strip = append(v.Strip, kv{"Health", x})
	}
	powerLabel := "Mana"
	if m.CF == "WARRIOR" {
		powerLabel = "Rage"
	} else if m.CF == "ROGUE" {
		powerLabel = "Energy"
	}
	for _, k := range []string{"Mana", "Rage", "Energy"} {
		if x, ok := stat("Base", k); ok {
			v.Strip = append(v.Strip, kv{powerLabel, x})
			break
		}
	}
	if x, ok := stat("Melee & Ranged", "Attack power"); ok {
		v.Strip = append(v.Strip, kv{"Attack power", x})
	}
	if x, ok := stat("Base", "Armor"); ok {
		v.Strip = append(v.Strip, kv{"Armor", x})
	}
	v.StripCols = len(v.Strip)
	return v
}

func (s *Server) armoryCharacterPage(w http.ResponseWriter, r *http.Request, ed store.Edition, id string) {
	m, err := cached(s, w, r, "armory-char:"+ed.Key+":"+id, func(ctx context.Context) (*armoryCharacter, error) {
		if ed.Key == "forever" {
			c, err := s.store.ForeverCharacter(ctx, id)
			if err != nil {
				return nil, err
			}
			return buildForeverCharacter(ctx, s.store, c)
		}
		c, err := s.store.EditionCharacter(ctx, ed.Key, id)
		if err != nil {
			return nil, err
		}
		return buildEditionCharacter(ctx, s.store, ed, c)
	})
	if err != nil {
		s.fail(w, r, err)
		return
	}
	title := m.Name + " – " + strings.Join(nonEmpty(levelLabel(m.Level), m.Race, m.Class), " ") + " – " + orDefault(m.Edition, "WoW: Forever")
	bits := strings.Join(nonEmpty(levelLabel(m.Level), m.Race, m.Class), " ")
	var desc string
	if ed.Key == "forever" {
		desc = m.Name + " is a " + bits + " on WoW: Forever (" + strings.ToUpper(m.Region) + " " + m.Ruleset + ")"
		if m.Guild != "" {
			desc += " in <" + m.Guild + ">"
		}
		desc += ". Gear, talents, professions and PvP from the Battle.net Armory."
	} else {
		lvl := ""
		if m.Level != nil {
			lvl = strconv.Itoa(*m.Level)
		}
		desc = m.Name + " is a " + strings.TrimSpace("Level "+lvl+" "+m.Race+" "+m.Class) + " on " + m.Edition + ". Gear, talents and profile details from the Battle.net Armory."
	}
	s.render(w, r, view{tmpl: "armory_character", title: title + " – WoWCensus", desc: desc, canonical: "/" + ed.Dir + "/character/" + id + "/",
		pageKey: "guilds", ed: &ed, body: s.armoryCharacterView(m), script: "character"})
}

func levelLabel(l *int) string {
	if l == nil || *l == 0 {
		return ""
	}
	return "Level " + strconv.Itoa(*l)
}
