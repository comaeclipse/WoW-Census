package web

import (
	"context"
	"html/template"
	"net/http"

	"wowcensus.io/go-site/internal/store"
)

// /forever/combat-logs/ and /forever/combat-logs/<class>/, ported from CombatLogs.php and wow2008/pages/combat-logs.php.

type clSpellJSON struct {
	C  string `json:"c"`
	M  string `json:"m"`
	ID int    `json:"id"`
	N  string `json:"n"`
	Ev int64  `json:"ev"`
	Am int64  `json:"amt"`
	Cr int64  `json:"cr"`
	Lo int64  `json:"lo"`
	Hi int64  `json:"hi"`
	Ic string `json:"ic"`
}

type clTotalsJSON struct {
	Npcs        int   `json:"npcs"`
	Kills       int64 `json:"kills"`
	NpcSpells   int   `json:"npcSpells"`
	WithHp      int   `json:"withHp"`
	WithArmor   int   `json:"withArmor"`
	MobLevels   int   `json:"mobLevels"`
	Attackers   int   `json:"attackers"`
	MobHits     int64 `json:"mobHits"`
	MobDamage   int64 `json:"mobDamage"`
	ClassSpells int   `json:"classSpells"`
	Events      int64 `json:"events"`
}

type clZoneJSON struct {
	N    string `json:"n"`
	Npcs int    `json:"npcs"`
	S    int64  `json:"s"`
	URL  string `json:"url"`
}

type clKillJSON struct {
	N   string  `json:"n"`
	D   int64   `json:"d"`
	Lv  *int    `json:"lv"`
	URL *string `json:"url"`
}

type clHitJSON struct {
	Mob string  `json:"mob"`
	Ab  string  `json:"ab"`
	ID  int     `json:"id"`
	Sc  *string `json:"sc"`
	H   int64   `json:"h"`
	Mx  int64   `json:"mx"`
	Ic  string  `json:"ic"`
	URL *string `json:"url"`
}

type clLevelJSON struct {
	Lv int `json:"lv"`
	N  int `json:"n"`
}

type clClassJSON struct {
	Slug string `json:"slug"`
	Name string `json:"name"`
	Cf   string `json:"cf"`
	Path string `json:"path"`
}

type clData struct {
	Files   []store.CLFile `json:"files"`
	Totals  clTotalsJSON   `json:"totals"`
	Spells  []clSpellJSON  `json:"spells"`
	Zones   []clZoneJSON   `json:"zones"`
	Kills   []clKillJSON   `json:"kills"`
	Hits    []clHitJSON    `json:"hits"`
	Levels  []clLevelJSON  `json:"levels"`
	Classes []clClassJSON  `json:"classes"`
}

type clPage struct {
	Data  string // JSON, "" before any log is imported
	Desc  string
	Total struct {
		Files, Npcs int
		Kills       int64
	}
}

func (s *Server) combatLogsModel(ctx context.Context) (*clData, error) {
	m, err := s.store.CombatLogs(ctx, dungeonSource)
	if err != nil || m == nil {
		return nil, err
	}
	ix, err := s.bestiary(ctx)
	if err != nil {
		return nil, err
	}
	jr, err := s.journal(ctx)
	if err != nil {
		return nil, err
	}
	mobPath := func(name string) *string {
		slug := npcSlug(name)
		_, boss := jr.npcs[slug]
		_, mob := ix.mobs[slug]
		if boss || mob {
			p := npcPath(slug)
			return &p
		}
		return nil
	}
	d := &clData{Files: m.Files, Spells: []clSpellJSON{}, Zones: []clZoneJSON{}, Kills: []clKillJSON{}, Hits: []clHitJSON{}, Levels: []clLevelJSON{}}
	ids := map[int]bool{}
	for _, r := range m.Spells {
		d.Spells = append(d.Spells, clSpellJSON{r.Class, r.Mode, r.SpellID, r.Name, r.Events, r.Amount, r.Crits, r.Low, r.High, dungeonIcon(ix.spellIconName(r.SpellID), "large")})
		if r.SpellID != 0 {
			ids[r.SpellID] = true
		}
	}
	for _, z := range m.Zones {
		d.Zones = append(d.Zones, clZoneJSON{z.Name, z.Npcs, z.Sightings, npcPath("") + "?zone=" + rawurlencode(z.Name)})
	}
	for _, k := range m.Kills {
		d.Kills = append(d.Kills, clKillJSON{k.Name, k.Deaths, k.Level, mobPath(k.Name)})
	}
	for _, h := range m.Hits {
		var sc *string
		if v := bestiarySchool(h.School); v != "" {
			sc = &v
		}
		d.Hits = append(d.Hits, clHitJSON{h.Mob, h.Ability, h.SpellID, sc, h.Hits, h.Max, dungeonIcon(ix.spellIconName(h.SpellID), "large"), mobPath(h.Mob)})
	}
	for _, l := range m.Levels {
		d.Levels = append(d.Levels, clLevelJSON{l.Level, l.N})
	}
	t := m.Totals
	var events int64
	for _, f := range m.Files {
		events += f.Events
	}
	d.Totals = clTotalsJSON{t.Npcs, t.Kills, t.NpcSpells, t.WithHp, t.WithArmor, t.MobLevels, t.Attackers, t.MobHits, t.MobDamage, len(ids), events}
	for _, cf := range profileClassList(dungeonSource) {
		d.Classes = append(d.Classes, clClassJSON{classSlug(cf), className(cf), cf, "/forever/" + classSlug(cf) + "/"})
	}
	return d, nil
}

