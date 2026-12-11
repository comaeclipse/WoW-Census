package web

import (
	"context"
	"embed"
	"fmt"
	"html/template"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"wowcensus.io/go-site/internal/store"
)

// Forever dungeon pages (/forever/dungeons/, /forever/dungeon/<slug>/<guide>), journal boss pages, bestiary
// mob pages (/forever/npc/) and spell pages (/forever/spell/<id>), ported from Dungeons.php, Bestiary.php and the
// 2008 skin's framed_page().

//go:embed data/forever/*.txt
var foreverFS embed.FS

func foreverStyle(name string) string {
	b, err := foreverFS.ReadFile("data/forever/" + name + ".txt")
	if err != nil {
		panic(err)
	}
	return string(b)
}

var guideLabels = []struct{ key, label string }{{"route", "Route & loot guide"}, {"healing", "Healing guide"}, {"tank", "Tank guide"}, {"dps", "DPS guide"}}

func guidePath(slug, t string) string { return "/forever/dungeon/" + slug + "/" + t }

func foreverItemPath(id int) string { return "/forever/item/" + strconv.Itoa(id) }

func qClass(q *int) string {
	if q == nil || *q < 0 || *q > 5 {
		return "q1"
	}
	return "q" + strconv.Itoa(*q)
}

func dungeonItemName(id int) string {
	if n := itemNameCache(editionBranch["forever"])[int64(id)]; n != "" {
		return n
	}
	if n := itemNameCache("classic")[int64(id)]; n != "" {
		return n
	}
	return "Item " + strconv.Itoa(id)
}

func dungeonItemIcon(id int, size string) string {
	return dungeonIcon(iconLookup(id, "forever", "classic"), size)
}

func dungeonItemLink(id int, name string, quality *int, href string) string {
	if href == "" {
		href = foreverItemPath(id)
	}
	return `<a class="dg-it ` + qClass(quality) + `" href="` + esc(href) + `"><img src="` + esc(dungeonItemIcon(id, "small")) + `" alt="" loading="lazy">` + esc(name) + `</a>`
}

func plural(n int, one string) string {
	if n == 1 {
		return one
	}
	return one + "s"
}

func (jr *journalIndex) credit() string {
	j := jr.j
	v := ""
	if j.Version != nil && *j.Version != "" {
		v = " (version " + esc(*j.Version) + ")"
	}
	return `Bosses, levels, quests and loot lists come from the <b>` + esc(j.Addon) + `</b> add-on by ` + esc(j.Author) + v +
		`. Kill counts and run logs come from players' uploaded journals; observed drops also come from players' Journalator logs.`
}

const seenNote = `Counts on the right are drops players saw: "of N runs" from Dungeon Journal run logs, "of N kills" from Journalator loot logs.`

func bossPortrait(b *store.DungeonBoss) string {
	if b.Portrait != nil && *b.Portrait != "" {
		return "/wow2008/" + *b.Portrait
	}
	return ""
}

func dungeonArt(d *store.Dungeon, kind string) string {
	g := d.Guide
	if g == nil {
		return ""
	}
	f := sv(g.Card)
	if kind == "detail" && sv(g.Detail) != "" {
		f = sv(g.Detail)
	}
	if f == "" {
		return ""
	}
	return "/wow2008/" + f
}

func dungeonBannerArt(jr *journalIndex, slug string) string {
	switch {
	case slug == "":
		return "dungeons"
	case slug == "ragefire-chasm":
		return "ragefire-chasm"
	case slug == "uldaman" || slug == "excavation-site-wetlands":
		return "uldaman"
	case strings.HasPrefix(slug, "dire-maul"):
		return "dire-maul"
	case slug == "the-deadmines":
		return "deadmines"
	case slug == "blackrock-depths":
		return "blackrock-depths"
	case slug == "stratholme-living":
		return "stratholme-living"
	}
	if d := jr.bySlug[slug]; d != nil {
		if a := dungeonArt(d, "detail"); a != "" {
			return a
		}
	}
	return "none"
}

func dungeonMeta(d *store.Dungeon) string {
	var p []string
	if d.Level != "" {
		p = append(p, "Level "+d.Level)
	}
	if d.Location != "" {
		p = append(p, d.Location)
	}
	p = append(p, strconv.Itoa(len(d.Bosses))+" bosses")
	return strings.Join(p, " · ")
}

func lootCount(d *store.Dungeon) int {
	n := len(d.Trash)
	for _, b := range d.Bosses {
		n += len(b.Loot)
	}
	return n
}

func (jr *journalIndex) picker(slug string) string {
	var b strings.Builder
	b.WriteString(`<nav class="dg-pick" aria-label="Dungeons"><label for="dg-jump">Dungeon</label><select id="dg-jump" onchange="if(this.value)location.href=this.value">`)
	for _, d := range jr.j.Dungeons {
		sel := ""
		if d.Slug == slug {
			sel = " selected"
		}
		b.WriteString(`<option value="` + esc(dungeonPath(d.Slug)) + `"` + sel + `>` + esc(d.Name) + `</option>`)
	}
	return b.String() + `</select><a href="` + esc(dungeonPath("")) + `">All dungeons</a></nav>`
}

// ---------------------------------------------------------------- run logs

type runProfile struct {
	runs, completed int
	clear, trash    *float64
	deaths, release float64
	bosses          []struct {
		name string
		at   float64
		runs int
	}
}

func median(v []float64) *float64 {
	if len(v) == 0 {
		return nil
	}
	sort.Float64s(v)
	n := len(v)
	m := v[n/2]
	if n%2 == 0 {
		m = (v[n/2-1] + v[n/2]) / 2
	}
	return &m
}

func (s *Server) runProfile(ctx context.Context, dungeon string) (*runProfile, error) {
	runs, kills, err := s.store.DungeonRunRows(ctx, dungeonSource, dungeon)
	if err != nil || len(runs) == 0 {
		return nil, err
	}
	start := map[string]int64{}
	for _, r := range runs {
		start[r.RunKey] = r.StartedAt
	}
	at := map[string][]float64{}
	var order []string
	for _, k := range kills {
		if _, ok := at[k.Boss]; !ok {
			order = append(order, k.Boss)
		}
		at[k.Boss] = append(at[k.Boss], float64(k.T-start[k.RunKey]))
	}
	p := &runProfile{runs: len(runs)}
	for _, b := range order {
		p.bosses = append(p.bosses, struct {
			name string
			at   float64
			runs int
		}{b, *median(append([]float64(nil), at[b]...)), len(at[b])})
	}
	sort.SliceStable(p.bosses, func(i, j int) bool { return p.bosses[i].at < p.bosses[j].at })
	var clear, trash []float64
	var deaths, rel int
	for _, r := range runs {
		if r.Completed && r.FinalKill != nil {
			p.completed++
			clear = append(clear, float64(*r.FinalKill-r.StartedAt))
		}
		deaths += r.Deaths
		rel += r.Releases
		trash = append(trash, float64(r.Trash))
	}
	p.clear, p.trash = median(clear), median(trash)
	p.deaths, p.release = float64(deaths)/float64(len(runs)), float64(rel)/float64(len(runs))
	return p, nil
}

func dungeonMinutes(sec float64) string {
	m := int(phpRound(sec/60, 0))
	if m >= 60 {
		return strconv.Itoa(m/60) + " h " + strconv.Itoa(m%60) + " min"
	}
	return strconv.Itoa(m) + " min"
}

func factsHTML(f [][2]string) string {
	var b strings.Builder
	b.WriteString(`<div class="dg-facts2">`)
	for _, x := range f {
		b.WriteString(`<div><b>` + esc(x[0]) + `</b><span>` + esc(x[1]) + `</span></div>`)
	}
	return b.String() + `</div>`
}

