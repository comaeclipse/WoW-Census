package web

import (
	"context"
	"fmt"
	"math"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"wowcensus.io/go-site/internal/store"
)

// The Forever bestiary (/forever/npc/), spell pages and class combat tables, ported from
// laragon-php/src/Bestiary.php.

type bxAbility struct {
	ID                         int
	Name                       string
	School                     *int
	Casts, Hits, Crits, Misses int
	Lo, Hi                     *int
	Total                      int64
}

type bxLevel struct {
	Lv, N, Lo, Hi int
	Armor         *int
}

type bxPlace struct {
	Name string
	N    int
}

type bxMob struct {
	Slug, Name   string
	IDs          []int
	Logs, Deaths int
	Levels       []bxLevel
	Abilities    []bxAbility
	Places       []bxPlace
}

type bestiaryIndex struct {
	order   []string
	mobs    map[string]*bxMob
	logs    store.LogsSummary
	icons   map[int]string
	builtAt time.Time
}

var bestiaryMemo struct {
	sync.Mutex
	ix *bestiaryIndex
}

func (s *Server) bestiary(ctx context.Context) (*bestiaryIndex, error) {
	bestiaryMemo.Lock()
	defer bestiaryMemo.Unlock()
	if bestiaryMemo.ix != nil && time.Since(bestiaryMemo.ix.builtAt) < 10*time.Minute {
		return bestiaryMemo.ix, nil
	}
	g := dungeonSource
	rows, err := s.store.BestiaryRows(ctx, g)
	if err != nil {
		return nil, err
	}
	logs, err := s.store.CombatLogsSummary(ctx, g)
	if err != nil {
		return nil, err
	}
	icons, err := s.store.SpellIcons(ctx, g)
	if err != nil {
		return nil, err
	}
	ix := &bestiaryIndex{mobs: map[string]*bxMob{}, logs: logs, icons: icons, builtAt: time.Now()}
	totals := map[int]store.NpcTotals{}
	for _, t := range rows.Totals {
		totals[t.ID] = t
	}
	levels := map[int][]bxLevel{}
	for _, l := range rows.Levels {
		levels[l.ID] = append(levels[l.ID], bxLevel{l.Level, l.N, l.Lo, l.Hi, l.Armor})
	}
	abilities := map[int][]bxAbility{}
	for _, a := range rows.Abilities {
		abilities[a.ID] = append(abilities[a.ID], bxAbility{a.SpellID, a.Ability, a.School, a.Casts, a.Hits, a.Crits, a.Misses, a.Lo, a.Hi, a.Total})
	}
	type plc struct {
		keys []string
		n    map[string]int
	}
	places := map[int]*plc{}
	for _, p := range rows.Places {
		x := places[p.ID]
		if x == nil {
			x = &plc{n: map[string]int{}}
			places[p.ID] = x
		}
		if _, ok := x.n[p.Place]; !ok {
			x.keys = append(x.keys, p.Place)
		}
		x.n[p.Place] += p.N
	}
	type agg struct {
		m      *bxMob
		lv     map[int]*bxLevel
		lvKeys []int
		ab     map[string]*bxAbility
		abKeys []string
		plKeys []string
		pl     map[string]int
	}
	aggs := map[string]*agg{}
	for _, n := range rows.Names {
		if len(levels[n.ID]) == 0 {
			continue
		}
		slug := npcSlug(n.Name)
		if slug == "" {
			continue
		}
		e := aggs[slug]
		if e == nil {
			e = &agg{m: &bxMob{Slug: slug, Name: n.Name}, lv: map[int]*bxLevel{}, ab: map[string]*bxAbility{}, pl: map[string]int{}}
			aggs[slug] = e
			ix.order = append(ix.order, slug)
		}
		e.m.IDs = append(e.m.IDs, n.ID)
		e.m.Logs = max(e.m.Logs, totals[n.ID].Logs)
		e.m.Deaths += totals[n.ID].Deaths
		for _, x := range levels[n.ID] {
			if y, ok := e.lv[x.Lv]; ok {
				y.N += x.N
				y.Lo = min(y.Lo, x.Lo)
				y.Hi = max(y.Hi, x.Hi)
				a := 0
				if y.Armor != nil {
					a = *y.Armor
				}
				if x.Armor != nil {
					a = max(a, *x.Armor)
				}
				if a != 0 {
					y.Armor = &a
				} else {
					y.Armor = nil
				}
			} else {
				c := x
				e.lv[x.Lv] = &c
				e.lvKeys = append(e.lvKeys, x.Lv)
			}
		}
		for _, a := range abilities[n.ID] {
			if a.Casts == 0 && a.Hits == 0 {
				continue
			}
			k := strconv.Itoa(a.ID) + "|" + a.Name
			if y, ok := e.ab[k]; ok {
				lo := math.MaxInt
				if y.Lo != nil {
					lo = *y.Lo
				}
				if a.Lo != nil {
					lo = min(lo, *a.Lo)
				}
				hi := 0
				if y.Hi != nil {
					hi = *y.Hi
				}
				if a.Hi != nil {
					hi = max(hi, *a.Hi)
				}
				m := bxAbility{ID: a.ID, Name: a.Name, School: a.School, Casts: y.Casts + a.Casts, Hits: y.Hits + a.Hits, Crits: y.Crits + a.Crits,
					Misses: y.Misses + a.Misses, Total: y.Total + a.Total}
				if lo != math.MaxInt {
					m.Lo = &lo
				}
				if hi != 0 {
					m.Hi = &hi
				}
				*y = m
			} else {
				c := a
				e.ab[k] = &c
				e.abKeys = append(e.abKeys, k)
			}
		}
		if p := places[n.ID]; p != nil {
			for _, k := range p.keys {
				if _, ok := e.pl[k]; !ok {
					e.plKeys = append(e.plKeys, k)
				}
				e.pl[k] += p.n[k]
			}
		}
	}
	for _, slug := range ix.order {
		e := aggs[slug]
		sort.Ints(e.lvKeys)
		for _, k := range e.lvKeys {
			e.m.Levels = append(e.m.Levels, *e.lv[k])
		}
		for _, k := range e.plKeys {
			e.m.Places = append(e.m.Places, bxPlace{k, e.pl[k]})
		}
		sort.SliceStable(e.m.Places, func(i, j int) bool { return e.m.Places[i].N > e.m.Places[j].N })
		for _, k := range e.abKeys {
			e.m.Abilities = append(e.m.Abilities, *e.ab[k])
		}
		sort.SliceStable(e.m.Abilities, func(i, j int) bool {
			a, b := e.m.Abilities[i], e.m.Abilities[j]
			if (a.ID != 0) != (b.ID != 0) {
				return a.ID == 0
			}
			if a.Total != b.Total {
				return a.Total > b.Total
			}
			return a.Casts > b.Casts
		})
		ix.mobs[slug] = e.m
	}
	sort.SliceStable(ix.order, func(i, j int) bool {
		a, b := ix.mobs[ix.order[i]], ix.mobs[ix.order[j]]
		if a.Levels[0].Lv != b.Levels[0].Lv {
			return a.Levels[0].Lv < b.Levels[0].Lv
		}
		return a.Name < b.Name
	})
	bestiaryMemo.ix = ix
	return ix, nil
}