type clBody struct {
	HasData                bool
	Crumb, Discord, Notice template.HTML
}

func (s *Server) combatLogsPage(w http.ResponseWriter, r *http.Request) {
	ed, ok := s.foreverEdition(w, r)
	if !ok {
		return
	}
	class := r.PathValue("class")
	name := ""
	if class != "" {
		for _, cf := range profileClassList(dungeonSource) {
			if classSlug(cf) == class {
				name = className(cf)
			}
		}
		if name == "" {
			s.notFound(w, r)
			return
		}
	}
	p, err := cached(s, w, r, "skin:combatlogs", func(ctx context.Context) (clPage, error) {
		var p clPage
		d, err := s.combatLogsModel(ctx)
		if err != nil || d == nil {
			return p, err
		}
		p.Data = jsData(d)
		p.Total.Files, p.Total.Npcs, p.Total.Kills = len(d.Files), d.Totals.Npcs, d.Totals.Kills
		return p, nil
	})
	if err != nil {
		s.fail(w, r, err)
		return
	}
	label := seoLabel(ed.Label)
	desc := "Player combat logs from " + label + ": class abilities, mob kills and the hardest hits."
	if p.Data != "" {
		desc = "What " + commas(int64(p.Total.Files)) + " uploaded combat logs from " + label + " show: damage and healing by class and ability, " +
			commas(int64(p.Total.Npcs)) + " mobs measured, " + commas(p.Total.Kills) + " kills and the hardest-hitting mob attacks."
	}
	title := "Combat Logs – " + label + " – WoWCensus"
	initial, crumbLabel := "all", "Overview"
	if class != "" {
		title = name + " Combat Logs – " + label + " – WoWCensus"
		desc = name + " damage, healing and abilities in " + label + ", from players' uploaded combat logs."
		initial, crumbLabel = class, name
	}
	body := clBody{HasData: p.Data != "", Discord: template.HTML(discordLink("Join our Discord")),
		Crumb: template.HTML(`<div class="crumb"><a href="/">Home</a> » <a href="` + esc(edURL(ed, "census")) + `">` + esc(ed.Nav) +
			`</a> » <a href="/forever/combat-logs/">Combat Logs</a> » <span id="crumbCls">` + esc(crumbLabel) + `</span></div>`),
		Notice: noticeHTML("This data may be incomplete", template.HTML("Everything below comes from the combat logs players have uploaded so far, so it covers only the zones, levels and classes those players happened to fight in. "+
			discordLink("Join our Discord")+" to learn how you can contribute your logs and make it more accurate!"))}
	canon := "/forever/combat-logs/"
	if class != "" {
		canon = "/forever/combat-logs/" + class + "/"
	}
	v := view{tmpl: "combat_logs", title: title, desc: desc, canonical: canon, pageKey: "combat-logs", ed: ed, body: body,
		route: map[string]any{"edition": ed.Key, "page": "combat-logs", "base": "/forever/combat-logs/", "initial": initial}}
	if p.Data != "" {
		v.script, v.vars = "combatlogs", map[string]string{"data": p.Data, "asset": AssetVersion}
	}
	s.render(w, r, v)
}