func runProfileHTML(p *runProfile) string {
	if p == nil {
		return ""
	}
	n := p.runs
	clear := "-"
	if p.clear != nil {
		clear = dungeonMinutes(*p.clear)
	}
	cl := "Typical clear"
	if p.completed > 0 {
		cl += " (" + strconv.Itoa(p.completed) + " finished)"
	}
	trash := "-"
	if p.trash != nil {
		trash = commas(int64(phpRound(*p.trash, 0)))
	}
	facts := factsHTML([][2]string{{clear, cl}, {commasFloat(p.deaths, 1), "Deaths per player per run"},
		{commasFloat(p.release, 1), "Corpse runs per player per run"}, {trash, "Trash kills per run"}})
	type leg struct {
		boss    string
		at, leg float64
		runs    int
	}
	var legs []leg
	prev, longest := 0.0, 0.0
	for _, b := range p.bosses {
		l := leg{b.name, b.at, max(0, b.at-prev), b.runs}
		legs = append(legs, l)
		prev = b.at
		longest = max(longest, l.leg)
	}
	var rows strings.Builder
	for _, l := range legs {
		cls := ""
		if len(legs) > 1 && l.leg == longest && longest > 0 {
			cls = ` class="slow"`
		}
		w := 2
		if longest > 0 {
			w = max(2, int(phpRound(100*l.leg/longest, 0)))
		}
		extra := ""
		if l.runs < n {
			extra = " · " + strconv.Itoa(l.runs) + " of " + strconv.Itoa(n) + " runs"
		}
		rows.WriteString(`<li` + cls + `><span class="n">` + esc(l.boss) + `</span><span class="bar"><i style="width:` + strconv.Itoa(w) +
			`%"></i></span><span class="t">+` + esc(dungeonMinutes(l.leg)) + `<small> · at ` + esc(dungeonMinutes(l.at)) + extra + `</small></span></li>`)
	}
	few := ""
	if n < 3 {
		few = " · too few to call a trend yet"
	}
	out := `<section class="dg-boss dg-runs"><h3>How runs go <small>from ` + commas(int64(n)) + ` ` + plural(n, "run") +
		` players logged with the Dungeon Journal add-on` + few + `</small></h3>` + facts
	if rows.Len() > 0 {
		out += `<p class="hint" style="margin:0 0 4px">Time from the first pull to each boss (median); the longest bar is the slowest stretch.</p><ol class="dg-split">` + rows.String() + `</ol>`
	}
	return out + `</section>`
}

// ---------------------------------------------------------------- loot

type seenItem struct {
	id, quality int
	name, seen  string
	rate        float64
	drops       int
}

func seenText(id int, obs *store.LootObserved, runs *store.BossRuns, shortKills bool) (string, *float64, int) {
	var text []string
	var rate *float64
	drops := 0
	if runs != nil {
		if x, ok := runs.Items[id]; ok {
			drops = x.Drops
			text = append(text, strconv.Itoa(drops)+" of "+strconv.Itoa(runs.Kills)+" "+plural(runs.Kills, "run"))
			r := float64(drops) / float64(max(1, runs.Kills))
			rate = &r
		}
	}
	if obs != nil {
		if n, ok := obs.Items[id]; ok {
			k := "kills"
			if !shortKills {
				k = plural(obs.Windows, "kill")
			}
			text = append(text, strconv.Itoa(n)+" of "+strconv.Itoa(obs.Windows)+" "+k)
			if rate == nil {
				r := float64(n) / float64(max(1, obs.Windows))
				rate = &r
			}
			drops = max(drops, n)
		}
	}
	return strings.Join(text, " · "), rate, drops
}

type extraItem struct {
	id      int
	name    string
	quality *int
}

func extras(listed map[int]bool, obs *store.LootObserved, runs *store.BossRuns) []extraItem {
	var out []extraItem
	seen := map[int]bool{}
	if runs != nil {
		for _, id := range runs.Order {
			if !listed[id] {
				x := runs.Items[id]
				out = append(out, extraItem{id, sv(x.Name), x.Quality})
				seen[id] = true
			}
		}
	}
	if obs != nil {
		for _, id := range obs.Order {
			if !listed[id] && !seen[id] {
				out = append(out, extraItem{id, "", nil})
				seen[id] = true
			}
		}
	}
	for i := range out {
		if out[i].name == "" {
			out[i].name = dungeonItemName(out[i].id)
		}
		if out[i].quality == nil {
			one := 1
			out[i].quality = &one
		}
	}
	return out
}

// lootRows is forever_dungeon_loot_rows() (the boss page's list).
func lootRows(b *store.DungeonBoss, obs *store.LootObserved, runs *store.BossRuns) string {
	var rows strings.Builder
	listed := map[int]bool{}
	for _, it := range b.Loot {
		listed[it.ID] = true
		t, _, _ := seenText(it.ID, obs, runs, true)
		rows.WriteString(`<tr><td>` + dungeonItemLink(it.ID, it.Name, it.Quality, "") + `</td><td class="s">` + esc(sv(it.Slot)) + `</td><td class="o">` + esc(t) + `</td></tr>`)
	}
	for _, x := range extras(listed, obs, runs) {
		t, _, _ := seenText(x.id, obs, runs, true)
		rows.WriteString(`<tr class="dg-extra"><td>` + dungeonItemLink(x.id, x.name, x.quality, "") + `</td><td class="s">Not in the journal's list</td><td class="o">` + esc(t) + `</td></tr>`)
	}
	return rows.String()
}

var reRecipeSlot = regexp.MustCompile(`^Recipe,\s*(.+)$`)

// bossLoot is forever_dungeon_boss_loot().
func bossLoot(b *store.DungeonBoss, obs *store.LootObserved, runs *store.BossRuns) (string, string, []seenItem) {
	var found []seenItem
	row := func(id int, name string, quality *int, slot string, extra bool) string {
		text, rate, drops := seenText(id, obs, runs, false)
		q := 1
		if quality != nil {
			q = *quality
		}
		if rate != nil {
			found = append(found, seenItem{id: id, name: name, quality: q, rate: *rate, drops: drops, seen: text})
		}
		cls := ""
		if extra {
			cls = ` class="dg-extra"`
		}
		o := `<span class="dg-none">not seen yet</span>`
		if rate != nil {
			o = esc(text) + `<span class="dg-bar"><i style="width:` + strconv.Itoa(max(3, int(phpRound(100*min(1, *rate), 0)))) + `%"></i></span>`
		}
		return `<tr` + cls + `><td><a class="dg-big ` + qClass(quality) + `" href="` + esc(foreverItemPath(id)) + `"><img src="` +
			esc(dungeonItemIcon(id, "large")) + `" alt="" loading="lazy"><span><b>` + esc(name) + `</b><small>` + esc(slot) + `</small></span></a></td>` +
			`<td class="o">` + o + `</td></tr>`
	}
	var rows strings.Builder
	recipes := map[string][]store.DungeonItem{}
	listed := map[int]bool{}
	for _, it := range b.Loot {
		listed[it.ID] = true
		if m := reRecipeSlot.FindStringSubmatch(sv(it.Slot)); m != nil {
			recipes[m[1]] = append(recipes[m[1]], it)
			continue
		}
		rows.WriteString(row(it.ID, it.Name, it.Quality, sv(it.Slot), false))
	}
	for _, x := range extras(listed, obs, runs) {
		rows.WriteString(row(x.id, x.name, x.quality, "Also seen here · not in the journal's list", true))
	}
	fold := ""
	if len(recipes) > 0 {
		profs := make([]string, 0, len(recipes))
		n := 0
		for p, l := range recipes {
			profs = append(profs, p)
			n += len(l)
		}
		sort.Strings(profs)
		var lists, chips strings.Builder
		for _, p := range profs {
			lists.WriteString(`<div class="dg-prof">` + esc(p) + `</div><ul>`)
			for _, it := range recipes[p] {
				t, _, _ := seenText(it.ID, obs, runs, false)
				lists.WriteString(`<li>` + dungeonItemLink(it.ID, it.Name, it.Quality, ""))
				if t != "" {
					lists.WriteString(` <small>` + esc(t) + `</small>`)
				}
				lists.WriteString(`</li>`)
			}
			lists.WriteString(`</ul>`)
			chips.WriteString(`<span class="dg-pchip">` + esc(p) + ` ` + strconv.Itoa(len(recipes[p])) + `</span>`)
		}
		fold = `<details class="dg-recipes"><summary><img src="` + esc(dungeonIcon("inv_scroll_03", "small")) + `" alt=""><b>` + strconv.Itoa(n) + ` ` + plural(n, "recipe") + `</b>` +
			chips.String() + `<span class="dg-more">show</span></summary>` + lists.String() + `</details>`
	}
	return rows.String(), fold, found
}

func questFaction(q *store.DungeonQuest) string {
	if q.Faction == "" {
		return "Both"
	}
	return q.Faction
}

func questRewards(q *store.DungeonQuest) string {
	var l []string
	for _, it := range q.Rewards {
		l = append(l, dungeonItemLink(it.ID, it.Name, it.Quality, ""))
	}
	return strings.Join(l, " ")
}