// bestiaryRange is bestiary_range().
func bestiaryRange(values ...*int) string {
	lo, hi, any := math.MaxInt, math.MinInt, false
	for _, v := range values {
		if v != nil {
			lo, hi, any = min(lo, *v), max(hi, *v), true
		}
	}
	if !any {
		return ""
	}
	if lo == hi {
		return commas(int64(lo))
	}
	return commas(int64(lo)) + "–" + commas(int64(hi))
}

func ip(n int) *int { return &n }

func (m *bxMob) levels() string {
	var v []*int
	for _, l := range m.Levels {
		v = append(v, ip(l.Lv))
	}
	return bestiaryRange(v...)
}

func (m *bxMob) health() string {
	var v []*int
	for _, l := range m.Levels {
		v = append(v, ip(l.Lo))
	}
	for _, l := range m.Levels {
		v = append(v, ip(l.Hi))
	}
	return bestiaryRange(v...)
}

func (m *bxMob) melee() *bxAbility {
	for i, a := range m.Abilities {
		if a.ID == 0 && a.Hits > 0 {
			return &m.Abilities[i]
		}
	}
	return nil
}

func (m *bxMob) hardest() *bxAbility {
	var h *bxAbility
	for i, a := range m.Abilities {
		if a.Hi != nil && (h == nil || *a.Hi > *h.Hi) {
			h = &m.Abilities[i]
		}
	}
	return h
}

func (m *bxMob) spells() []bxAbility {
	var out []bxAbility
	for _, a := range m.Abilities {
		if a.ID != 0 {
			out = append(out, a)
		}
	}
	return out
}

func (m *bxMob) firstPlace() string {
	if len(m.Places) == 0 {
		return ""
	}
	return m.Places[0].Name
}

func (m *bxMob) placeNames() []string {
	var out []string
	for _, p := range m.Places {
		out = append(out, p.Name)
	}
	return out
}

func (m *bxMob) hasPlace(name string) bool {
	for _, p := range m.Places {
		if p.Name == name {
			return true
		}
	}
	return false
}

var bestiarySchools = []struct {
	bit  int
	name string
}{{1, "Physical"}, {2, "Holy"}, {4, "Fire"}, {8, "Nature"}, {16, "Frost"}, {32, "Shadow"}, {64, "Arcane"}}

func bestiarySchool(school *int) string {
	if school == nil || *school == 0 {
		return ""
	}
	var parts []string
	for _, s := range bestiarySchools {
		if *school == s.bit {
			return s.name
		}
		if *school&s.bit != 0 {
			parts = append(parts, s.name)
		}
	}
	return strings.Join(parts, "/")
}

var builtinSpellIcons = map[int]string{
	75: "ability_whirlwind", 122: "spell_frost_frostnova", 139: "spell_holy_renew", 143: "spell_fire_flamebolt", 145: "spell_fire_flamebolt",
	172: "spell_shadow_abominationexplosion", 205: "spell_frost_frostbolt02", 284: "ability_rogue_ambush", 339: "spell_nature_stranglevines",
	589: "spell_shadow_shadowwordpain", 591: "spell_holy_holysmite", 594: "spell_shadow_shadowwordpain", 639: "spell_holy_holybolt",
	647: "spell_holy_holybolt", 678: "classicon_paladin", 695: "spell_shadow_shadowbolt", 707: "spell_fire_immolation", 746: "spell_holy_heal",
	980: "spell_shadow_curseofsargeras", 1715: "ability_shockwave", 1757: "spell_shadow_ritualofsacrifice", 2052: "spell_holy_lesserheal",
	2053: "spell_holy_lesserheal", 2136: "spell_fire_fireball", 2764: "ability_throw", 5019: "ability_shootwand", 5178: "spell_nature_abolishmagic",
	6343: "spell_nature_thunderclap", 6546: "ability_gouge", 6760: "ability_rogue_eviscerate", 7268: "spell_nature_starfall",
	8092: "spell_shadow_unholyfrenzy", 8924: "spell_nature_starfall", 13549: "ability_hunter_quickshot", 14281: "ability_impalingbolt",
	20280: "ability_thunderbolt", 20467: "ability_warrior_innerrage", 25740: "ability_thunderbolt", 1261483: "ability_hunter_huntervswild",
	1311647: "spell_holy_retributionaura", 1311650: "spell_holy_retributionaura", 53: "ability_backstab", 3391: "ability_ghoulfrenzy",
	6136: "spell_frost_frostarmor02", 6268: "ability_warstomp", 6660: "ability_marksmanship", 7159: "ability_backstab",
	8014: "spell_holy_harmundeadaura", 10277: "ability_throw", 11918: "spell_nature_corrosivebreath", 12024: "ability_ensnare",
	12544: "spell_frost_frostarmor02", 13322: "spell_frost_frostbolt02", 13563: "inv_egg_02", 460939: "spell_arcane_teleportstormwind",
}

