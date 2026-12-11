package web

import (
	"context"
	"fmt"
	"html/template"
	"math"
	"net/http"
	"strconv"
	"strings"
	"time"

	"wowcensus.io/go-site/internal/store"
)

type profCard struct {
	Slug, Name, Role, Kind, Icon, Blurb, URL string
}

func professionCards(ed *store.Edition) []profCard {
	var out []profCard
	for _, p := range professionCatalog(ed.Key) {
		out = append(out, profCard{Slug: p.Slug, Name: p.Name, Role: p.Role, Kind: p.Kind, Icon: p.Icon, Blurb: p.Blurb,
			URL: "/" + ed.Dir + "/professions/" + p.Slug})
	}
	return out
}

func cardsJSON(cards []profCard) jobj {
	var o jobj
	for _, c := range cards {
		o = append(o, jkv{c.Slug, jobj{{"name", c.Name}, {"role", c.Role}, {"kind", c.Kind}, {"icon", c.Icon}, {"blurb", c.Blurb}, {"url", c.URL}}})
	}
	return o
}

func scannedJSON(s string) any {
	if s == "" {
		return nil
	}
	return s
}

func pairsJSON(p [][2]string) [][]string {
	out := [][]string{}
	for _, x := range p {
		out = append(out, []string{x[0], x[1]})
	}
	return out
}

// phpNum is PHP's echo of a float: shortest form, no trailing ".0".
func phpNum(x float64) string { return strconv.FormatFloat(x, 'f', -1, 64) }

var professionClassColor = map[string]string{"Hunter": "#abd473", "Paladin": "#f58cba", "Shaman": "#0070de", "Priest": "#ffffff", "Mage": "#69ccf0",
	"Rogue": "#fff569", "Warrior": "#c79c6e", "Warlock": "#9482c9", "Druid": "#ff7d0a", "Death Knight": "#c41f3b",
	"Monk": "#00ff96", "Demon Hunter": "#a330c9", "Evoker": "#33937f"}

var classicPairings = map[string]bool{"Leatherworking + Skinning": true, "Blacksmithing + Mining": true, "Enchanting + Tailoring": true,
	"Alchemy + Herbalism": true, "Engineering + Mining": true}