// questList is forever_dungeon_quest_list().
func questList(quests []store.DungeonQuest) string {
	if len(quests) == 0 {
		return ""
	}
	fs := map[string]bool{}
	for i := range quests {
		fs[questFaction(&quests[i])] = true
	}
	filter := ""
	if fs["Horde"] && fs["Alliance"] {
		filter = `<div class="dg-qf" role="group" aria-label="Faction"><button type="button" class="on" data-f="">All</button><button type="button" data-f="Horde">Horde</button><button type="button" data-f="Alliance">Alliance</button></div>`
	}
	var html strings.Builder
	for i := range quests {
		q := &quests[i]
		f := questFaction(q)
		var icons strings.Builder
		for _, it := range q.Rewards {
			icons.WriteString(`<img src="` + esc(dungeonItemIcon(it.ID, "small")) + `" alt="" title="` + esc(it.Name) + `" loading="lazy">`)
		}
		var body strings.Builder
		if q.Objective != "" {
			body.WriteString(`<p>` + esc(q.Objective) + `</p>`)
		}
		if q.Pickup != nil {
			body.WriteString(`<p><b>Pick up</b> ` + esc(*q.Pickup) + `</p>`)
		}
		if q.Turnin != nil {
			body.WriteString(`<p><b>Turn in</b> ` + esc(*q.Turnin) + `</p>`)
		}
		if len(q.Bosses) > 0 {
			var l []string
			for _, b := range q.Bosses {
				l = append(l, `<a href="#boss-`+esc(npcSlug(b))+`" data-boss>`+esc(b)+`</a>`)
			}
			body.WriteString(`<p><b>Bosses</b> ` + strings.Join(l, ", ") + `</p>`)
		}
		if len(q.Rewards) > 0 {
			lab := "Rewards"
			if q.RewardChoice {
				lab = "Choose one"
			}
			body.WriteString(`<p><b>` + lab + `</b> ` + questRewards(q) + `</p>`)
		}
		if q.ID != nil && *q.ID != 0 {
			body.WriteString(`<p><a href="https://www.wowhead.com/forever/quest=` + strconv.Itoa(*q.ID) + `">Quest on Wowhead</a></p>`)
		}
		ql := ""
		if f == "Both" {
			ql = "Both · "
		}
		if q.Requires != nil && *q.Requires != 0 {
			ql += "Lv " + strconv.Itoa(*q.Requires) + "+"
		}
		rw := ""
		if icons.Len() > 0 || len(q.Bosses) > 0 {
			rw = `<span class="rw">` + icons.String()
			if len(q.Bosses) > 0 {
				rw += `<span class="dg-btag">` + esc(q.Bosses[0]) + `</span>`
			}
			rw += `</span>`
		}
		html.WriteString(`<details class="dg-q" data-f="` + esc(f) + `"><summary><span class="dg-fac ` + strings.ToLower(esc(f)) + `" title="` + esc(f) + `"></span>` +
			`<span class="qn">` + esc(q.Name) + `</span><span class="ql">` + ql + `</span>` + rw + `</summary><div class="dg-qb">` + body.String() + `</div></details>`)
	}
	return `<section class="dg-boss dg-qcol"><h3>Quests <small>` + strconv.Itoa(len(quests)) + ` · open one for its details</small></h3>` + filter + html.String() + `</section>`
}

// questsHTML is forever_dungeon_quests_html() with $onBoss (the boss page's "Related Quests").
func questsHTML(quests []*store.DungeonQuest) string {
	if len(quests) == 0 {
		return ""
	}
	var html strings.Builder
	html.WriteString(`<section class="panel census dg-quests"><h2 class="ptitle">Related Quests</h2>`)
	for _, q := range quests {
		name := esc(q.Name)
		if q.ID != nil && *q.ID != 0 {
			name = `<a href="https://www.wowhead.com/forever/quest=` + strconv.Itoa(*q.ID) + `">` + name + `</a>`
		}
		var meta []string
		if q.Faction != "" {
			meta = append(meta, q.Faction)
		}
		if q.Requires != nil && *q.Requires != 0 {
			meta = append(meta, "Requires level "+strconv.Itoa(*q.Requires))
		}
		html.WriteString(`<article><h4>` + name + `</h4>`)
		if len(meta) > 0 {
			html.WriteString(`<p class="dg-sub">` + esc(strings.Join(meta, " · ")) + `</p>`)
		}
		if q.Objective != "" {
			html.WriteString(`<p>` + esc(q.Objective) + `</p>`)
		}
		if q.Pickup != nil {
			html.WriteString(`<p><b>Pick up</b> ` + esc(*q.Pickup) + `</p>`)
		}
		if q.Turnin != nil {
			html.WriteString(`<p><b>Turn in</b> ` + esc(*q.Turnin) + `</p>`)
		}
		if len(q.Rewards) > 0 {
			lab := "Rewards"
			if q.RewardChoice {
				lab = "Choose a reward"
			}
			html.WriteString(`<p><b>` + lab + `</b> ` + questRewards(q) + `</p>`)
		}
		html.WriteString(`</article>`)
	}
	return html.String() + `</section>`
}

// ---------------------------------------------------------------- mobs in a dungeon

type dungeonMob struct {
	slug    string
	m       *bxMob
	damage  int64
	perKill *float64
	boss    bool
}

func (s *Server) dungeonMobsHTML(ctx context.Context, jr *journalIndex, dungeon string) (string, error) {
	ix, err := s.bestiary(ctx)
	if err != nil {
		return "", err
	}
	var mobs []dungeonMob
	for _, slug := range ix.order {
		m := ix.mobs[slug]
		if !m.hasPlace(dungeon) {
			continue
		}
		var dmg int64
		for _, a := range m.Abilities {
			dmg += a.Total
		}
		if dmg <= 0 {
			continue
		}
		x := dungeonMob{slug: slug, m: m, damage: dmg}
		if m.Deaths > 0 {
			pk := float64(dmg) / float64(m.Deaths)
			x.perKill = &pk
		}
		_, x.boss = jr.npcs[slug]
		mobs = append(mobs, x)
	}
	if len(mobs) == 0 {
		return "", nil
	}
	pk := func(x dungeonMob) float64 {
		if x.perKill == nil {
			return -1
		}
		return *x.perKill
	}
	sort.SliceStable(mobs, func(i, j int) bool {
		a, b := mobs[i], mobs[j]
		if a.boss != b.boss {
			return !a.boss
		}
		if pk(a) != pk(b) {
			return pk(a) > pk(b)
		}
		return a.damage > b.damage
	})
	var total int64
	for _, x := range mobs {
		total += x.damage
	}
	if total == 0 {
		total = 1
	}
	var rows strings.Builder
	for _, x := range mobs {
		m := x.m
		hard := m.hardest()
		var top *bxAbility
		for i, a := range m.Abilities {
			if top == nil || a.Total > top.Total {
				top = &m.Abilities[i]
			}
		}
		boss := ""
		if x.boss {
			boss = ` <span class="dg-rare">BOSS</span>`
		}
		per := "-"
		if x.perKill != nil {
			per = commas(int64(phpRound(*x.perKill, 0)))
		}
		topS := ""
		if top != nil && top.Total > 0 {
			topS = ix.abilityLabel(top) + ` <small>(` + commas(top.Total) + `)</small>`
		}
		hardS := ""
		if hard != nil {
			hardS = commas(int64(*hard.Hi))
		}
		rows.WriteString(`<tr><td><a href="` + esc(npcPath(x.slug)) + `">` + esc(m.Name) + `</a>` + boss + `</td>` +
			`<td>` + m.levels() + `</td><td class="r">` + commas(int64(m.Deaths)) + `</td>` +
			`<td class="r"><b>` + per + `</b></td>` +
			`<td class="r hide-sm">` + commas(int64(phpRound(100*float64(x.damage)/float64(total), 0))) + `%</td>` +
			`<td class="hide-sm">` + topS + `</td>` +
			`<td class="r hide-sm">` + hardS + `</td></tr>`)
	}
	return `<section class="dg-boss"><h3>Mobs in this dungeon <small>measured from players' combat logs · trash, then bosses, each ranked by damage dealt per kill</small></h3>` +
		`<table class="dg-list"><thead><tr><th>Mob</th><th>Level</th><th class="r">Killed</th><th class="r">Damage per kill</th>` +
		`<th class="r hide-sm">Share of damage</th><th class="hide-sm">Does most damage with</th><th class="r hide-sm">Hardest hit</th></tr></thead><tbody>` + rows.String() + `</tbody></table>` +
		`<p class="hint">Damage players took from each mob, after their armor and resistances. <a href="` + esc(npcPath("")+"?zone="+rawurlencode(dungeon)) +
		`">All of them in the bestiary</a>.</p></section>`, nil
}