func (ix *bestiaryIndex) spellIconName(id int) string {
	if id == 0 {
		return "ability_meleedamage"
	}
	if v, ok := ix.icons[id]; ok {
		return v
	}
	return builtinSpellIcons[id]
}

// dungeonIcon is forever_dungeon_icon().
func dungeonIcon(icon, size string) string {
	if icon == "" {
		icon = "inv_misc_questionmark"
	}
	return "/assets/images/wow/icons/" + size + "/" + icon + ".jpg"
}

func (ix *bestiaryIndex) spellIcon(id int) string {
	return `<img class="bx-spell-icon" src="` + esc(dungeonIcon(ix.spellIconName(id), "large")) + `" width="20" height="20" alt="" loading="lazy">`
}

func (ix *bestiaryIndex) spellLink(id int, name string) string {
	return `<a class="bx-spell" href="` + esc("/forever/spell/"+strconv.Itoa(id)) + `">` + ix.spellIcon(id) + esc(name) + `</a>`
}

func (ix *bestiaryIndex) abilityLabel(a *bxAbility) string {
	if a.ID > 0 {
		return ix.spellLink(a.ID, a.Name)
	}
	return esc(a.Name)
}

func roundPct(n, d float64) string { return strconv.Itoa(int(phpRound(n/d, 0))) }

// attackCells is bestiary_attack_cells().
func attackCells(casts, hits, crits, misses int, lo, hi *int, total int64, isSpell bool) string {
	attempts := hits + misses
	var b strings.Builder
	b.WriteString(`<td class="r">`)
	if hits > 0 {
		b.WriteString(bestiaryRange(lo, hi))
	} else {
		b.WriteString(`<span class="dg-unk">No hits</span>`)
	}
	b.WriteString(`</td><td class="r">`)
	if hits > 0 {
		b.WriteString(commasFloat(float64(total)/float64(hits), 1))
	}
	b.WriteString(`</td><td class="r hide-sm">` + commas(int64(hits)) + `</td><td class="r hide-sm">`)
	if attempts > 0 {
		b.WriteString(roundPct(100*float64(misses), float64(attempts)) + "%")
	}
	b.WriteString(`</td><td class="r hide-sm">`)
	if hits > 0 {
		b.WriteString(roundPct(100*float64(crits), float64(hits)) + "%")
	}
	b.WriteString(`</td><td class="r hide-sm">`)
	if isSpell {
		b.WriteString(commas(int64(casts)))
	}
	b.WriteString(`</td>`)
	return b.String()
}

func attackTable(label, rows string) string {
	return `<table class="dg-list bx-t"><thead><tr><th scope="col">` + esc(label) + `</th><th class="r">Hit for</th><th class="r">Avg. damage per hit</th>` +
		`<th class="r hide-sm">Hits</th><th class="r hide-sm">Missed</th><th class="r hide-sm">Crit</th><th class="r hide-sm">Casts</th></tr></thead><tbody>` +
		rows + `</tbody></table><p class="hint">"Missed" covers misses, dodges, parries, blocks and resists against players.</p>`
}

func (ix *bestiaryIndex) note() string {
	n := ix.logs.Logs
	return "Measured from " + commas(int64(n)) + " combat log" + map[bool]string{true: "", false: "s"}[n == 1] + " recorded with Advanced Combat Logging. " +
		"Damage includes absorbed damage. Health is the mob's full health at that level."
}

// ---------------------------------------------------------------- mechanics ("What it does")

type mechX struct {
	ability                             string
	starts, interrupted, summons        int
	summon                              string
	gap, debuffSec                      *float64
	debuffs, stack, volleys, volleyHits int
}

func (s *Server) mechanics(ctx context.Context, npcIDs []int) (map[int][]struct {
	spell int
	x     mechX
}, error) {
	rows, err := s.store.DungeonMechanics(ctx, dungeonSource, npcIDs)
	if err != nil {
		return nil, err
	}
	out := map[int][]struct {
		spell int
		x     mechX
	}{}
	for _, r := range rows {
		x := mechX{ability: r.Ability, starts: r.Starts, interrupted: r.Interrupted, summons: r.Summons, debuffs: r.Debuffs, stack: r.Stack,
			volleys: r.Volleys, volleyHits: r.VolleyHits}
		if r.Summon != nil {
			x.summon = *r.Summon
		}
		if r.Gaps > 0 {
			g := float64(r.GapMs) / float64(r.Gaps) / 1000
			x.gap = &g
		}
		if r.DebuffN > 0 {
			d := float64(r.DebuffMs) / float64(r.DebuffN) / 1000
			x.debuffSec = &d
		}
		out[r.NpcID] = append(out[r.NpcID], struct {
			spell int
			x     mechX
		}{r.SpellID, x})
	}
	return out, nil
}

func dungeonDuration(sec float64) string {
	if sec >= 90 {
		return phpNum(phpRound(sec/60, 0)) + " min"
	}
	return strconv.Itoa(int(phpRound(sec, 0))) + " s"
}

func spellNotes(x mechX) ([]string, []string) {
	var tags, notes []string
	if x.debuffs > 0 {
		n := "leaves a debuff"
		if x.stack > 1 {
			n += " that stacks to " + strconv.Itoa(x.stack)
		}
		if x.debuffSec != nil && *x.debuffSec >= 10 {
			n += ", about " + dungeonDuration(*x.debuffSec) + " on the player"
		}
		notes = append(notes, n)
		if x.stack > 1 {
			tags = append(tags, "Stacks")
		}
		if x.debuffSec != nil && *x.debuffSec >= 120 {
			tags = append(tags, "Long debuff")
		}
	}
	if x.volleys >= 2 && float64(x.volleyHits)/float64(x.volleys) >= 1.5 {
		notes = append(notes, "hits "+commasFloat(float64(x.volleyHits)/float64(x.volleys), 1)+" players per cast on average")
		tags = append(tags, "Hits several")
	}
	if x.summons > 0 {
		who := x.summon
		if who == "" {
			who = "a helper"
		}
		notes = append(notes, "summons "+who)
		tags = append(tags, "Summons")
	}
	if x.starts > 0 {
		n := "has a cast time"
		if x.interrupted > 0 {
			n += ", players interrupted " + strconv.Itoa(x.interrupted) + " of " + strconv.Itoa(x.starts)
		}
		notes = append(notes, n)
		if x.interrupted > 0 {
			tags = append(tags, "Interruptible")
		}
	}
	if x.gap != nil && *x.gap >= 2 {
		lead := "used about"
		if len(notes) > 0 {
			lead = "about"
		}
		notes = append(notes, lead+" every "+dungeonDuration(*x.gap)+" while fighting")
	}
	return tags, notes
}