// censusHTML is the Profession Census section body of pages/professions.php.
func censusHTML(pc *profCensus, cards []profCard, retail bool) template.HTML {
	slugOf := map[string]profCard{}
	for _, c := range cards {
		slugOf[c.Name] = c
	}
	iconOf := func(name string) string {
		if c, ok := slugOf[name]; ok {
			return c.Icon
		}
		return "inv_misc_questionmark"
	}
	ic := func(name string) string {
		return `<span class="ic"><img src="/assets/images/wow/icons/small/` + esc(iconOf(name)) + `.jpg" alt=""></span>`
	}
	link := func(name string) string {
		if c, ok := slugOf[name]; ok {
			return `<a href="` + esc(c.URL) + `">` + esc(name) + `</a>`
		}
		return esc(name)
	}
	bar := func(pct, max float64) string {
		return `<span class="qbar"><i style="width:` + phpNum(phpRound(pct/math.Max(0.1, max)*100, 0)) + `%"></i></span>`
	}
	n := pc.N
	prim, combos := pc.Primaries, pc.Combos
	classicPct, sumW, sumC := 0.0, 0.0, 0
	for _, c := range combos {
		if classicPairings[c.Name] {
			classicPct += c.Pct
		}
	}
	for _, p := range prim {
		sumW += p.Avg * float64(p.Count)
		sumC += p.Count
	}
	avgPrimary := phpRound(sumW/math.Max(1, float64(sumC)), 0)
	freeSlot := pc.PrimaryCounts[1] + pc.PrimaryCounts[0]
	topCombo := "No pairing"
	if len(combos) > 0 {
		topCombo = combos[0].Name
	}
	parts := strings.SplitN(topCombo, " + ", -1)
	topA, topB := parts[0], ""
	if len(parts) > 1 {
		topB = parts[1]
	}
	short := func(s string) string {
		switch s {
		case "Leatherworking":
			return "LW"
		case "Blacksmithing":
			return "BS"
		}
		return s
	}
	var b strings.Builder
	w := func(f string, a ...any) { fmt.Fprintf(&b, f, a...) }
	prim0Name, prim0Pct, prim0Max := "No data", 0.0, 1.0
	if len(prim) > 0 {
		prim0Name, prim0Pct, prim0Max = prim[0].Name, prim[0].Pct, prim[0].Pct
	}
	combo0Pct, combo0Max := 0.0, 1.0
	if len(combos) > 0 {
		combo0Pct, combo0Max = combos[0].Pct, combos[0].Pct
	}
	w("        <div class=\"pc-tallies\">\n")
	w("          <div class=\"pc-tally\"><span class=\"ti\"><img src=\"/assets/images/wow/icons/large/inv_misc_book_09.jpg\" alt=\"\"></span>\n")
	w("            <span class=\"v\">%s</span><span class=\"l\">Characters sampled</span></div>\n", commas(int64(n)))
	w("          <div class=\"pc-tally\"><span class=\"ti\"><img src=\"/assets/images/wow/icons/large/%s.jpg\" alt=\"\"></span>\n", esc(iconOf(prim0Name)))
	w("            <span class=\"v\">%s <small>%s%%</small></span><span class=\"l\">Most learned trade</span></div>\n", esc(prim0Name), phpNum(phpRound(prim0Pct, 0)))
	w("          <div class=\"pc-tally\"><span class=\"ti\"><img src=\"/assets/images/wow/icons/large/%s.jpg\" alt=\"\"></span>\n", esc(iconOf(topA)))
	pairB := ""
	if topB != "" {
		pairB = " &amp; " + esc(short(topB))
	}
	w("            <span class=\"v\">%s%% <small>%s%s</small></span><span class=\"l\">Top pairing</span></div>\n", phpNum(phpRound(combo0Pct, 0)), esc(short(topA)), pairB)
	w("          <div class=\"pc-tally\"><span class=\"ti\"><img src=\"/assets/images/wow/icons/large/inv_misc_note_01.jpg\" alt=\"\"></span>\n")
	w("            <span class=\"v\">%s <small>skill</small></span><span class=\"l\">Average primary</span></div>\n", phpNum(avgPrimary))
	w("        </div>\n\n        <div class=\"pc-cols\">\n")
	w("          <div class=\"ahwin\"><div class=\"wt\">Most Learned<small>share of characters with each trade</small></div>\n")
	w("            <table class=\"ahtable\"><thead><tr><th class=\"rk\">#</th><th>Profession</th><th class=\"num\">Learned by</th><th class=\"num\">Avg Skill</th></tr></thead><tbody>\n")
	for i, p := range prim {
		w("              <tr><td class=\"rk\">%d</td><td class=\"trade\">%s%s</td>\n", i+1, ic(p.Name), link(p.Name))
		w("                <td class=\"num\"><b>%s%%</b>%s</td><td class=\"num\">%s</td></tr>\n", strconv.FormatFloat(p.Pct, 'f', 1, 64), bar(p.Pct, prim0Max), phpNum(phpRound(p.Avg, 0)))
	}
	w("            </tbody></table></div>\n")
	w("          <div class=\"ahwin\"><div class=\"wt\">Common Pairings<small>the two primaries together</small></div>\n")
	w("            <table class=\"ahtable\"><thead><tr><th class=\"rk\">#</th><th>Pairing</th><th class=\"num\">Characters</th></tr></thead><tbody>\n")
	for i, c := range combos {
		if i == 6 {
			break
		}
		pair := strings.Split(c.Name, " + ")
		cell := esc(c.Name)
		if len(pair) == 2 {
			cell = ic(pair[0]) + ic(pair[1]) + "<span>" + esc(pair[0]) + " <em>&amp;</em> " + esc(pair[1]) + "</span>"
		}
		w("              <tr><td class=\"rk\">%d</td>\n                <td class=\"trade pair\">%s</td>\n", i+1, cell)
		w("                <td class=\"num\"><b>%s%%</b>%s</td></tr>\n", strconv.FormatFloat(c.Pct, 'f', 1, 64), bar(c.Pct, combo0Max))
	}
	w("            </tbody></table>\n")
	if retail {
		w("            <div class=\"pc-note\"><b>%s</b> of %s sampled characters have fewer than two recorded primary professions.</div></div>\n", commas(int64(freeSlot)), commas(int64(n)))
	} else {
		w("            <div class=\"pc-note\"><b>%s%%</b> of characters run one of the five classic pairings. Only %s of %s have a free slot.</div></div>\n",
			phpNum(phpRound(classicPct, 0)), commas(int64(freeSlot)), commas(int64(n)))
	}
	w("        </div>\n\n        <div class=\"pc-h\">Secondary Skills</div>\n        <div class=\"pc-secs\">\n")
	for _, p := range pc.Secondaries {
		href := "#"
		if c, ok := slugOf[p.Name]; ok {
			href = c.URL
		}
		w("          <a class=\"pc-sec\" href=\"%s\"><span class=\"si\"><img src=\"/assets/images/wow/icons/small/%s.jpg\" alt=\"\"></span>\n", esc(href), esc(iconOf(p.Name)))
		w("            <div><b>%s</b><span>%s%% have it &middot; avg %s</span></div></a>\n", esc(p.Name), phpNum(phpRound(p.Pct, 0)), phpNum(phpRound(p.Avg, 0)))
	}
	w("        </div>\n\n        <div class=\"pc-h\">Class Favourites</div>\n        <div class=\"pc-classes\">\n")
	for _, c := range pc.Classes {
		color := professionClassColor[c.Class]
		if color == "" {
			color = "#fff"
		}
		w("          <div class=\"pc-cls\"><img src=\"/assets/images/wow/icons/large/classicon_%s.jpg\" alt=\"\">\n", esc(strings.ToLower(strings.ReplaceAll(c.Class, " ", ""))))
		w("            <b style=\"color:%s\">%s</b>\n", color, esc(c.Class))
		for i, t := range c.Top {
			if i == 2 {
				break
			}
			w("            <span>%s <i>%s%%</i></span>\n", esc(t.Name), phpNum(phpRound(t.Pct, 0)))
		}
		w("          </div>\n")
	}
	w("        </div>")
	return template.HTML(b.String())
}