// rawurlencode is PHP rawurlencode().
func rawurlencode(s string) string {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '-' || c == '_' || c == '.' || c == '~' {
			b.WriteByte(c)
		} else {
			fmt.Fprintf(&b, "%%%02X", c)
		}
	}
	return b.String()
}

// ---------------------------------------------------------------- dungeon page

func npcIDs64(d *store.Dungeon) []int64 {
	var ids []int64
	for _, b := range d.Bosses {
		if b.NpcID != nil && *b.NpcID != 0 {
			ids = append(ids, int64(*b.NpcID))
		}
	}
	return ids
}

func (s *Server) dungeonBody(ctx context.Context, jr *journalIndex, d *store.Dungeon) (string, error) {
	observed, err := s.store.DungeonObserved(ctx, dungeonSource, npcIDs64(d))
	if err != nil {
		return "", err
	}
	runLog, err := s.store.DungeonRuns(ctx, dungeonSource, d.Name)
	if err != nil {
		return "", err
	}
	anySeen := false
	var route, cards strings.Builder
	var best []struct {
		seenItem
		boss string
	}
	runs := 0
	count := len(d.Bosses)
	for i := range d.Bosses {
		b := &d.Bosses[i]
		var obs *store.LootObserved
		if b.NpcID != nil && *b.NpcID != 0 {
			obs = observed[int64(*b.NpcID)]
		}
		bossRuns := runLog[b.Name]
		anySeen = anySeen || obs != nil || bossRuns != nil
		if bossRuns != nil {
			runs = max(runs, bossRuns.Kills)
		}
		anchor := "boss-" + npcSlug(b.Name)
		pic := bossPortrait(b)
		num := strconv.Itoa(i + 1)
		if b.Rare {
			num = "&#9733;"
		}
		rare := ""
		if b.Rare {
			rare = ` class="rare"`
		}
		dot := num
		dotCls := ""
		if pic != "" {
			dot = `<img src="` + esc(pic) + `" alt="" loading="lazy"><i>` + num + `</i>`
			dotCls = " pic"
		}
		lv := ""
		if sv(b.Level) != "" {
			lv = `<span class="l">Lv ` + esc(*b.Level) + `</span>`
		}
		route.WriteString(`<li><a href="#` + esc(anchor) + `" data-i="` + strconv.Itoa(i) + `"` + rare + `><span class="dot` + dotCls + `">` + dot +
			`</span><span class="n">` + esc(b.Name) + `</span>` + lv + `</a></li>`)
		rows, recipes, seen := bossLoot(b, obs, bossRuns)
		for _, x := range seen {
			best = append(best, struct {
				seenItem
				boss string
			}{x, b.Name})
		}
		var sub []string
		if sv(b.Level) != "" {
			sub = append(sub, "Level "+*b.Level)
		}
		if b.Rare {
			sub = append(sub, "Rare spawn")
		}
		if b.NpcID != nil && *b.NpcID != 0 {
			sub = append(sub, "NPC "+strconv.Itoa(*b.NpcID))
		}
		kill := `<span class="dg-kill none">No kills logged</span>`
		if b.KilledBy > 0 {
			kill = `<span class="dg-kill">Killed by ` + commas(int64(b.KilledBy)) + ` ` + plural(b.KilledBy, "uploader") + `</span>`
		}
		cards.WriteString(`<section class="dg-boss dg-card" id="` + esc(anchor) + `" data-i="` + strconv.Itoa(i) + `"><header class="dg-bh">`)
		if pic != "" {
			cards.WriteString(`<img class="dg-portrait" src="` + esc(pic) + `" alt="` + esc(b.Name) + `" width="64" height="64" loading="lazy">`)
		}
		cards.WriteString(`<div class="dg-bh-n"><h3><a class="dg-npc" href="` + esc(npcPath(npcSlug(b.Name))) + `">` + esc(b.Name) + `</a></h3>`)
		if len(sub) > 0 {
			cards.WriteString(`<div class="dg-sub">` + esc(strings.Join(sub, " · ")) + `</div>`)
		}
		cards.WriteString(`</div><div class="dg-bh-r">` + kill)
		if count > 1 {
			cards.WriteString(`<span class="dg-step"><button type="button" data-step="-1">&lsaquo; Prev</button><button type="button" data-step="1">Next &rsaquo;</button></span>`)
		}
		cards.WriteString(`</div></header>`)
		if b.Description != "" {
			cards.WriteString(`<p class="dg-desc">` + esc(b.Description) + `</p>`)
		}
		switch {
		case rows != "":
			cards.WriteString(`<table class="dg-loot dg-loot2"><tbody>` + rows + `</tbody></table>`)
		case recipes == "":
			cards.WriteString(`<p class="hint">No loot listed yet.</p>`)
		}
		cards.WriteString(recipes + `</section>`)
	}
	quests := d.Quests
	questPanel := questList(quests)
	rare := 0
	for _, b := range d.Bosses {
		if b.Rare {
			rare++
		}
	}
	lvl := d.Level
	if lvl == "" {
		lvl = "-"
	}
	bl := "Bosses"
	if count == 1 {
		bl = "Boss"
	}
	if rare > 0 {
		bl += " (" + strconv.Itoa(rare) + " rare)"
	}
	facts := [][2]string{{lvl, "Level range"}, {strconv.Itoa(count), bl}}
	if len(quests) > 0 {
		fc := map[string]int{}
		for i := range quests {
			fc[questFaction(&quests[i])]++
		}
		var split []string
		for _, f := range [][2]string{{"Horde", "Horde"}, {"Alliance", "Alliance"}, {"Both", "both"}} {
			if n, ok := fc[f[0]]; ok {
				split = append(split, strconv.Itoa(n)+" "+f[1])
			}
		}
		facts = append(facts, [2]string{strconv.Itoa(len(quests)), "Quests · " + strings.Join(split, " · ")})
	}
	facts = append(facts, [2]string{commas(int64(lootCount(d))), "Items in the loot tables"})
	profile, err := s.runProfile(ctx, d.Name)
	if err != nil {
		return "", err
	}
	if profile != nil {
		runs = max(runs, profile.runs)
	}
	rl := "-"
	if runs > 0 {
		rl = commas(int64(runs))
	}
	facts = append(facts, [2]string{rl, "Runs logged by players"})

	b2i := func(b bool) int {
		if b {
			return 1
		}
		return 0
	}
	sort.SliceStable(best, func(i, j int) bool {
		a, b := best[i], best[j]
		if b2i(a.quality >= 3) != b2i(b.quality >= 3) {
			return a.quality >= 3
		}
		if a.rate != b.rate {
			return a.rate > b.rate
		}
		return a.drops > b.drops
	})
	var bestHTML strings.Builder
	shown := map[int]bool{}
	for _, x := range best {
		if x.quality < 2 || shown[x.id] || len(shown) >= 8 {
			continue
		}
		shown[x.id] = true
		q := x.quality
		bestHTML.WriteString(`<a class="dg-tile ` + qClass(&q) + `" href="` + esc(foreverItemPath(x.id)) + `"><img src="` +
			esc(dungeonItemIcon(x.id, "large")) + `" alt="" loading="lazy"><span><b>` + esc(x.name) + `</b><small>` + esc(x.boss) + ` · ` + esc(x.seen) + `</small></span></a>`)
	}
	var trash strings.Builder
	for _, it := range d.Trash {
		var t []string
		if sv(it.Slot) != "" {
			t = append(t, *it.Slot)
		}
		if sv(it.From) != "" {
			t = append(t, *it.From)
		}
		trash.WriteString(`<a class="dg-chip ` + qClass(it.Quality) + `" href="` + esc(foreverItemPath(it.ID)) + `" title="` +
			esc(strings.Join(t, " · ")) + `"><img src="` + esc(dungeonItemIcon(it.ID, "small")) + `" alt="" loading="lazy">` + esc(it.Name) + `</a>`)
	}
	guides, err := s.guideLinks(ctx, d.Slug, "")
	if err != nil {
		return "", err
	}
	mobs, err := s.dungeonMobsHTML(ctx, jr, d.Name)
	if err != nil {
		return "", err
	}
	var out strings.Builder
	out.WriteString(`<div class="panel census dg-page">` + factsHTML(facts))
	if d.LootIncomplete {
		out.WriteString(`<p class="hint">The loot list for this dungeon is still being filled in.</p>`)
	}
	if len(guides) > 0 {
		out.WriteString(`<p>` + strings.Join(guides, " · ") + `</p>`)
	}
	if g := d.Guide; g != nil && len(g.Overview) > 0 {
		out.WriteString(`<section class="dg-boss dg-overview"><div class="dg-ov-text"><h3>Overview</h3>`)
		for _, p := range g.Overview {
			out.WriteString(`<p>` + esc(p) + `</p>`)
		}
		out.WriteString(`</div></section>`)
	}
	if count > 0 {
		out.WriteString(`<section class="dg-boss dg-route-box"><h3>Boss route <small>in the journal's order · pick a boss to see its loot</small></h3><ol class="dg-route">` + route.String() + `</ol></section>`)
	}
	out.WriteString(runProfileHTML(profile))
	solo := ""
	if questPanel == "" {
		solo = " solo"
	}
	out.WriteString(`<div class="dg-main` + solo + `"><div class="dg-cards">` + cards.String() + `</div>` + questPanel + `</div>` + mobs)
	if bestHTML.Len() > 0 {
		out.WriteString(`<section class="dg-boss"><h3>Best of the dungeon <small>the drops players saw most often</small></h3><div class="dg-tiles">` + bestHTML.String() + `</div></section>`)
	}
	if trash.Len() > 0 {
		out.WriteString(`<section class="dg-boss"><h3>Trash drops <small>from any mob in the dungeon · hover for the slot</small></h3><div class="dg-chips">` + trash.String() + `</div></section>`)
	}
	if anySeen {
		out.WriteString(`<p class="hint">` + esc(seenNote) + `</p>`)
	}
	out.WriteString(`<p class="dg-credit"><a href="` + esc(dungeonPath("")) + `">All dungeons</a> · ` + jr.credit() + `</p></div>` + foreverStyle("dungeon_page_script"))
	return out.String(), nil
}