func ucfirst(s string) string {
	if s == "" {
		return s
	}
	return strings.ToUpper(s[:1]) + s[1:]
}

// mobMechanicsItems is forever_mob_mechanics_items().
func (ix *bestiaryIndex) mobMechanicsItems(ids []int, abilities []bxAbility, mech map[int][]struct {
	spell int
	x     mechX
}) string {
	type sp struct {
		id          int
		tags, notes []string
	}
	spells := map[string]sp{}
	var order []string
	for _, id := range ids {
		for _, e := range mech[id] {
			if e.x.ability == "Dazed" {
				continue
			}
			if _, ok := spells[e.x.ability]; ok {
				continue
			}
			tags, notes := spellNotes(e.x)
			if len(notes) > 0 {
				spells[e.x.ability] = sp{e.spell, tags, notes}
				order = append(order, e.x.ability)
			}
		}
	}
	for _, a := range abilities {
		if _, ok := spells[a.Name]; a.ID != 0 && !ok && a.Casts > 0 && a.Name != "Dazed" {
			spells[a.Name] = sp{a.ID, nil, []string{commas(int64(a.Casts)) + " cast" + map[bool]string{true: "", false: "s"}[a.Casts == 1] + " logged"}}
			order = append(order, a.Name)
		}
	}
	var b strings.Builder
	for _, name := range order {
		x := spells[name]
		b.WriteString(`<li><span class="sp">` + ix.spellLink(x.id, name) + `</span>`)
		for _, t := range x.tags {
			b.WriteString(`<span class="dg-mtag">` + esc(t) + `</span>`)
		}
		b.WriteString(`<span class="nt">` + esc(ucfirst(strings.Join(x.notes, "; "))) + `</span></li>`)
	}
	return b.String()
}

const mechanicsHint = `Debuff times are how long a debuff stayed on a player; "players per cast" counts players hit within the same instant. Interrupts are the ones players landed in these logs.`

func (s *Server) mobMechanicsHTML(ctx context.Context, ix *bestiaryIndex, m *bxMob) (string, error) {
	mech, err := s.mechanics(ctx, m.IDs)
	if err != nil {
		return "", err
	}
	rows := ix.mobMechanicsItems(m.IDs, m.Abilities, mech)
	if rows == "" {
		return "", nil
	}
	return `<section class="dg-boss dg-mech"><h3>What it does <small>measured from players' combat logs</small></h3>` +
		`<div class="dg-mech-mob dg-mech-solo"><ul>` + rows + `</ul></div><p class="hint">` + esc(mechanicsHint) + `</p></section>`, nil
}

// ---------------------------------------------------------------- sections

// bestiarySections is bestiary_sections().
func (s *Server) bestiarySections(ctx context.Context, ix *bestiaryIndex, m *bxMob, withLoot bool) (string, error) {
	var lv strings.Builder
	for _, l := range m.Levels {
		armor := ""
		if l.Armor != nil {
			armor = commas(int64(*l.Armor))
		}
		lv.WriteString(`<tr><td>` + strconv.Itoa(l.Lv) + `</td><td class="r">` + bestiaryRange(ip(l.Lo), ip(l.Hi)) + `</td><td class="r">` + armor + `</td><td class="r">` + commas(int64(l.N)) + `</td></tr>`)
	}
	out := `<section class="dg-boss"><h3>Health by level</h3><table class="dg-list bx-t"><thead><tr><th>Level</th><th class="r">Health</th><th class="r">Armor</th><th class="r">Times measured</th></tr></thead><tbody>` +
		lv.String() + `</tbody></table></section>`
	var atk strings.Builder
	for _, a := range m.Abilities {
		atk.WriteString(`<tr><td>`)
		if a.ID > 0 {
			atk.WriteString(ix.spellLink(a.ID, a.Name))
		} else {
			atk.WriteString(esc(a.Name))
		}
		if sc := bestiarySchool(a.School); a.ID != 0 && sc != "" {
			atk.WriteString(` <small class="bx-school">` + esc(sc) + `</small>`)
		}
		atk.WriteString(`</td>` + attackCells(a.Casts, a.Hits, a.Crits, a.Misses, a.Lo, a.Hi, a.Total, a.ID != 0) + `</tr>`)
	}
	out += `<section class="dg-boss"><h3>Attacks</h3>`
	if atk.Len() > 0 {
		out += attackTable("Ability", atk.String())
	} else {
		out += `<p class="hint">No attacks on players logged yet.</p>`
	}
	out += `</section>`
	mech, err := s.mobMechanicsHTML(ctx, ix, m)
	if err != nil {
		return "", err
	}
	out += mech
	if withLoot {
		var ids []int64
		for _, id := range m.IDs {
			if id != 0 {
				ids = append(ids, int64(id))
			}
		}
		obs, err := s.store.DungeonObserved(ctx, dungeonSource, ids)
		if err != nil {
			return "", err
		}
		windows := 0
		items := map[int]int{}
		var order []int
		for _, id := range m.IDs {
			o := obs[int64(id)]
			if o == nil {
				continue
			}
			windows += o.Windows
			for _, it := range o.Order {
				if _, ok := items[it]; !ok {
					order = append(order, it)
				}
				items[it] += o.Items[it]
			}
		}
		if len(order) > 0 {
			sort.SliceStable(order, func(i, j int) bool { return items[order[i]] > items[order[j]] })
			var rows strings.Builder
			for _, it := range order {
				name := dungeonItemName(it)
				if name == "Item "+strconv.Itoa(it) {
					n, err := s.lootItemName(ctx, int64(it))
					if err != nil {
						return "", err
					}
					if n != "" {
						name = n
					}
				}
				one := 1
				rows.WriteString(`<tr><td>` + dungeonItemLink(it, name, &one, "") + `</td><td class="o">` + strconv.Itoa(items[it]) + ` of ` + strconv.Itoa(windows) + ` kills</td></tr>`)
			}
			out += `<section class="dg-boss"><h3>Loot players saw</h3><table class="dg-loot"><tbody>` + rows.String() + `</tbody></table><p class="hint">From players' Journalator loot logs.</p></section>`
		}
	}
	return out, nil
}