type professionsBody struct {
	Subtitle  string
	Census    template.HTML
	CensusSub string
	Data      map[string]string
}

func (s *Server) professionsBody(ctx context.Context, ed *store.Edition) (professionsBody, error) {
	m, err := s.professionsFor(ctx, ed.Key)
	if err != nil {
		return professionsBody{}, err
	}
	cards := professionCards(ed)
	views := []jobj{}
	for _, v := range m.views {
		var p jobj
		for _, c := range cards {
			d := v.Profs[c.Slug]
			p = append(p, jkv{c.Slug, []int64{int64(d.Items), d.Units, int64(math.Floor(float64(d.Value) / 10000)), int64(d.MatsCount), int64(d.CraftedCount), int64(d.RecipesCount)}})
		}
		views = append(views, jobj{{"realm", v.Realm}, {"faction", v.Faction}, {"scanned", scannedJSON(v.Scanned)}, {"empty", v.Empty}, {"p", p}})
	}
	b := professionsBody{Subtitle: editionSubtitle(ed), Data: map[string]string{
		"data":  jsData(jobj{{"generated", utcStamp(time.Now())}, {"views", views}}),
		"cards": jsData(cardsJSON(cards)),
	}}
	if m.census != nil {
		retail := ed.Key == "retail"
		src := "Forever"
		if retail {
			src = "Retail"
		}
		b.CensusSub = commas(int64(m.census.N)) + " characters sampled from the " + src + " armory"
		if m.census.FetchedTo != nil {
			b.CensusSub += " · " + m.census.FetchedTo.UTC().Format("2 Jan 2006")
		}
		b.Census = censusHTML(m.census, cards, retail)
	}
	return b, nil
}