func (s *Server) roleGuides(ctx context.Context) (map[string]map[string]store.RoleGuide, error) {
	return s.store.DungeonRoleGuides(ctx)
}

func (s *Server) guideLinks(ctx context.Context, slug, current string) ([]string, error) {
	g, err := s.roleGuides(ctx)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, l := range guideLabels {
		if _, ok := g[l.key][slug]; ok && l.key != current {
			out = append(out, `<a href="`+esc(guidePath(slug, l.key))+`">`+esc(l.label)+`</a>`)
		}
	}
	return out, nil
}

// ---------------------------------------------------------------- dungeon index (2008 skin)

var dungeonTiers = []struct {
	key, num, name, blurb string
	lo, hi                int
}{
	{"novice", "I", "Novice Delves", "Your first dungeons: the caverns, mines and ruins below the capitals.", 0, 20},
	{"journeyman", "II", "Journeyman Halls", "Keeps, flooded ruins and the first wings of the Scarlet Monastery.", 20, 35},
	{"veteran", "III", "Veteran Expeditions", "Lost cities, desert temples and the deep places of the world.", 35, 50},
	{"endgame", "IV", "Endgame Strongholds", "Blackrock Mountain, Dire Maul, Stratholme and Scholomance.", 50, 999},
}

var dungeonGlow = map[string]string{
	"hall-of-thanes": "#e0a040", "ruins-of-lordaeron": "#7fbf3a", "excavation-site-wetlands": "#3ac0b0",
	"city-of-dalaran": "#b060ff", "the-drowned-city": "#3a90d0", "kroldok-stronghold": "#e05a20",
	"alcaz-prison": "#8aa0c0", "blackmaw-hold": "#c03030", "shapers-terrace": "#50d070",
}

var reLevelSplit = regexp.MustCompile(`[-–]`)

func dungeonLevels(d *store.Dungeon) (int, int) {
	p := reLevelSplit.Split(d.Level, -1)
	return phpInt(p[0]), phpInt(p[len(p)-1])
}

// phpInt is PHP (int) on a string: leading digits, else 0.
func phpInt(s string) int {
	s = strings.TrimSpace(s)
	n, i := 0, 0
	neg := false
	if i < len(s) && (s[i] == '-' || s[i] == '+') {
		neg = s[i] == '-'
		i++
	}
	for ; i < len(s) && s[i] >= '0' && s[i] <= '9'; i++ {
		n = n*10 + int(s[i]-'0')
	}
	if neg {
		return -n
	}
	return n
}