// lootItemName is bestiary_loot_item_name().
func (s *Server) lootItemName(ctx context.Context, id int64) (string, error) {
	n, err := s.store.LatestScanName(ctx, professionSource, id)
	if err != nil || n != "" {
		return n, err
	}
	raw, err := s.store.ForeverArmoryItemJSON(ctx, id)
	if err != nil || raw == nil {
		return "", err
	}
	name := jstr(parseJSON(raw), "name")
	if name == "Item "+strconv.FormatInt(id, 10) {
		return "", nil
	}
	return name, nil
}

func (ix *bestiaryIndex) facts(m *bxMob) string {
	seen := `<span class="dg-unk">Unknown</span>`
	if len(m.Places) > 0 {
		seen = esc(strings.Join(m.placeNames(), ", "))
	}
	var ids []string
	for _, id := range m.IDs {
		ids = append(ids, strconv.Itoa(id))
	}
	facts := [][2]string{{"Level", m.levels()}, {"Health", m.health()}, {"Seen in", seen}, {"NPC ID", esc(strings.Join(ids, ", "))},
		{"Deaths logged", commas(int64(m.Deaths))}, {"Combat logs", commas(int64(m.Logs))}}
	var b strings.Builder
	b.WriteString(`<table class="dg-facts"><tbody>`)
	for _, f := range facts {
		b.WriteString(`<tr><th>` + f[0] + `</th><td>` + f[1] + `</td></tr>`)
	}
	return b.String() + `</tbody></table>`
}

// bossSection is bestiary_boss_section(): a journal boss's page also shows what the logs measured.
func (s *Server) bossSection(ctx context.Context, slug string) (string, error) {
	ix, err := s.bestiary(ctx)
	if err != nil {
		return "", err
	}
	m := ix.mobs[slug]
	if m == nil {
		return "", nil
	}
	combat := ""
	if mel := m.melee(); mel != nil {
		combat = `<tr><th>Average melee hit</th><td>` + commasFloat(float64(mel.Total)/float64(mel.Hits), 1) + ` (` + commas(int64(mel.Hits)) + ` hits)</td></tr>`
	}
	if h := m.hardest(); h != nil {
		combat += `<tr><th>Hardest observed hit</th><td>` + commas(int64(*h.Hi)) + ` · ` + ix.abilityLabel(h) + ` (` + commas(int64(h.Hits)) + ` hits)</td></tr>`
	}
	secs, err := s.bestiarySections(ctx, ix, m, false)
	if err != nil {
		return "", err
	}
	return `<section class="dg-boss"><h3>Measured in combat logs</h3><table class="dg-facts"><tbody>` +
		`<tr><th>Level</th><td>` + m.levels() + `</td></tr><tr><th>Health</th><td>` + m.health() + `</td></tr>` + combat + `</tbody></table></section>` +
		secs + `<p class="hint">` + esc(ix.note()) + `</p>`, nil
}

// ---------------------------------------------------------------- pages

func (s *Server) bestiaryIndexBody(ctx context.Context, ix *bestiaryIndex, jr *journalIndex) string {
	if len(ix.order) == 0 {
		return `<div class="panel census"><div class="ptitle">Bestiary of WoW: Forever</div><p class="hint">No combat logs have been imported yet.</p></div>`
	}
	var rows strings.Builder
	zones := map[string]bool{}
	for _, slug := range ix.order {
		m := ix.mobs[slug]
		mel, hard, spells := m.melee(), m.hardest(), m.spells()
		hit := "-1"
		if hard != nil {
			hit = strconv.Itoa(*hard.Hi)
		}
		var spellNames, spellLinks []string
		for _, a := range spells {
			spellNames = append(spellNames, a.Name)
			spellLinks = append(spellLinks, ix.spellLink(a.ID, a.Name))
		}
		pn := m.placeNames()
		for _, p := range pn {
			zones[p] = true
		}
		zj := jsData(nonNilStrings(pn))
		rows.WriteString(`<tr data-hit="` + hit + `" data-zones="` + esc(zj) + `" data-q="` +
			esc(strings.ToLower(m.Name+" "+strings.Join(pn, " ")+" "+strings.Join(spellNames, " "))) + `">` +
			`<td class="nm"><a href="` + esc(npcPath(slug)) + `">` + esc(m.Name) + `</a>`)
		if _, ok := jr.npcs[slug]; ok {
			rows.WriteString(` <span class="dg-rare">BOSS</span>`)
		}
		rows.WriteString(`</td><td>` + m.levels() + `</td><td class="r">` + m.health() + `</td><td class="r">`)
		if mel != nil {
			rows.WriteString(bestiaryRange(mel.Lo, mel.Hi))
		}
		rows.WriteString(`</td><td class="r">`)
		if hard != nil {
			rows.WriteString(commas(int64(*hard.Hi)) + ` <small>(` + commas(int64(hard.Hits)) + ` hits)</small>`)
		}
		rows.WriteString(`</td><td class="hide-sm">` + strings.Join(spellLinks, ", ") + `</td><td class="hide-sm">` + esc(m.firstPlace()) + `</td></tr>`)
	}
	n := ix.logs.Logs
	return `<div class="panel census"><div class="ptitle">Bestiary of WoW: Forever</div>` +
		`<p class="hint" style="margin-top:0">Every mob's level, health and how hard it hits, measured from players' combat logs rather than copied from an old database. ` +
		`Forever changed a lot of numbers; these are the ones the game uses now.</p>` +
		`<div class="bx-stats"><span><b>` + commas(int64(len(ix.order))) + `</b>mobs measured</span><span><b>` + commas(int64(len(zones))) + `</b>zones</span>` +
		`<span><b>` + commas(int64(n)) + `</b>combat log` + map[bool]string{true: "", false: "s"}[n == 1] + `</span></div>` +
		`<div class="bx-tools"><label for="bx-q"><b>Find</b></label><input id="bx-q" type="search" placeholder="Mob, zone or spell"><span id="bx-zone"></span></div>` +
		`<table class="dg-list bx-list bx-t"><thead><tr><th>Mob</th><th>Level</th><th class="r">Health</th><th class="r">Melee hit</th>` +
		`<th class="r" aria-sort="none"><button type="button" class="bx-sort">Hardest observed hit</button></th><th class="hide-sm">Spells</th><th class="hide-sm">Seen in</th></tr></thead><tbody>` +
		rows.String() + `</tbody></table><p class="dg-credit">` + esc(ix.note()) + `</p></div>` +
		`<script>(()=>{const button=document.querySelector(".bx-sort"),header=button.parentElement,body=button.closest("table").tBodies[0];` +
		`button.addEventListener("click",()=>{const asc=header.getAttribute("aria-sort")==="descending";header.setAttribute("aria-sort",asc?"ascending":"descending");` +
		`Array.from(body.rows).sort((a,b)=>a.dataset.hit<0?Number(b.dataset.hit>=0):b.dataset.hit<0?-1:(asc?1:-1)*(a.dataset.hit-b.dataset.hit)).forEach(row=>body.append(row));});` +
		`const zone=new URLSearchParams(location.search).get("zone"),input=document.getElementById("bx-q");` +
		`const search=()=>{const term=input.value.toLowerCase();for(const row of body.rows)row.hidden=!row.dataset.q.includes(term)||(zone!==null&&!JSON.parse(row.dataset.zones).includes(zone));};` +
		`input.addEventListener("input",search);if(zone){const label=document.getElementById("bx-zone"),clear=document.createElement("a");clear.href=location.pathname;clear.textContent="All zones";label.append(zone," · ",clear);search();}` +
		`})();</script>`
}