func (s *Server) professions(w http.ResponseWriter, r *http.Request) {
	ed, err := s.edition(r)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	body, err := cached(s, w, r, "skin:professions:"+ed.Key, s.storedOr("prof:"+ed.Key, func(ctx context.Context) (professionsBody, error) {
		return s.professionsBody(ctx, &ed)
	}))
	if err != nil {
		s.fail(w, r, err)
		return
	}
	s.render(w, r, view{tmpl: "professions", title: seoLabel(ed.Label) + " Professions – WoWCensus",
		desc:    seoLabel(ed.Label) + " professions: auction house supply and asking prices for each trade's materials, crafted goods and recipes.",
		pageKey: "professions", ed: &ed, body: body, script: "professions", vars: body.Data, canonical: "/" + ed.Dir + "/professions"})
}

type professionBody struct {
	Subtitle, Kick string
	Prof           profCard
	Cards          []profCard
	Gathering      bool
	Data           map[string]string
}

func (s *Server) profession(w http.ResponseWriter, r *http.Request) {
	ed, err := s.edition(r)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	slug := r.PathValue("slug")
	var prof *profDef
	for _, p := range professionCatalog(ed.Key) {
		if p.Slug == slug {
			p := p
			prof = &p
		}
	}
	if prof == nil {
		s.notFound(w, r)
		return
	}
	body, err := cached(s, w, r, "skin:profession:"+ed.Key+":"+slug, func(ctx context.Context) (professionBody, error) {
		m, err := s.professionsFor(ctx, ed.Key)
		if err != nil {
			return professionBody{}, err
		}
		cards := professionCards(&ed)
		var card profCard
		for _, c := range cards {
			if c.Slug == slug {
				card = c
			}
		}
		views := []jobj{}
		for _, v := range m.views {
			d := v.Profs[slug]
			views = append(views, jobj{{"realm", v.Realm}, {"faction", v.Faction}, {"scanned", scannedJSON(v.Scanned)}, {"empty", v.Empty || d.Items == 0}, {"p", d}})
		}
		gathering := prof.Role == "Gathering"
		kick := prof.Role + " profession"
		if prof.Role == "Secondary" {
			kick = "Secondary skill"
		}
		return professionBody{Subtitle: editionSubtitle(&ed), Kick: kick, Prof: card, Cards: cards, Gathering: gathering, Data: map[string]string{
			"data":     jsData(jobj{{"generated", utcStamp(time.Now())}, {"views", views}}),
			"realms":   jsData(pairsJSON(m.realms)),
			"factions": jsData(pairsJSON(m.facs)),
			"prof":     jsData(jobj{{"name", prof.Name}, {"gathering", gathering}, {"slug", slug}}),
			"cards":    jsData(cardsJSON(cards)),
			"itemBase": esc("/" + ed.Dir + "/item/"),
		}}, nil
	})
	if err != nil {
		s.fail(w, r, err)
		return
	}
	s.render(w, r, view{tmpl: "profession", title: seoLabel(ed.Label) + " " + prof.Name + " Auction Prices – WoWCensus",
		desc:    seoLabel(ed.Label) + " " + prof.Name + ": auction house supply and asking prices for its materials, crafted goods and recipes.",
		pageKey: "professions", ed: &ed, body: body, script: "profession", vars: body.Data, canonical: "/" + ed.Dir + "/professions/" + prof.Slug})
}