func (jr *journalIndex) w8Index() (stats, body string) {
	ds := jr.j.Dungeons
	var newOnes []*store.Dungeon
	bosses, loot := 0, 0
	for i := range ds {
		if ds[i].New {
			newOnes = append(newOnes, &ds[i])
		}
		bosses += len(ds[i].Bosses)
		loot += lootCount(&ds[i])
	}
	tierOf := func(d *store.Dungeon) string {
		lo, _ := dungeonLevels(d)
		for _, t := range dungeonTiers {
			if lo >= t.lo && lo < t.hi {
				return t.key
			}
		}
		return dungeonTiers[len(dungeonTiers)-1].key
	}
	var cards strings.Builder
	for _, d := range newOnes {
		art := dungeonArt(d, "card")
		glow := dungeonGlow[d.Slug]
		if glow == "" {
			glow = "#c88f10"
		}
		cls := ""
		if art != "" {
			cls = " art"
		}
		cards.WriteString(`<a class="dgx-card` + cls + `" href="` + esc(dungeonPath(d.Slug)) + `" style="--glow:` + glow + `">`)
		if art != "" {
			cards.WriteString(`<img class="dgx-card-art" src="` + esc(art) + `" alt="">`)
		}
		cards.WriteString(`<span class="dgx-card-top"><span>5 player · ` + strconv.Itoa(len(d.Bosses)) + ` bosses</span><span class="dgx-badge">New</span></span>` +
			`<img src="` + esc(dungeonIcon(d.Icon, "large")) + `" alt="" loading="lazy">` +
			`<span class="dgx-card-nm">` + esc(d.Name) + `</span><span class="dgx-card-sub">` + esc(d.Location) + ` · Levels ` + esc(d.Level) + `</span></a>`)
	}
	var groups strings.Builder
	for _, t := range dungeonTiers {
		var members []*store.Dungeon
		for i := range ds {
			if tierOf(&ds[i]) == t.key {
				members = append(members, &ds[i])
			}
		}
		if len(members) == 0 {
			continue
		}
		lo, hi := 1<<30, -1<<30
		for _, d := range members {
			a, b := dungeonLevels(d)
			lo, hi = min(lo, a), max(hi, b)
		}
		var rows strings.Builder
		for _, d := range members {
			kills := 0
			var names []string
			for _, b := range d.Bosses {
				kills += b.KilledBy
				names = append(names, b.Name)
			}
			var shownL []string
			for _, n := range names[:min(3, len(names))] {
				shownL = append(shownL, `<a href="`+esc(npcPath(npcSlug(n)))+`">`+esc(n)+`</a>`)
			}
			shown := strings.Join(shownL, ", ")
			if len(names) > 3 {
				shown += " +" + strconv.Itoa(len(names)-3) + " more"
			}
			search := strings.ToLower(strings.Join(append([]string{d.Name, d.Location}, names...), " "))
			href := esc(dungeonPath(d.Slug))
			st := [2]string{"complete", "Bosses and loot listed"}
			if d.LootIncomplete {
				st = [2]string{"filling", "Loot list being filled in"}
			}
			nw := "0"
			newTag := ""
			if d.New {
				nw = "1"
				newTag = `<span class="dgx-new">New</span>`
			}
			k := ""
			if kills > 0 {
				k = `<span class="dgx-k" title="Boss kills recorded in uploaded journals">` + strconv.Itoa(kills) + `</span>`
			}
			rows.WriteString(`<li class="dgx-row" data-tier="` + t.key + `" data-new="` + nw + `" data-kills="` + strconv.Itoa(kills) + `" data-q="` + esc(search) + `">` +
				`<a class="dgx-ico" href="` + href + `"><img src="` + esc(dungeonIcon(d.Icon, "small")) + `" alt="" loading="lazy"></a>` +
				`<div class="dgx-nm"><a href="` + href + `">` + esc(d.Name) + `</a>` + newTag +
				`<small>` + esc(d.Location) + `</small><small class="dgx-bs">` + shown + `</small></div>` +
				`<div class="dgx-lv">` + esc(d.Level) + `</div>` +
				`<div class="dgx-n" title="Bosses"><b>` + strconv.Itoa(len(d.Bosses)) + `</b></div>` +
				`<div class="dgx-n dgx-loot" title="Loot items"><b>` + strconv.Itoa(lootCount(d)) + `</b></div>` +
				`<div class="dgx-st"><i class="dot ` + st[0] + `" title="` + st[1] + `"></i>` + k + `</div></li>`)
		}
		groups.WriteString(`<div class="dgx-grp" data-tier="` + t.key + `"><div class="dgx-grp-hd"><span class="dgx-seal t-` + t.key + `">` + t.num + `</span>` +
			`<div><h3>` + esc(t.name) + `</h3><p>` + esc(t.blurb) + `</p></div><div class="dgx-grp-meta"><b>Levels ` + strconv.Itoa(lo) + `–` + strconv.Itoa(hi) + `</b>` + strconv.Itoa(len(members)) + ` dungeons</div></div>` +
			`<div class="dgx-cols"><span>Dungeon</span><span>Level</span><span>Bosses</span><span class="dgx-loot">Loot</span><span></span></div>` +
			`<ul class="dgx-list">` + rows.String() + `</ul></div>`)
	}
	var tierOptions strings.Builder
	for _, t := range dungeonTiers {
		tierOptions.WriteString(`<option value="` + t.key + `">` + esc(t.name) + `</option>`)
	}
	biggest := make([]*store.Dungeon, len(ds))
	for i := range ds {
		biggest[i] = &ds[i]
	}
	sort.SliceStable(biggest, func(i, j int) bool { return lootCount(biggest[i]) > lootCount(biggest[j]) })
	var big strings.Builder
	for _, d := range biggest[:min(5, len(biggest))] {
		big.WriteString(`<li><a href="` + esc(dungeonPath(d.Slug)) + `">` + esc(d.Name) + `</a><span class="ct">` + strconv.Itoa(lootCount(d)) + `</span></li>`)
	}
	j := jr.j
	v := ""
	if j.Version != nil && *j.Version != "" {
		v = " (version " + esc(*j.Version) + ")"
	}
	stats = `<div class="dgx-stats"><div><b>` + strconv.Itoa(len(ds)) + `</b><span>Dungeons</span></div><div><b>` + strconv.Itoa(len(newOnes)) + `</b><span>New in Forever</span></div>` +
		`<div><b>` + commas(int64(bosses)) + `</b><span>Bosses</span></div><div><b>` + commas(int64(loot)) + `</b><span>Loot items</span></div></div>`
	body = `<div class="dgx-wrap"><div class="dgx-body">` +
		`<form class="section dgx-find" onsubmit="return false"><div class="post-hd"><span class="ico g"></span><h2>Find a Dungeon</h2><span class="sub">Bosses, levels and loot for every instance</span></div>` +
		`<div class="section-bd dgx-find-bd"><label><span>Search</span><input type="search" id="dgx-q" placeholder="Dungeon, boss or zone..."></label>` +
		`<label><span>Level</span><select id="dgx-tier"><option value="">All levels</option>` + tierOptions.String() + `</select></label>` +
		`<label><span>Show</span><select id="dgx-show"><option value="">All dungeons</option><option value="new">New in Forever</option><option value="kills">With recorded kills</option></select></label>` +
		`<button class="btn-red" type="reset" id="dgx-reset">Clear</button></div></form>` +
		`<div class="section" id="new"><div class="post-hd"><span class="ico p"></span><h2>New in Forever</h2><span class="sub">` + strconv.Itoa(len(newOnes)) + ` dungeons you won't find in Classic</span></div>` +
		`<div class="section-bd"><div class="dgx-cards">` + cards.String() + `</div></div></div>` +
		`<div class="section"><div class="post-hd"><span class="ico r"></span><h2>Browse by Level</h2><span class="sub" id="dgx-count">` + strconv.Itoa(len(ds)) + ` dungeons</span></div>` +
		`<div class="section-bd">` + groups.String() + `<p class="dgx-empty" id="dgx-empty" hidden>No dungeon matches that search.</p></div></div>` +
		`</div><aside class="dgx-rail">` +
		`<div class="box dgx-know"><h4><i></i>Know Something?</h4><p>Found a drop the journal doesn't list? Upload your journal and Journalator log with the WoWCensus companion.</p>` +
		`<a class="btn-red" href="https://discord.gg/kSUGgYDd8V" target="_blank" rel="noopener">Tell us on Discord</a></div>` +
		`<div class="box"><h4><i></i>Biggest Loot Tables</h4><ul class="ql dgx-ql">` + big.String() + `</ul></div>` +
		`<div class="box"><h4><i></i>Guide Legend</h4><ul class="ql dgx-legend">` +
		`<li><i class="dot complete"></i><div><b>Complete</b><small>Bosses and loot listed</small></div></li>` +
		`<li><i class="dot filling"></i><div><b>Being filled in</b><small>Some loot still missing</small></div></li>` +
		`<li><span class="dgx-k">5</span><div><b>Kills on record</b><small>From uploaded journals</small></div></li></ul></div>` +
		`<div class="box dgx-know"><h4><i></i>Sources</h4><p>Bosses, levels and loot come from the <b>` + esc(j.Addon) + `</b> add-on by ` + esc(j.Author) + v +
		`. Kill counts come from players' uploaded journals.</p></div>` +
		`</aside></div>` + foreverStyle("dungeon_w8_index_script")
	return stats, body
}

// ---------------------------------------------------------------- boss (journal NPC) page

func npcSubtitle(n npcEntry) string {
	var p []string
	if sv(n.boss.Level) != "" {
		p = append(p, "Level "+*n.boss.Level)
	}
	if n.boss.Rare {
		p = append(p, "Rare spawn")
	} else {
		p = append(p, "Boss")
	}
	if n.dungeon.Name != "" {
		p = append(p, n.dungeon.Name)
	}
	return strings.Join(p, " · ")
}