func nonNilStrings(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}

func (m *bxMob) subtitle() string {
	var parts []string
	if len(m.Levels) > 0 {
		parts = append(parts, "Level "+m.levels())
	}
	if p := m.firstPlace(); p != "" {
		parts = append(parts, p)
	}
	return strings.Join(parts, " · ")
}

func (s *Server) bestiaryMobBody(ctx context.Context, ix *bestiaryIndex, m *bxMob) (string, error) {
	secs, err := s.bestiarySections(ctx, ix, m, true)
	if err != nil {
		return "", err
	}
	return `<div class="panel census dg-npc">` +
		`<div class="dg-npc-grid"><div>` + secs + `</div><aside>` +
		`<section class="dg-boss"><h3>Details</h3>` + ix.facts(m) + `</section></aside></div>` +
		`<nav class="dg-npc-nav"><span></span><a href="` + esc(npcPath("")) + `">All mobs in the bestiary</a><span></span></nav>` +
		`<p class="dg-credit">` + esc(ix.note()) + `</p></div>`, nil
}

// zoneLinks is bestiary_zone_links(): the geography page's "Combat observations by zone".
func (s *Server) zoneLinks(ctx context.Context) (string, error) {
	zones, err := s.store.ZoneMobCounts(ctx, dungeonSource)
	if err != nil {
		return "", err
	}
	var out []string
	for _, z := range zones {
		out = append(out, `<a href="`+esc(npcPath("")+"?zone="+url.PathEscape(z.Name))+`">`+esc(z.Name)+` (`+commas(int64(z.Mobs))+`)</a>`)
	}
	return strings.Join(out, " · "), nil
}

// ---------------------------------------------------------------- spell pages

var guideSpellNames = map[int64]string{355: "Taunt", 586: "Fade", 592: "Power Word: Shield", 1160: "Demoralizing Shout",
	1244: "Power Word: Fortitude", 2054: "Heal", 2565: "Shield Block", 7386: "Sunder Armor", 1277370: "Divine Grace"}

type spellPage struct{ Name, Desc, Body string }