func (s *Server) npcBody(ctx context.Context, jr *journalIndex, n npcEntry) (string, error) {
	b, d := &n.boss, n.dungeon
	var obs *store.LootObserved
	if b.NpcID != nil && *b.NpcID != 0 {
		o, err := s.store.DungeonObserved(ctx, dungeonSource, []int64{int64(*b.NpcID)})
		if err != nil {
			return "", err
		}
		obs = o[int64(*b.NpcID)]
	}
	runLog, err := s.store.DungeonRuns(ctx, dungeonSource, d.Name)
	if err != nil {
		return "", err
	}
	runs := runLog[b.Name]
	loot := lootRows(b, obs, runs)
	var quests []*store.DungeonQuest
	for i := range d.Quests {
		if contains(d.Quests[i].Bosses, b.Name) {
			quests = append(quests, &d.Quests[i])
		}
	}
	encounter := ""
	if d.Slug == "hall-of-thanes" && b.NpcID != nil && *b.NpcID == 261306 {
		encounter = `<section class="dg-boss"><h3>Encounter</h3><p>Faldrim is the first boss in the Hall of Thanes, a royal dwarven burial chamber beneath Ironforge. In Anvilmar’s Rest, the Ghostly Attendant asks adventurers to put the restless thane’s spirit to rest.</p>` +
			`<p class="hint"><a href="https://worldofwarcraft.blizzard.com/en-us/news/24301455/">Blizzard dungeon overview</a> · <a href="https://www.wowhead.com/forever/guide/hall-of-thanes-dungeon-overview-location-rewards">Hall of Thanes map and guide</a></p></section>`
	}
	newTag := ""
	if d.New {
		newTag = ` <span class="dg-new">NEW</span>`
	}
	level := `<span class="dg-unk">Unknown</span>`
	if sv(b.Level) != "" {
		level = esc(*b.Level)
	}
	typ := "Rare spawn"
	if !b.Rare {
		upTo, all := 0, 0
		for i, x := range d.Bosses {
			if !x.Rare {
				all++
				if i < n.n {
					upTo++
				}
			}
		}
		typ = "Boss " + strconv.Itoa(upTo) + " of " + strconv.Itoa(all)
	}
	npcID := `<span class="dg-unk">Not recorded</span>`
	if b.NpcID != nil && *b.NpcID != 0 {
		npcID = strconv.Itoa(*b.NpcID)
	}
	killed := `<span class="dg-unk">None yet</span>`
	if b.KilledBy > 0 {
		killed = commas(int64(b.KilledBy)) + " " + plural(b.KilledBy, "uploader")
	}
	facts := [][2]string{
		{"Dungeon", `<a href="` + esc(dungeonPath(d.Slug)) + `">` + esc(d.Name) + `</a>` + newTag},
		{"Location", esc(d.Location)}, {"Level", level}, {"Type", typ}, {"NPC ID", npcID}, {"Kills on record", killed},
	}
	if runs != nil {
		facts = append(facts, [2]string{"Kills in run logs", commas(int64(runs.Kills))})
	}
	if obs != nil {
		facts = append(facts, [2]string{"Looted in logs", commas(int64(obs.Windows)) + " " + plural(obs.Windows, "time")})
	}
	var factRows strings.Builder
	for _, f := range facts {
		factRows.WriteString(`<tr><th>` + f[0] + `</th><td>` + f[1] + `</td></tr>`)
	}
	var others strings.Builder
	k := 0
	for _, x := range d.Bosses {
		cur := ""
		if x.Name == b.Name {
			cur = ` aria-current="page"`
		}
		t, num := "Boss", ""
		if x.Rare {
			t, num = "Rare spawn", "R"
		} else {
			k++
			num = strconv.Itoa(k)
		}
		name := `<a href="` + esc(npcPath(npcSlug(x.Name))) + `">` + esc(x.Name) + `</a>`
		if x.Name == b.Name {
			name = `<b>` + esc(x.Name) + `</b>`
		}
		lv := ""
		if sv(x.Level) != "" {
			lv = `<small>` + esc(*x.Level) + `</small>`
		}
		others.WriteString(`<li` + cur + `><span class="n" title="` + t + `">` + num + `</span>` + name + lv + `</li>`)
	}
	nav := `<nav class="dg-npc-nav">`
	if n.n >= 2 {
		p := d.Bosses[n.n-2]
		nav += `<a href="` + esc(npcPath(npcSlug(p.Name))) + `">&laquo; ` + esc(p.Name) + `</a>`
	} else {
		nav += `<span></span>`
	}
	nav += `<a href="` + esc(dungeonPath(d.Slug)) + `">All of ` + esc(d.Name) + `</a>`
	if n.n < len(d.Bosses) {
		x := d.Bosses[n.n]
		nav += `<a href="` + esc(npcPath(npcSlug(x.Name))) + `">` + esc(x.Name) + ` &raquo;</a>`
	} else {
		nav += `<span></span>`
	}
	nav += `</nav>`
	boss, err := s.bossSection(ctx, npcSlug(b.Name))
	if err != nil {
		return "", err
	}
	var out strings.Builder
	out.WriteString(`<div class="panel census dg-npc">`)
	if b.Description != "" {
		out.WriteString(`<p style="margin:4px 0 0">` + esc(b.Description) + `</p>`)
	}
	out.WriteString(`<div class="dg-npc-grid"><div>` + encounter + `<section class="dg-boss"><h3>Loot</h3>`)
	if loot != "" {
		out.WriteString(`<table class="dg-loot"><tbody>` + loot + `</tbody></table>`)
	} else {
		out.WriteString(`<p class="hint">No loot listed yet.</p>`)
	}
	if obs != nil || runs != nil {
		out.WriteString(`<p class="hint">` + esc(seenNote) + `</p>`)
	}
	out.WriteString(`</section>` + boss + `</div><aside>`)
	if pic := bossPortrait(b); pic != "" {
		out.WriteString(`<section class="dg-boss dg-npc-pic"><img src="` + esc(pic) + `" alt="` + esc(b.Name) + `" width="96" height="96"></section>`)
	}
	out.WriteString(`<section class="dg-boss"><h3>Details</h3><table class="dg-facts"><tbody>` + factRows.String() + `</tbody></table></section>` +
		`<section class="dg-boss"><h3>In ` + esc(d.Name) + `</h3><ol class="dg-roster">` + others.String() + `</ol></section>` +
		`</aside></div>` + nav + `<p class="dg-credit">` + jr.credit() + `</p></div>` + questsHTML(quests))
	return out.String(), nil
}

// ---------------------------------------------------------------- framed pages

// framedBody is the cached result of one framed page: the 2008 skin's framed_page() markup inside <main>.
type framedBody struct {
	Title, Desc, Banner, HTML string
	PageKey                   string
}

type framedOpts struct {
	crumb, art, bannerTitle, subtitle, icon, intro string
	tools, notice, overlay                         string
	styles                                         []string // the page's <style> blocks, already wrapped
	spells                                         bool
}

func framedMain(ed *store.Edition, o framedOpts, body string) string {
	var b strings.Builder
	b.WriteString("  <main class=\"main w8-framed\">\n    ")
	if o.spells {
		b.WriteString(string(crumbHTML(ed, "Spells", "", o.crumb, "")))
	} else {
		b.WriteString(string(crumbHTML(ed, o.crumb, "")))
	}
	b.WriteString("\n    ")
	sub := o.subtitle
	if sub == "" {
		sub = editionSubtitle(ed)
	}
	p := map[string]any{"art": o.art, "title": o.bannerTitle, "subtitle": sub, "icon": o.icon, "intro": o.intro}
	if o.tools != "" {
		p["tools"] = template.HTML(o.tools)
	}
	if o.overlay != "" {
		p["overlay"] = template.HTML(o.overlay)
	}
	b.WriteString(string(bannerHTML(p)))
	b.WriteString(o.notice)
	b.WriteString("\n" + strings.Join(o.styles, "\n"))
	b.WriteString("<div class=\"wrap\">\n  \n  <div class=\"page-controls\"></div>\n  " + body + "\n</div>\n  </main>")
	return b.String()
}

func plainStyle(css string) string { return "<style>\n" + css + "\n</style>" }
func w8Style(css string) string    { return "<style>" + css + "</style>" }

func (s *Server) renderFramed(w http.ResponseWriter, r *http.Request, ed *store.Edition, b framedBody) {
	canon := r.URL.Path
	if !strings.HasSuffix(canon, "/") {
		canon += "/"
	}
	s.render(w, r, view{tmpl: "framed", title: b.Title, desc: b.Desc, canonical: canon, pageKey: b.PageKey, ed: ed, body: b})
}

func (s *Server) foreverEdition(w http.ResponseWriter, r *http.Request) (*store.Edition, bool) {
	ed, err := s.edition(r)
	if err != nil {
		s.fail(w, r, err)
		return nil, false
	}
	if ed.Key != dungeonSource {
		s.notFound(w, r)
		return nil, false
	}
	return &ed, true
}

func (s *Server) dungeonsPage(w http.ResponseWriter, r *http.Request) {
	ed, ok := s.foreverEdition(w, r)
	if !ok {
		return
	}
	slug := r.PathValue("slug")
	body, err := cached(s, w, r, "skin:dungeon:"+slug, func(ctx context.Context) (framedBody, error) {
		jr, err := s.journal(ctx)
		if err != nil {
			return framedBody{}, err
		}
		label := seoLabel(ed.Label)
		ds := plainStyle(foreverStyle("dungeon_style"))
		if slug == "" {
			stats, idx := jr.w8Index()
			fb := framedBody{Title: label + " Dungeons – WoWCensus", PageKey: "dungeons",
				Desc: label + " dungeons: every boss, its level and its loot, including the dungeons new in Forever."}
			fb.HTML = framedMain(ed, framedOpts{crumb: "Dungeons", art: dungeonBannerArt(jr, ""), bannerTitle: "Dungeons", notice: string(contributeNotice()), overlay: stats,
				styles: []string{ds, w8Style(foreverStyle("dungeon_style") + foreverStyle("dungeon_w8_index_style"))}}, idx)
			return fb, nil
		}
		d := jr.bySlug[slug]
		if d == nil {
			return framedBody{}, store.ErrNotFound
		}
		html, err := s.dungeonBody(ctx, jr, d)
		if err != nil {
			return framedBody{}, err
		}
		lv := ""
		if d.Level != "" {
			lv = " (level " + d.Level + ")"
		}
		sub := dungeonMeta(d)
		if d.New {
			sub = "New in Forever · " + sub
		}
		fb := framedBody{Title: d.Name + " – " + label + " Dungeon – WoWCensus", PageKey: "dungeons",
			Desc: d.Name + lv + " in " + label + ": " + strconv.Itoa(len(d.Bosses)) + " bosses, their levels and what they drop."}
		fb.HTML = framedMain(ed, framedOpts{crumb: d.Name, art: dungeonBannerArt(jr, d.Slug), bannerTitle: d.Name, subtitle: sub, icon: dungeonIcon(d.Icon, "large"),
			intro: d.Description, tools: jr.picker(d.Slug), notice: string(contributeNotice()),
			styles: []string{ds, w8Style(foreverStyle("dungeon_style"))}}, html)
		return fb, nil
	})
	if err != nil {
		s.fail(w, r, err)
		return
	}
	s.renderFramed(w, r, ed, body)
}

func (s *Server) dungeonGuidePage(w http.ResponseWriter, r *http.Request) {
	ed, ok := s.foreverEdition(w, r)
	if !ok {
		return
	}
	slug, typ := r.PathValue("slug"), r.PathValue("guide")
	body, err := cached(s, w, r, "skin:dungeonguide:"+slug+":"+typ, func(ctx context.Context) (framedBody, error) {
		jr, err := s.journal(ctx)
		if err != nil {
			return framedBody{}, err
		}
		d := jr.bySlug[slug]
		gs, err := s.roleGuides(ctx)
		if err != nil {
			return framedBody{}, err
		}
		g, ok := gs[typ][slug]
		if d == nil || !ok {
			return framedBody{}, store.ErrNotFound
		}
		links, err := s.guideLinks(ctx, slug, typ)
		if err != nil {
			return framedBody{}, err
		}
		links = append([]string{`<a href="` + esc(dungeonPath(slug)) + `">← ` + esc(d.Name) + ` overview</a>`}, links...)
		html := `<article class="panel dg-page dg-healing"><p>` + strings.Join(links, " · ") + `</p><p><time datetime="` + esc(g.PublishedOn) + `">` +
			esc(g.PublishedOn) + `</time></p>` + g.BodyHTML + `</article>`
		fb := framedBody{Title: g.Title + " – WoWCensus", Desc: g.Excerpt, PageKey: "dungeons"}
		t := strings.TrimPrefix(g.Title, seoLabel(ed.Label)+" ")
		fb.HTML = framedMain(ed, framedOpts{crumb: t, art: dungeonBannerArt(jr, slug), bannerTitle: t, subtitle: dungeonMeta(d), icon: dungeonIcon(d.Icon, "large"),
			tools: jr.picker(slug), styles: []string{plainStyle(foreverStyle("dungeon_style") + foreverStyle("guide_style"))}}, html)
		return fb, nil
	})
	if err != nil {
		s.fail(w, r, err)
		return
	}
	s.renderFramed(w, r, ed, body)
}

func (s *Server) mobPortrait(m *bxMob) string {
	for _, id := range m.IDs {
		p := "/wow2008/portraits/npc-" + strconv.Itoa(id) + ".webp"
		if s.pubDir != "" {
			if _, err := os.Stat(filepath.Join(s.pubDir, filepath.FromSlash(p))); err == nil {
				return p
			}
		}
	}
	return ""
}

func (s *Server) npcPage(w http.ResponseWriter, r *http.Request) {
	ed, ok := s.foreverEdition(w, r)
	if !ok {
		return
	}
	slug := r.PathValue("slug")
	body, err := cached(s, w, r, "skin:npc:"+slug, func(ctx context.Context) (framedBody, error) {
		jr, err := s.journal(ctx)
		if err != nil {
			return framedBody{}, err
		}
		label := seoLabel(ed.Label)
		dsbs := foreverStyle("dungeon_style") + foreverStyle("bestiary_style")
		if n, ok := jr.npcs[slug]; ok && slug != "" {
			b, d := n.boss, n.dungeon
			html, err := s.npcBody(ctx, jr, n)
			if err != nil {
				return framedBody{}, err
			}
			desc := b.Name
			if b.Rare {
				desc += ", a rare spawn"
			}
			desc += " in " + d.Name + " (" + label + ")"
			if sv(b.Level) != "" {
				desc += ", level " + *b.Level
			}
			desc += ": " + strconv.Itoa(len(b.Loot)) + " listed drops"
			if len(b.Loot) > 0 {
				var names []string
				for _, it := range b.Loot[:min(3, len(b.Loot))] {
					names = append(names, it.Name)
				}
				desc += ", including " + strings.Join(names, ", ")
			}
			art := map[string]string{"edwin-vancleef": "deadmines-1", "malor-the-zealous": "stratholme-living-1"}[slug]
			if art == "" {
				art = dungeonBannerArt(jr, d.Slug)
			}
			icon := bossPortrait(&b)
			if icon == "" {
				icon = dungeonIcon(d.Icon, "large")
			}
			fb := framedBody{Title: b.Name + " – " + d.Name + " – " + label + " – WoWCensus", Desc: desc + ".", PageKey: "dungeons"}
			fb.HTML = framedMain(ed, framedOpts{crumb: b.Name, art: art, bannerTitle: b.Name, subtitle: npcSubtitle(n), icon: icon, notice: string(contributeNotice()),
				styles: []string{plainStyle(dsbs), w8Style(dsbs + foreverStyle("npc_detail_style"))}}, html)
			return fb, nil
		}
		ix, err := s.bestiary(ctx)
		if err != nil {
			return framedBody{}, err
		}
		if slug == "" {
			fb := framedBody{Title: "Bestiary – " + label + " – WoWCensus", PageKey: "bestiary",
				Desc: "Level, health and damage of " + strconv.Itoa(len(ix.order)) + " mobs in " + label + ", measured from players' combat logs."}
			fb.HTML = framedMain(ed, framedOpts{crumb: "Bestiary", art: "dungeons", bannerTitle: "Bestiary", notice: string(contributeNotice()),
				styles: []string{plainStyle(dsbs), w8Style(dsbs)}}, s.bestiaryIndexBody(ctx, ix, jr))
			return fb, nil
		}
		m := ix.mobs[slug]
		if m == nil {
			return framedBody{}, store.ErrNotFound
		}
		html, err := s.bestiaryMobBody(ctx, ix, m)
		if err != nil {
			return framedBody{}, err
		}
		desc := m.Name + " in " + label + ": level " + m.levels() + ", " + m.health() + " health"
		if mel := m.melee(); mel != nil {
			desc += ", hits for " + bestiaryRange(mel.Lo, mel.Hi)
		}
		if len(m.Places) > 0 {
			desc += ", seen in " + strings.Join(m.placeNames(), ", ")
		}
		fb := framedBody{Title: m.Name + " – Bestiary – " + label + " – WoWCensus", Desc: desc + ". Measured from combat logs.", PageKey: "bestiary"}
		fb.HTML = framedMain(ed, framedOpts{crumb: m.Name, art: "dungeons", bannerTitle: m.Name, subtitle: m.subtitle(), icon: s.mobPortrait(m),
			notice: string(contributeNotice()), styles: []string{plainStyle(dsbs), w8Style(dsbs + foreverStyle("npc_detail_style"))}}, html)
		return fb, nil
	})
	if err != nil {
		s.fail(w, r, err)
		return
	}
	s.renderFramed(w, r, ed, body)
}

func (s *Server) spellPage(w http.ResponseWriter, r *http.Request) {
	ed, ok := s.foreverEdition(w, r)
	if !ok {
		return
	}
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id < 1 || id > 9999999999 {
		s.notFound(w, r)
		return
	}
	body, err := cached(s, w, r, fmt.Sprintf("skin:spell:%d", id), func(ctx context.Context) (framedBody, error) {
		p, err := s.spellBody(ctx, id)
		if err != nil {
			return framedBody{}, err
		}
		ix, err := s.bestiary(ctx)
		if err != nil {
			return framedBody{}, err
		}
		// The banner shows the icon, name and school, so the page's own title block and ID line go.
		html := p.Body
		school := ""
		if i := strings.Index(html, `<div class="ptitle bx-spell-title">`); i >= 0 {
			j := strings.Index(html[i:], `</div>`)
			html = html[:i] + html[i+j+len(`</div>`):]
		}
		if i := strings.Index(html, `<p class="dg-meta">Spell ID `); i >= 0 {
			j := strings.Index(html[i:], `</p>`)
			line := html[i : i+j]
			if k := strings.Index(line, " · "); k >= 0 {
				school = " · " + strings.ToUpper(htmlUnescape(line[k+len(" · "):]))
			}
			html = html[:i] + html[i+j+len(`</p>`):]
		}
		css := foreverStyle("dungeon_style") + foreverStyle("bestiary_style")
		if strings.Contains(p.Body, `class="bx-auto-shot `) {
			css += foreverStyle("forever_auto_shot_style")
		}
		fb := framedBody{Title: p.Name + " – WoW: Forever – WoWCensus", Desc: p.Desc, PageKey: "spells"}
		fb.HTML = framedMain(ed, framedOpts{crumb: p.Name, spells: true, art: "census", bannerTitle: p.Name, subtitle: "WOW: FOREVER · SPELLS" + school,
			icon: dungeonIcon(ix.spellIconName(int(id)), "large"), notice: string(contributeNotice()), styles: []string{plainStyle(css)}}, html)
		return fb, nil
	})
	if err != nil {
		s.fail(w, r, err)
		return
	}
	s.renderFramed(w, r, ed, body)
}

func htmlUnescape(s string) string {
	return strings.NewReplacer("&amp;", "&", "&lt;", "<", "&gt;", ">", "&quot;", `"`, "&#39;", "'", "&#34;", `"`).Replace(s)
}