func (s *Server) spellBody(ctx context.Context, id int64) (*spellPage, error) {
	ix, err := s.bestiary(ctx)
	if err != nil {
		return nil, err
	}
	jr, err := s.journal(ctx)
	if err != nil {
		return nil, err
	}
	players, err := s.store.SpellPlayerRows(ctx, dungeonSource, id)
	if err != nil {
		return nil, err
	}
	rows, err := s.store.SpellNpcRows(ctx, dungeonSource, id)
	if err != nil {
		return nil, err
	}
	guide, hasGuide := guideSpellNames[id]
	if len(rows) == 0 && len(players) == 0 && !hasGuide {
		return nil, store.ErrNotFound
	}
	var summary *store.SpellNpcRow
	if len(rows) > 0 {
		summary, rows = &rows[0], rows[1:]
	}
	name := guide
	switch {
	case summary != nil && summary.Ability != nil:
		name = *summary.Ability
	case len(players) > 0:
		name = players[0].Name
	}
	var school string
	if summary != nil {
		school = bestiarySchool(summary.School)
	}
	cells := func(r *store.SpellNpcRow) string {
		return attackCells(r.Casts, r.Hits, r.Crits, r.Misses, r.Lo, r.Hi, r.Total, true)
	}
	var casters strings.Builder
	for i := range rows {
		r := &rows[i]
		npc := ""
		if r.Name != nil {
			npc = *r.Name
		} else if r.NpcID != nil {
			npc = "NPC " + strconv.Itoa(*r.NpcID)
		}
		slug := npcSlug(npc)
		_, isBoss := jr.npcs[slug]
		label := esc(npc)
		if r.Name != nil && slug != "" && (r.Measured || isBoss) {
			label = `<a href="` + esc(npcPath(slug)) + `">` + esc(npc) + `</a>`
		}
		places := ""
		if r.Places != nil {
			places = `<br><small class="dg-meta">NPC seen in ` + esc(*r.Places) + `</small>`
		}
		casters.WriteString(`<tr><td>` + label + places + `</td>` + cells(r) + `</tr>`)
	}
	var b strings.Builder
	b.WriteString(`<div class="panel census dg-npc"><div class="ptitle bx-spell-title">` + ix.spellIcon(int(id)) + esc(name) + `</div>` +
		`<p class="dg-meta">Spell ID ` + strconv.FormatInt(id, 10))
	if school != "" {
		b.WriteString(` · ` + esc(school))
	}
	b.WriteString(`</p>`)
	switch {
	case summary != nil && summary.Hits > 0:
		lo, hi := 0, 0
		if summary.Lo != nil {
			lo = *summary.Lo
		}
		if summary.Hi != nil {
			hi = *summary.Hi
		}
		b.WriteString(spellRangeFeature("Cast by NPCs", lo, hi, float64(summary.Total), summary.Hits, summary.Crits, summary.Logs,
			[][2]string{{"Casts", commas(int64(summary.Casts))},
				{"Missed or avoided", phpNum(phpRound(100*float64(summary.Misses)/float64(max(1, summary.Hits+summary.Misses)), 1)) + "%"}}, "damage"))
	case len(players) > 0:
		best := players[0]
		for _, p := range players {
			if (!p.Periodic && best.Periodic) || (!p.Periodic == !best.Periodic && p.Events > best.Events) {
				best = p
			}
		}
		class := best.ClassFile
		if m, ok := classMeta[best.ClassFile]; ok {
			class = m[0]
		}
		lab := class + " · " + best.Mode
		if best.Periodic {
			lab += " · per tick"
		}
		what := "damage"
		if best.Mode == "Healing" {
			what = "healing"
		}
		b.WriteString(spellRangeFeature(lab, int(best.Low), int(best.High), float64(best.Amount), int(best.Events), int(best.Crits), best.Logs, nil, what))
	case summary != nil:
		b.WriteString(`<div class="bx-stats"><span><b>` + commas(int64(summary.Casts)) + `</b>Casts</span>` +
			`<span><b>` + commas(int64(summary.Misses)) + `</b>Missed or avoided</span>` +
			`<span><b>` + commas(int64(summary.Logs)) + `</b>Combat logs</span></div>`)
	}
	if summary != nil {
		b.WriteString(`<section class="dg-boss"><h3>Observed damage by NPC</h3>` +
			attackTable("NPC", `<tr><td><b>All NPCs</b></td>`+cells(summary)+`</tr>`+casters.String()) + `</section>` +
			`<p class="dg-credit">Casts and damage come from NPC observations in WoW: Forever combat logs. Damage includes absorbed damage.</p>`)
	}
	if len(players) > 0 {
		b.WriteString(playerSpellObservations(players))
	}
	if summary == nil && len(players) == 0 {
		b.WriteString(`<p class="dg-meta">No combat observations are published for this spell yet.</p>`)
	}
	b.WriteString(`</div>`)
	desc := name + " in WoW: Forever."
	if summary != nil || len(players) > 0 {
		desc = "Combat-log observations for " + name + " in WoW: Forever."
	}
	return &spellPage{Name: name, Desc: desc, Body: b.String()}, nil
}

func playerSpellObservations(rows []store.ClassSpellRow) string {
	var b strings.Builder
	for _, r := range rows {
		label := r.ClassFile
		if m, ok := classMeta[r.ClassFile]; ok {
			label = m[0]
		}
		link := `<a href="` + esc("/forever/"+classSlug(r.ClassFile)+"/#combat") + `">` + esc(label) + `</a>`
		event := "Hit"
		if r.Periodic {
			event = "Tick"
		} else if r.Mode == "Healing" {
			event = "Heal"
		}
		oh := ""
		if r.Mode == "Healing" {
			oh = commas(r.Overheal)
		}
		b.WriteString(`<tr><td>` + link + `</td><td>` + esc(r.Mode) + `</td><td>` + event + `</td>` +
			`<td class="r">` + commasFloat(float64(r.Amount)/float64(r.Events), 1) + `</td>` +
			`<td class="r">` + bestiaryRange(ip(int(r.Low)), ip(int(r.High))) + `</td>` +
			`<td class="r">` + commas(r.Events) + `</td>` +
			`<td class="r">` + phpNum(phpRound(100*float64(r.Crits)/float64(r.Events), 1)) + `%</td>` +
			`<td class="r">` + commas(int64(r.Logs)) + `</td>` +
			`<td class="r">` + oh + `</td></tr>`)
	}
	return `<section class="dg-boss"><h3>Player combat observations</h3><div style="overflow-x:auto">` +
		`<table class="dg-list bx-t"><thead><tr><th>Class</th><th>Combat type</th><th>Event</th><th class="r">Avg. per event</th>` +
		`<th class="r">Range</th><th class="r">Events</th><th class="r">Crit</th><th class="r">Combat logs</th><th class="r">Overheal</th>` +
		`</tr></thead><tbody>` + b.String() + `</tbody></table></div>` +
		`<p class="hint">Player figures cover landed damage and healing. Class is inferred from class-specific casts.</p></section>`
}

// spellRangeFeature is forever_spell_range_feature().
func spellRangeFeature(label string, low, high int, amount float64, events, crits, logs int, extra [][2]string, what string) string {
	avg := amount / float64(events)
	pos := 50.0
	if low < high {
		pos = 100 * (avg - float64(low)) / float64(high-low)
	}
	rng := fmt.Sprintf("Minimum %d, average %.1f, maximum %d %s per landed hit", low, avg, high, what)
	crit := commasFloat(100*float64(crits)/float64(events), 1) + "%"
	var cells strings.Builder
	for _, kv := range extra {
		cells.WriteString(`<div><dt>` + esc(kv[0]) + `</dt><dd>` + kv[1] + `</dd></div>`)
	}
	per := "Avg. damage per hit"
	if what == "healing" {
		per = "Avg. heal"
	}
	p := strconv.FormatFloat(phpRound(pos, 2), 'f', 2, 64)
	return `<section class="bx-auto-shot bx-auto-summary" aria-labelledby="bx-auto-range"><h2 id="bx-auto-range">Observed ` + what + ` range</h2>` +
		`<p class="dg-meta">` + esc(label) + `</p>` +
		`<div class="bx-auto-scale" role="img" aria-label="` + esc(rng) + `"><div class="bx-auto-rail">` +
		`<span class="bx-auto-marker" style="left:` + p + `%"></span>` +
		`<span class="bx-auto-average" style="--average:` + p + `%"><strong>` +
		commasFloat(avg, 1) + `</strong>` + per + `</span></div>` +
		`<div class="bx-auto-ends"><span>` + commas(int64(low)) + `</span><span>` + commas(int64(high)) + `</span></div></div>` +
		`<dl class="bx-auto-sample">` + cells.String() + `<div><dt>Landed hits</dt><dd>` + commas(int64(events)) + `</dd></div>` +
		`<div><dt>Crit rate</dt><dd>` + crit + `</dd></div>` +
		`<div><dt>Combat logs</dt><dd>` + commas(int64(logs)) + `</dd></div></dl></section>`
}

// ---------------------------------------------------------------- class combat (Forever class pages)

// classCombat is forever_class_combat().
func (s *Server) classCombat(ctx context.Context, ix *bestiaryIndex, classFile, path, mode string, level int) (string, error) {
	if mode != "PvE" && mode != "PvP" && mode != "Healing" {
		mode = "PvE"
	}
	if level < 1 || level > 100 {
		level = 0
	}
	avail, err := s.store.ClassCombatLevels(ctx, dungeonSource, classFile)
	if err != nil || len(avail) == 0 {
		return "", err
	}
	rows, logs, err := s.store.ClassCombatRows(ctx, dungeonSource, classFile, mode, level)
	if err != nil {
		return "", err
	}
	var f strings.Builder
	f.WriteString(`<form action="` + esc(path) + `#combat" method="get" class="cx-tools"><label>Combat type <select name="combat" onchange="this.form.submit()">`)
	for _, o := range []string{"PvE", "PvP", "Healing"} {
		f.WriteString(`<option` + map[bool]string{true: " selected", false: ""}[o == mode] + `>` + o + `</option>`)
	}
	f.WriteString(`</select></label>`)
	var levels []int
	for _, l := range avail {
		if l != 0 {
			levels = append(levels, l)
		}
	}
	if len(levels) > 0 {
		f.WriteString(`<label>Level <select name="combat_level" onchange="this.form.submit()"><option value="0">All levels</option>`)
		for _, l := range levels {
			f.WriteString(`<option` + map[bool]string{true: " selected", false: ""}[l == level] + `>` + strconv.Itoa(l) + `</option>`)
		}
		f.WriteString(`</select></label>`)
	}
	f.WriteString(`<noscript><button type="submit">Apply</button></noscript></form>`)
	healing := mode == "Healing"
	var total int64
	for _, r := range rows {
		total += r.Amount
	}
	what := "damage"
	if healing {
		what = "healing"
	}
	var st strings.Builder
	for _, r := range rows {
		share := 0.0
		if total > 0 {
			share = 100 * float64(r.Amount) / float64(total)
		}
		name := `<span class="bx-spell"><img class="bx-spell-icon" src="` + esc(dungeonIcon("ability_meleedamage", "large")) + `" width="20" height="20" alt="" loading="lazy">` + esc(r.Name) + `</span>`
		if r.SpellID != 0 {
			name = ix.spellLink(r.SpellID, r.Name)
		}
		tag := ""
		if r.Periodic {
			tag = ` <span class="cx-tag">over time</span>`
		}
		st.WriteString(`<tr><td class="cx-name">` + name + tag + `</td>` +
			`<td class="r">` + commasFloat(float64(r.Amount)/float64(r.Events), 1) + `</td>` +
			`<td class="r cx-dim">` + bestiaryRange(ip(int(r.Low)), ip(int(r.High))) + `</td>` +
			`<td class="r">` + commas(r.Events) + `</td>` +
			`<td class="r">` + phpNum(phpRound(100*float64(r.Crits)/float64(r.Events), 1)) + `%</td>` +
			`<td class="r">` + commas(r.Amount) + `</td>`)
		if healing {
			st.WriteString(`<td class="r cx-dim">` + commas(r.Overheal) + `</td>`)
		}
		st.WriteString(`<td class="cx-share"><span class="cx-bar"><i style="width:` + strconv.FormatFloat(phpRound(math.Max(share, .5), 1), 'f', 1, 64) + `%"></i></span>` +
			phpNum(phpRound(share, 1)) + `%</td></tr>`)
	}
	summary := `<p class="cx-sum">No ` + what + ` recorded for these filters.</p>`
	if total > 0 {
		summary = `<p class="cx-sum"><b>` + commas(total) + `</b> ` + what + ` recorded in <b>` + commas(int64(logs)) + `</b> combat log` + map[bool]string{true: "", false: "s"}[logs == 1] +
			`. <b>` + esc(rows[0].Name) + `</b> accounts for ` + phpNum(phpRound(100*float64(rows[0].Amount)/float64(total), 1)) + `% of it.</p>`
	}
	table := ""
	if st.Len() > 0 {
		h1, h2, h3 := "Hits", "Damage", ""
		if healing {
			h1, h2, h3 = "Heals", "Effective healing", `<th class="r">Overheal</th>`
		}
		table = `<div class="cx-wrap"><table class="dg-list rtable cx-t"><thead><tr><th>Ability</th>` +
			`<th class="r" title="Average per landed hit, heal or tick">Average</th><th class="r">Range</th>` +
			`<th class="r">` + h1 + `</th><th class="r">Crit</th>` +
			`<th class="r">` + h2 + `</th>` + h3 +
			`<th>Share</th></tr></thead><tbody>` + st.String() + `</tbody></table></div>`
	}
	return `<style>` + foreverStyle("forever_class_combat_style") + `</style><div class="cx"><div class="cx-head">` + summary + f.String() + `</div>` + table +
		`<p class="cx-note">Counts landed events only; periodic ticks are listed separately. Class is inferred from class-specific casts.</p></div>`, nil
}
