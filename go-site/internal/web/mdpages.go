package web

// The Markdown copies of the edition pages and the race and class pages (Router.php's .md routes,
// index.php's Accept negotiation). Production renders each from its pre-2008 page (Census.php,
// Talents.php, Guilds.php, Market.php, RaceProfile.php, Profiles.php) through Markdown.php; the
// builders here write the parts of those pages the conversion keeps (it drops scripts, images,
// buttons, navigation, the header and the page controls) and convert them with htmlToMarkdown.

import (
	"context"
	"fmt"
	"math"
	"net/http"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"wowcensus.io/go-site/internal/cache"
	"wowcensus.io/go-site/internal/store"
)

var (
	reMdEditionPage = regexp.MustCompile(`^/(?:([a-z-]+)/)?(index|combos|auctionhouse|guilds|geography|talents|gear)\.md$`)
	reMdProfilePage = regexp.MustCompile(`^/([a-z-]+)/([a-z0-9-]+)/index\.md$`)
	reHasExt        = regexp.MustCompile(`\.[a-z0-9]+$`)
)

type mdTarget struct {
	ed         store.Edition
	page, slug string
}

// markdownTarget resolves a Markdown copy's path, or reports false when the site has none.
func (s *Server) markdownTarget(ctx context.Context, p string) (mdTarget, bool) {
	var dir, page, slug string
	if m := reMdEditionPage.FindStringSubmatch(p); m != nil {
		dir, page = m[1], m[2]
		if dir == "" {
			dir = "forever" // Edition.php source_for_path('/')
		}
	} else if m := reMdProfilePage.FindStringSubmatch(p); m != nil {
		dir, page, slug = m[1], "profile", m[2]
	} else {
		return mdTarget{}, false
	}
	eds, err := s.editions(ctx)
	if err != nil {
		return mdTarget{}, false
	}
	for _, e := range eds {
		if e.Dir != dir {
			continue
		}
		switch page {
		case "talents", "gear":
			if !talentPages[e.Key] {
				return mdTarget{}, false
			}
		case "profile":
			if !talentPages[e.Key] {
				return mdTarget{}, false
			}
			if _, ok := s.profileRoutes(e)["/"+slug]; !ok {
				return mdTarget{}, false
			}
		}
		return mdTarget{e, page, slug}, true
	}
	return mdTarget{}, false
}

// prefersMarkdown is Site.php prefers_markdown(): text/markdown (or text/*) ranked above HTML; */* alone stays HTML.
func prefersMarkdown(accept string) bool {
	md, htm := 0.0, 0.0
	for _, part := range strings.Split(strings.ToLower(accept), ",") {
		bits := strings.Split(part, ";")
		for i := range bits {
			bits[i] = strings.TrimSpace(bits[i])
		}
		weight := 1.0
		for _, param := range bits[1:] {
			if v, ok := strings.CutPrefix(param, "q="); ok && regexp.MustCompile(`^[0-9.]+$`).MatchString(v) {
				weight, _ = strconv.ParseFloat(v, 64)
			}
		}
		switch bits[0] {
		case "text/markdown", "text/*":
			md = math.Max(md, weight)
		case "text/html", "application/xhtml+xml":
			htm = math.Max(htm, weight)
		}
	}
	return md > 0 && md > htm
}

// negotiable reports whether a path may answer with its Markdown copy.
func negotiable(p string) bool { return !reHasExt.MatchString(p) || strings.HasSuffix(p, ".html") }

// markdownFor maps a negotiable page path to its Markdown copy's path.
func markdownFor(p string) string {
	switch {
	case strings.HasSuffix(p, "/"):
		return p + "index.md"
	case strings.HasSuffix(p, ".html"):
		return strings.TrimSuffix(p, ".html") + ".md"
	}
	return p + ".md"
}

// serveMarkdown answers with a Markdown copy; negotiated copies (asked for by Accept on the page's
// own URL) must never be cached by Cloudflare, whose cache ignores Vary.
func (s *Server) serveMarkdown(w http.ResponseWriter, r *http.Request, t mdTarget, negotiated bool) {
	var md string
	load := func(ctx context.Context) (string, error) {
		return s.renderMarkdown(ctx, t)
	}
	if t.slug == "" {
		load = s.storedOr("md:"+t.ed.Key+":"+t.page, load)
	}
	_, err := cache.Get(r.Context(), s.cache, "md:"+t.ed.Key+":"+t.page+":"+t.slug, &md, load)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	h := w.Header()
	h.Set("Content-Type", "text/markdown; charset=utf-8")
	if negotiated {
		h.Set("Vary", "Accept")
		h.Set("Cache-Control", "private, no-store")
		h.Set("Cloudflare-CDN-Cache-Control", "no-store")
	} else {
		h.Set("Cache-Control", "public, max-age=60")
		h.Set("Cloudflare-CDN-Cache-Control", "public, max-age=300")
	}
	if r.Method != http.MethodHead {
		w.Write([]byte(md))
	}
}

func (s *Server) renderMarkdown(ctx context.Context, t mdTarget) (string, error) {
	ed := &t.ed
	switch t.page {
	case "index":
		return s.mdCensus(ctx, ed)
	case "combos":
		return s.mdCombos(ctx, ed)
	case "auctionhouse":
		return s.mdAuctionHouse(ctx, ed)
	case "guilds":
		return s.mdGuilds(ctx, ed)
	case "geography":
		return s.mdGeography(ctx, ed)
	case "talents":
		return s.mdTalents(ctx, ed)
	case "gear":
		return s.mdGear(ctx, ed)
	}
	for _, d := range raceSets[ed.Key] {
		if d.slug() == t.slug {
			return s.mdRace(ctx, ed, d)
		}
	}
	for _, cf := range profileClassList(ed.Key) {
		if classSlug(cf) == t.slug {
			return s.mdClass(ctx, ed, cf)
		}
	}
	return "", store.ErrNotFound
}

// mdDoc is the converted page: its title, description and canonical URL, and the .wrap content.
func mdDoc(title, desc, canonical, wrap string, extra func() string) (string, error) {
	doc := "<!doctype html><html><head><title>" + phpEsc(title) + `</title><meta name="description" content="` + phpEsc(desc) +
		`"><link rel="canonical" href="` + phpEsc(siteOrigin+canonical) + `"></head><body>` + wrap + "</body></html>"
	return htmlToMarkdown(doc, extra)
}

func generatedNote() string {
	return `<div class="itag" style="margin-top:16px;line-height:1.6">Page generated: ` + utcStamp(time.Now()) + `</div>`
}

// ---- shared helpers (Census.php)

type mdEntry struct {
	key string
	n   int64
}

// sortedEntries is sorted_entries(): values descending, ties by key.
func sortedEntries(o *ocount) []mdEntry {
	out := make([]mdEntry, 0, len(o.keys))
	for _, k := range jsKeyOrder(o.keys) {
		out = append(out, mdEntry{k, o.m[k]})
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].n != out[j].n {
			return out[i].n > out[j].n
		}
		return jsLess(out[i].key, out[j].key)
	})
	return out
}

func skybornePlain(race string) string {
	if race == "High Order Skyborne" || race == "Windshaper Skyborne" {
		return "Skyborne"
	}
	return race
}

func barRow(label string, text string) string {
	return `<div class="bar"><div class="bl">` + phpEsc(label) + `</div><div class="bt"><i></i></div><div class="bn">` + phpEsc(text) + `</div></div>`
}

func fixed0(x float64) string { return strconv.Itoa(jsRound(x)) }

func pctFixed1(n, of int64) string {
	if of == 0 {
		return "0.0"
	}
	return fixedStr(float64(n) / float64(of) * 100)
}

func jsNumString(x float64) string { return strconv.FormatFloat(x, 'f', -1, 64) }

func jsIntString(p *int) string {
	if p == nil {
		return "null"
	}
	return strconv.Itoa(*p)
}

// ---- census units (Data.php load_census, merge_census_units)

type mdUnit struct {
	game, realm, faction string
	races, classes       ocount
	combos               ocount
	wAll, wWeek, wDay    ocount
	chars, samples       int64
	zoneChars            int64
	zones                []store.ZoneRow
}

type mdGroup struct {
	faction                string
	races, classes, combos ocount
	wAll, wWeek, wDay      ocount
	chars, samples         int64
}

type mdCensus struct {
	units []*mdUnit
	lastT int64
}

func (s *Server) mdLoadCensus(ctx context.Context, source string) (*mdCensus, error) {
	rr, err := s.store.CensusRollups(ctx, source)
	if err != nil {
		return nil, err
	}
	c := &mdCensus{}
	byGame := map[string]*mdUnit{}
	unit := func(game string) *mdUnit {
		if u := byGame[game]; u != nil {
			return u
		}
		name, fac := splitRealmLabel(strings.TrimPrefix(game, "realm:"))
		if fac == "" {
			fac = "Unknown"
		}
		u := &mdUnit{game: game, realm: name, faction: fac}
		byGame[game] = u
		c.units = append(c.units, u)
		return u
	}
	for _, r := range rr.Combos {
		u := unit(r.CGame)
		u.chars += r.N
		if r.Race != "" {
			u.races.add(r.Race, r.N)
		}
		if r.ClassFile != "" {
			u.classes.add(r.ClassFile, r.N)
		}
		if r.Race != "" && r.ClassFile != "" {
			u.combos.add(r.Race+"\t"+r.ClassFile, r.N)
		}
	}
	for _, r := range rr.RaceWindows {
		u := unit(r.CGame)
		u.wAll.set(r.Race, r.All)
		u.wWeek.set(r.Race, r.Week)
		u.wDay.set(r.Race, r.Day)
	}
	for _, sc := range rr.Scans {
		u := unit(sc.Game)
		u.samples += sc.Samples
		c.lastT = max(c.lastT, sc.Last)
	}
	for _, g := range rr.GuildGames {
		unit(g)
	}
	for _, z := range rr.Zones {
		u := unit(z.CGame)
		u.zoneChars += z.Characters
		u.zones = append(u.zones, z)
	}
	return c, nil
}

func mergeCensusUnits(units []*mdUnit) []*mdGroup {
	var groups []*mdGroup
	by := map[string]*mdGroup{}
	for _, u := range units {
		g := by[u.faction]
		if g == nil {
			g = &mdGroup{faction: u.faction}
			by[u.faction] = g
			groups = append(groups, g)
		}
		g.chars += u.chars
		g.samples += u.samples
		for _, p := range [][2]*ocount{{&g.races, &u.races}, {&g.wAll, &u.wAll}, {&g.wWeek, &u.wWeek}, {&g.wDay, &u.wDay},
			{&g.classes, &u.classes}, {&g.combos, &u.combos}} {
			for _, k := range jsKeyOrder(p[1].keys) {
				p[0].add(k, p[1].m[k])
			}
		}
	}
	rank := func(f string) int {
		switch f {
		case "Alliance":
			return 1
		case "Horde":
			return 2
		}
		return 99
	}
	sort.SliceStable(groups, func(i, j int) bool {
		if a, b := rank(groups[i].faction), rank(groups[j].faction); a != b {
			return a < b
		}
		return groups[i].chars > groups[j].chars
	})
	return groups
}

// editionDims is edition_dims(): realms of the edition's collections and the factions of its census.
func (s *Server) editionDims(ctx context.Context, source string, c *mdCensus) (realms, factions []string, namer realmNamer, err error) {
	games, aliases, namer, err := s.auctionBasics(ctx)
	if err != nil {
		return nil, nil, namer, err
	}
	seen := map[string]bool{}
	for _, g := range games {
		if g.SourceGame != source || !strings.HasPrefix(g.Game, "realm:") {
			continue
		}
		n := reFactionTail.ReplaceAllString(strings.TrimPrefix(canonical(aliases, g.Game), "realm:"), "")
		if !seen[n] {
			seen[n] = true
			realms = append(realms, n)
		}
	}
	sort.Strings(realms)
	facs := map[string]bool{}
	for _, u := range c.units {
		if u.faction != "" && u.faction != "Unknown" {
			facs[u.faction] = true
		}
	}
	for f := range facs {
		factions = append(factions, f)
	}
	sort.Strings(factions)
	return append([]string{"all"}, realms...), append([]string{"all"}, factions...), namer, nil
}

// ---- census (Census.php render_census_html)

func (s *Server) mdCensus(ctx context.Context, ed *store.Edition) (string, error) {
	c, err := s.mdLoadCensus(ctx, ed.Key)
	if err != nil {
		return "", err
	}
	var p censusPage
	if _, err := cache.Get(ctx, s.cache, "skin:census3:"+ed.Key, &p, s.censusModel(*ed)); err != nil {
		return "", err
	}
	var realms []string
	seen := map[string]bool{}
	for _, u := range c.units {
		if !seen[u.realm] {
			seen[u.realm] = true
			realms = append(realms, u.realm)
		}
	}
	sort.Strings(realms)
	views := [][]*mdUnit{c.units}
	if len(c.units) > 0 {
		for _, r := range realms {
			var us []*mdUnit
			for _, u := range c.units {
				if u.realm == r {
					us = append(us, u)
				}
			}
			views = append(views, us)
		}
	}
	var side func(groups []*mdGroup) string
	switch ed.Key {
	case "retail", "classic-progression", "mop-classic", "classic":
		if p.Roles != nil {
			side = func(groups []*mdGroup) string { return mdRoleSplit(p.Roles) + mdRaceCompact(groups) }
		}
	}
	var b strings.Builder
	b.WriteString("<div class=\"wrap\">\n  <main>\n  ")
	for _, us := range views {
		b.WriteString(`<div class="vpane">` + s.mdCensusView(ed, mergeCensusUnits(us), side) + `</div>`)
	}
	b.WriteString("\n  ")
	b.WriteString(`<section class="panel" style="margin-top:20px"><div class="ptitle">Inspected talent builds</div>
    <p>` + commas(p.Coverage.Inspected) + ` nearby players inspected · ` + commas(p.Coverage.WithTalents) + ` with selected talents · ` +
		commas(p.Coverage.Linked) + ` linked to retained census characters</p>
    <p class="hint">` + commas(p.Coverage.Unmatched) + ` unlinked inspections. Nearby inspect samples have their own coverage and do not measure population-wide specialization shares.</p>
    <p class="hint">Latest inspection: ` + phpEsc(inspectTime(p.InspectLastT)) + `</p><a class="game" href="` + phpEsc(pagePath(ed.Dir, "talents")) + `">Explore talents</a></section>`)
	b.WriteString("\n  " + generatedNote() + "\n  </main>\n</div>")
	title, desc := seoLabel(ed.Label)+" Population Census – WoWCensus", seoLabel(ed.Label)+" population census: realm population, faction balance and the race and class mix of characters seen in sampled /who results."
	switch ed.Key {
	case "forever":
		title, desc = "WoW: Forever Population Census – WoWCensus", "WoW: Forever launch census, realms, auctions, and inspected talent builds."
	case "classic-beta":
		title, desc = "WoW: Forever (Beta) Census Archive – WoWCensus", "Archived WoW: Forever beta census, realms, auctions, and inspected talent builds."
	}
	return mdDoc(title, desc, pagePath(ed.Dir, "index"), b.String(), nil)
}

func (s *Server) mdCensusView(ed *store.Edition, groups []*mdGroup, side func([]*mdGroup) string) string {
	var total, samples int64
	for _, g := range groups {
		total += g.chars
		samples += g.samples
	}
	if total == 0 && samples == 0 {
		return `<div class="panel"><p class="hint">No ` + phpEsc(ed.Label) + ` population data is in the current snapshot yet. ` +
			`In game, open the Population tab and press Scan Population (or /ml who), then /reload and rebuild the local site snapshot.</p></div>`
	}
	raceMarkup := func(window string) string {
		dist := func(g *mdGroup) *ocount {
			switch window {
			case "week":
				return &g.wWeek
			case "day":
				return &g.wDay
			}
			return &g.wAll
		}
		var out strings.Builder
		for _, g := range groups {
			for _, e := range sortedEntries(dist(g)) {
				if e.n > 0 {
					out.WriteString(barRow(strings.ToUpper(skybornePlain(e.key)), commas(e.n)))
				}
			}
		}
		if out.Len() == 0 {
			return `<p class="hint">No race observations in this window.</p>`
		}
		return out.String()
	}
	var legend strings.Builder
	for _, g := range groups {
		legend.WriteString(`<span class="key"><i></i>` + phpEsc(g.faction) + `</span>`)
	}
	var bars strings.Builder
	for _, w := range []string{"all", "week", "day"} {
		bars.WriteString(`<div class="race-bars" data-window="` + w + `">` + raceMarkup(w) + `</div>`)
	}
	racePanel := `<div class="panel census race-panel" style="margin-bottom:22px"><div class="race-head"><div><div class="ptitle">Population by race</div>` +
		`<p class="hint" style="margin-top:0">Grouped by faction, most populous first. Windows end at each realm's latest scan.</p></div></div>` +
		`<div class="legend">` + legend.String() + `</div>` + bars.String() + `</div>`
	var classPanels strings.Builder
	for _, g := range groups {
		entries := sortedEntries(&g.classes)
		classPanels.WriteString(`<div class="panel census"><div class="ptitle">Class distribution &mdash; ` + phpEsc(g.faction) + `</div>` +
			`<p class="hint" style="margin-top:0">` + commas(g.chars) + ` characters shown</p>`)
		if len(entries) == 0 {
			classPanels.WriteString(`<p class="hint">No class data yet.</p>`)
		}
		for _, e := range entries {
			classPanels.WriteString(barRow(strings.ToUpper(className(e.key)), commas(e.n)))
		}
		classPanels.WriteString(`</div>`)
	}
	sideHTML := ""
	if side != nil {
		sideHTML = side(groups)
		racePanel = ""
	}
	return s.mdComboCards(ed, groups, sideHTML) + racePanel + `<div class="chartgrid">` + classPanels.String() + `</div>`
}

func (s *Server) mdComboCards(ed *store.Edition, groups []*mdGroup, side string) string {
	racePaths := map[string]string{}
	for _, d := range raceSets[ed.Key] {
		racePaths[d.Race] = "/" + ed.Dir + "/" + d.slug() + "/"
	}
	classes := map[string]bool{}
	if talentPages[ed.Key] {
		for _, cf := range profileClassList(ed.Key) {
			classes[cf] = true
		}
	}
	var blocks []string
	for _, g := range groups {
		var cards strings.Builder
		for i, e := range sortedEntries(&g.combos) {
			if i == 3 {
				break
			}
			race, token, _ := strings.Cut(e.key, "\t")
			cn := className(token)
			icons := ""
			if p, ok := racePaths[race]; ok {
				icons += `<a href="` + phpEsc(p) + `"></a>`
			}
			if classes[token] {
				icons += `<a href="` + phpEsc("/"+ed.Dir+"/"+classSlug(token)+"/") + `"></a>`
			}
			cards.WriteString(`<article class="combocard"><div class="comboicons">` + icons + `</div>` +
				`<div><div class="comboname">` + phpEsc(race) + ` ` + phpEsc(cn) + `</div>` +
				`<div class="combostat">` + commas(e.n) + ` characters &middot; ` + pctFixed1(e.n, g.chars) + `% of ` + phpEsc(g.faction) + `</div></div></article>`)
		}
		if cards.Len() > 0 {
			blocks = append(blocks, `<section class="comboblock"><div class="combofaction">`+phpEsc(g.faction)+`</div>`+cards.String()+`</section>`)
		}
	}
	out := strings.Join(blocks, "")
	if side != "" {
		out = `<div class="combocol">` + out + `</div><div class="sidecol">` + side + `</div>`
	}
	if out == "" {
		return ""
	}
	return `<section class="combos"><div class="ptitle combo-title">Most popular race + class</div><div class="combogrid">` + out + `</div></section>`
}

func mdRoleSplit(r *roleSplitData) string {
	total := r.Tank + r.Healer + r.Damage
	var tiles strings.Builder
	for _, x := range []struct {
		n    int64
		name string
	}{{r.Tank, "Tank"}, {r.Healer, "Healer"}, {r.Damage, "Damage"}} {
		pct := "0"
		if total > 0 {
			pct = fixed0(float64(x.n) / float64(total) * 100)
		}
		tiles.WriteString(`<div class="roletile"><i class="roleicon"></i><div><b>` + pct + `%</b><span>` + x.name + `</span></div></div>`)
	}
	return `<section class="roleblock" aria-label="Role split"><div class="rolehead"><div class="combofaction">Role split</div></div>` +
		`<div class="roletiles">` + tiles.String() + `</div><div class="rolestack"></div></section>`
}

func mdRaceCompact(groups []*mdGroup) string {
	var bars strings.Builder
	for _, w := range []string{"all", "week", "day"} {
		bars.WriteString(`<div class="race-bars rgrid" data-window="` + w + `">`)
		for _, g := range groups {
			d := &g.wAll
			switch w {
			case "week":
				d = &g.wWeek
			case "day":
				d = &g.wDay
			}
			bars.WriteString(`<div class="rcol"><div class="combofaction">` + phpEsc(g.faction) + `</div>`)
			for _, e := range sortedEntries(d) {
				if e.n <= 0 {
					continue
				}
				bars.WriteString(`<div class="rrow"><div class="rlab"><span>` + phpEsc(skybornePlain(e.key)) + `</span><b>` + commas(e.n) +
					`</b></div><div class="rbar"><i></i></div></div>`)
			}
			bars.WriteString(`</div>`)
		}
		bars.WriteString(`</div>`)
	}
	return `<section class="raceblock race-panel" aria-label="Population by race"><div class="rolehead racehead"><div class="combofaction">Population by race</div>` +
		`</div>` + bars.String() + `</section>`
}

// ---- combos: the page body is already the old markup.

func (s *Server) mdCombos(ctx context.Context, ed *store.Edition) (string, error) {
	var body combosBody
	if _, err := cache.Get(ctx, s.cache, "skin:combos:"+ed.Key, &body, s.storedOr("combos:"+ed.Key, s.combosModel(*ed))); err != nil {
		return "", err
	}
	seo := seoLabel(ed.Label)
	return mdDoc(seo+" Race & Class Breakdown – WoWCensus",
		seo+" race and class combinations: how often each race plays each class and which pairings are most and least common in /who results.",
		pagePath(ed.Dir, "combos"), string(body.Body), nil)
}

// ---- talents (Talents.php render_talents_html, talent_markup, Markdown.php talent_summary)

func (s *Server) mdTalentRecords(ctx context.Context, ed *store.Edition) ([]sampleRecord, error) {
	p, err := s.talentPacked(ctx, ed.Key)
	if err != nil {
		return nil, err
	}
	return foreverTalentRecords(p), nil
}

var reAnchorJunk = regexp.MustCompile(`[^a-z0-9]+`)

func treeAnchor(tree string) string {
	return strings.Trim(reAnchorJunk.ReplaceAllString(strings.ToLower(tree), "-"), "-")
}

type mdTalentPick struct {
	cf, name string
	n        int
}

// talentPopularity counts each class's selected talents over the records with readable nodes, most
// popular share first.
func talentPopularity(records []sampleRecord) ([]*mdTalentPick, map[string]int, int) {
	denominators := map[string]int{}
	picks := map[string]*mdTalentPick{}
	var order []*mdTalentPick
	withNodes := 0
	for _, r := range records {
		if len(r.Talents) == 0 {
			continue
		}
		withNodes++
		denominators[r.ClassFile]++
		for _, t := range r.Talents {
			k := r.ClassFile + "\t" + t.Node
			if picks[k] == nil {
				picks[k] = &mdTalentPick{cf: r.ClassFile, name: t.Name}
				order = append(order, picks[k])
			}
			picks[k].n++
		}
	}
	sort.SliceStable(order, func(i, j int) bool {
		a, b := order[i], order[j]
		sa, sb := float64(a.n)/float64(denominators[a.cf]), float64(b.n)/float64(denominators[b.cf])
		if sa != sb {
			return sa > sb
		}
		if a.n != b.n {
			return a.n > b.n
		}
		return jsLess(a.name, b.name)
	})
	return order, denominators, withNodes
}

func (s *Server) mdTalents(ctx context.Context, ed *store.Edition) (string, error) {
	records, err := s.mdTalentRecords(ctx, ed)
	if err != nil {
		return "", err
	}
	classPaths := map[string]string{}
	var tiles strings.Builder
	for _, cf := range profileClassList(ed.Key) {
		p := "/" + ed.Dir + "/" + classSlug(cf) + "/"
		classPaths[cf] = p
		tiles.WriteString(`<a class="chip" href="` + phpEsc(p) + "\">\n      <span>" + phpEsc(className(cf)) + `</span></a>`)
	}
	var content string
	if len(records) == 0 {
		content = `<section class="panel"><p class="hint talent-empty">No inspections available for these filters.</p></section>`
	} else {
		factionSet := map[string]bool{}
		for _, r := range records {
			if r.Faction != "" {
				factionSet[r.Faction] = true
			}
		}
		var factions []string
		for f := range factionSet {
			factions = append(factions, f)
		}
		sort.Strings(factions)
		var dist strings.Builder
		for _, faction := range factions {
			type combo struct {
				key    string
				n      int
				hybrid bool
			}
			var list []*combo
			byKey := map[string]*combo{}
			classTotal := map[string]int{}
			members := 0
			for _, r := range records {
				if r.Faction != faction || r.Classification == "" || r.Classification == "Unknown build" {
					continue
				}
				members++
				classTotal[r.ClassFile]++
				k := r.ClassFile + "\t" + r.Classification
				if byKey[k] == nil {
					byKey[k] = &combo{key: k}
					list = append(list, byKey[k])
				}
				byKey[k].n++
				byKey[k].hybrid = byKey[k].hybrid || r.Hybrid
			}
			sort.SliceStable(list, func(i, j int) bool {
				if list[i].n != list[j].n {
					return list[i].n > list[j].n
				}
				return jsLess(list[i].key, list[j].key)
			})
			var body strings.Builder
			for _, c := range list {
				cf, tree, _ := strings.Cut(c.key, "\t")
				label := phpEsc(className(cf)) + ` · ` + phpEsc(tree)
				if c.hybrid {
					label += " Hybrid"
				}
				if p := classPaths[cf]; p != "" {
					label = `<a href="` + phpEsc(p+"#"+treeAnchor(tree)) + `">` + label + `</a>`
				}
				body.WriteString(`<tr><td class="combo-name">` + label + `</td><td>` + commas(int64(c.n)) + `</td><td>` +
					pctFixed1(int64(c.n), int64(classTotal[cf])) + `%</td></tr>`)
			}
			dist.WriteString(`<section class="panel combo-panel"><div class="ptitle">` + phpEsc(faction) + ` class + build</div>`)
			if members > 0 {
				dist.WriteString(`<div class="tablewrap"><table class="combo-table talent-combo-table"><thead><tr><th class="l">Combination</th><th>Players</th><th>%</th></tr></thead><tbody>` +
					body.String() + `</tbody></table></div>`)
			}
			dist.WriteString(`</section>`)
		}
		content = `<div class="combo-breakdown">` + dist.String() + `</div>`
		picks, den, withNodes := talentPopularity(records)
		if withNodes > 0 {
			var pop strings.Builder
			for _, t := range picks {
				d := den[t.cf]
				pop.WriteString(`<tr><td class="l">` + phpEsc(className(t.cf)) + `</td><td class="l">` + phpEsc(t.name) + `</td><td>` + strconv.Itoa(t.n) + ` / ` +
					strconv.Itoa(d) + ` (` + pctFixed1(int64(t.n), int64(d)) + `%)</td></tr>`)
			}
			content += `<section class="panel talent-section"><div class="ptitle">Selected talent popularity</div><p class="hint" style="margin-top:0">Shares use players with readable nodes in each filtered class. ` +
				strconv.Itoa(len(records)-withNodes) + ` inspected player(s) without readable talent selections excluded.</p><div class="tablewrap"><table class="talent-popularity-table"><thead><tr><th class="l">Class</th><th class="l">Talent</th><th>Players selecting</th></tr></thead><tbody>` +
				pop.String() + `</tbody></table></div></section>`
		}
	}
	wrap := "<div class=\"wrap\">\n    <section class=\"panel\" style=\"margin-bottom:22px\">\n    <div class=\"chips class-chip-links talent-class-chips\" aria-label=\"Class\">" +
		tiles.String() + "</div>\n    \n    </section>\n    <div id=\"talent-content\" data-src=\"/" + ed.Dir + "/data/talents.json\">" + content + "</div>\n    " + generatedNote() + "</div>"
	seo := seoLabel(ed.Label)
	return mdDoc(seo+" Talent Builds & Popular Specs – WoWCensus",
		seo+" talent builds from in-game inspections and last-logout Armory profiles: common builds per class and talent popularity.",
		pagePath(ed.Dir, "talents"), wrap, func() string { return talentSummary(records) })
}

func mdCell(s string) string {
	s = strings.ReplaceAll(s, "|", `\|`)
	s = regexp.MustCompile(`[`+jsWS+`]+`).ReplaceAllString(s, " ")
	return tdTrim(s)
}

func mdClassName(cf string) string {
	switch cf {
	case "DEATHKNIGHT":
		return "Death Knight"
	case "DEMONHUNTER":
		return "Demon Hunter"
	case "":
		return "Unknown class"
	}
	s := []rune(strings.ToLower(cf))
	return strings.ToUpper(string(s[:1])) + string(s[1:])
}

// talentSummary is Markdown.php talent_summary(): the talents page's tables over every record.
func talentSummary(records []sampleRecord) string {
	type group struct {
		key    string
		n      int
		hybrid bool
	}
	var list []*group
	byKey := map[string]*group{}
	classTotals := map[string]int{}
	for _, r := range records {
		c := r.Classification
		if r.Faction == "" || c == "" || c == "Unknown build" || c == "Unresolved" {
			continue
		}
		k := r.Faction + "\t" + r.ClassFile + "\t" + c
		if byKey[k] == nil {
			byKey[k] = &group{key: k}
			list = append(list, byKey[k])
		}
		byKey[k].n++
		byKey[k].hybrid = byKey[k].hybrid || r.Hybrid
		classTotals[r.Faction+"\t"+r.ClassFile]++
	}
	sort.SliceStable(list, func(i, j int) bool {
		if list[i].n != list[j].n {
			return list[i].n > list[j].n
		}
		return jsLess(list[i].key, list[j].key)
	})
	lines := []string{"## Observed talent builds", "",
		"Shares are within the classified inspect sample for each faction and class, not the full character population.",
		"", "| Faction | Class | Build | Players | Share |", "| --- | --- | --- | ---: | ---: |"}
	for _, g := range list {
		parts := strings.SplitN(g.key, "\t", 3)
		build := mdCell(parts[2])
		if g.hybrid {
			build += " Hybrid"
		}
		lines = append(lines, "| "+mdCell(parts[0])+" | "+mdCell(mdClassName(parts[1]))+" | "+build+" | "+strconv.Itoa(g.n)+" | "+
			pctFixed1(int64(g.n), int64(classTotals[parts[0]+"\t"+parts[1]]))+"% |")
	}
	picks, den, _ := talentPopularity(records)
	if len(picks) > 0 {
		lines = append(lines, "", "## Selected talent popularity", "",
			"Shares use inspected players with readable talent selections in each class.", "",
			"| Class | Talent | Players selecting | Share |", "| --- | --- | ---: | ---: |")
		for _, t := range picks {
			d := den[t.cf]
			lines = append(lines, "| "+mdCell(mdClassName(t.cf))+" | "+mdCell(t.name)+" | "+strconv.Itoa(t.n)+" / "+strconv.Itoa(d)+" | "+
				pctFixed1(int64(t.n), int64(d))+"% |")
		}
	}
	return strings.Join(lines, "\n")
}

// ---- gear (Talents.php render_gear_html, gear_markup)

var mdGearGroups = []struct {
	label string
	ids   []int
}{{"Head", []int{1}}, {"Neck", []int{2}}, {"Shoulder", []int{3}}, {"Back", []int{15}}, {"Chest", []int{5}}, {"Wrist", []int{9}},
	{"Hands", []int{10}}, {"Waist", []int{6}}, {"Legs", []int{7}}, {"Feet", []int{8}}, {"Rings", []int{11, 12}},
	{"Trinkets", []int{13, 14}}, {"Main hand", []int{16}}, {"Off hand", []int{17}}, {"Ranged", []int{18}}, {"Shirt", []int{4}},
	{"Tabard", []int{19}}}

func (s *Server) mdGear(ctx context.Context, ed *store.Edition) (string, error) {
	p, err := s.gearPacked(ctx, ed.Key)
	if err != nil {
		return "", err
	}
	records := foreverGearRecords(p)
	lastT := p.LastT
	inspect, armory := gearCounts(p)
	itemBase := "/" + ed.Dir + "/item/"
	type item struct {
		id      int64
		name    string
		players int
	}
	var top, slots strings.Builder
	for _, grp := range mdGearGroups {
		in := map[int]bool{}
		for _, id := range grp.ids {
			in[id] = true
		}
		items := map[int64]*item{}
		var order []*item
		filled, enchanted, runed := 0, 0, 0
		runeCount := map[string]int{}
		var runeOrder []string
		for _, r := range records {
			worn, ench := false, false
			seen := map[int64]bool{}
			seenRune := map[string]bool{}
			for _, g := range r.Gear {
				if !in[g.Slot] {
					continue
				}
				worn = true
				ench = ench || g.Enchant
				if g.Rune != "" && !seenRune[g.Rune] {
					seenRune[g.Rune] = true
					if _, ok := runeCount[g.Rune]; !ok {
						runeOrder = append(runeOrder, g.Rune)
					}
					runeCount[g.Rune]++
				}
				if seen[g.ID] {
					continue
				}
				seen[g.ID] = true
				if items[g.ID] == nil {
					items[g.ID] = &item{id: g.ID, name: g.Name}
					order = append(order, items[g.ID])
				}
				items[g.ID].players++
			}
			if worn {
				filled++
				if ench {
					enchanted++
				}
			}
			if len(seenRune) > 0 {
				runed++
			}
		}
		if filled == 0 {
			continue
		}
		// Season of Discovery: shares are of players with a rune recorded in the slot.
		runeTable := ""
		if runed > 0 {
			sort.SliceStable(runeOrder, func(i, j int) bool {
				a, b := runeOrder[i], runeOrder[j]
				if runeCount[a] != runeCount[b] {
					return runeCount[a] > runeCount[b]
				}
				return jsLess(a, b)
			})
			var rr strings.Builder
			for _, name := range firstN(runeOrder, 10) {
				rr.WriteString(`<tr><td class="l gear-rune">` + phpEsc(name) + `</td><td>` + commas(int64(runeCount[name])) + `</td><td>` +
					pctFixed1(int64(runeCount[name]), int64(runed)) + `%</td></tr>`)
			}
			plural := "s"
			if runed == 1 {
				plural = ""
			}
			runeTable = `<p class="hint gear-rune-hint">Runes · ` + commas(int64(runed)) + ` player` + plural + ` with a rune recorded</p><div class="tablewrap"><table class="gear-table"><thead><tr><th class="l">Rune</th><th>Players</th><th>%</th></tr></thead><tbody>` +
				rr.String() + `</tbody></table></div>`
		}
		sort.SliceStable(order, func(i, j int) bool {
			if order[i].players != order[j].players {
				return order[i].players > order[j].players
			}
			return jsLess(order[i].name, order[j].name)
		})
		best := firstN(order, 10)
		top.WriteString(`<a class="gear-top-item" href="` + phpEsc(itemBase+strconv.FormatInt(best[0].id, 10)) + `"><span class="gear-top-slot">` + phpEsc(grp.label) +
			`</span><span class="gear-top-name">` + phpEsc(best[0].name) + `</span><span class="gear-top-count">` + commas(int64(best[0].players)) + ` players</span></a>`)
		var rows strings.Builder
		for _, it := range best {
			rows.WriteString(`<tr><td class="l"><a href="` + phpEsc(itemBase+strconv.FormatInt(it.id, 10)) + `"><span>` + phpEsc(it.name) + `</span></a></td><td>` +
				commas(int64(it.players)) + `</td><td>` + pctFixed1(int64(it.players), int64(filled)) + `%</td></tr>`)
		}
		plural := "s"
		if len(order) == 1 {
			plural = ""
		}
		slots.WriteString(`<section class="panel gear-slot"><div class="ptitle">` + phpEsc(grp.label) + `</div><p class="hint">` + commas(int64(filled)) + ` of ` +
			commas(int64(len(records))) + ` players with this slot filled · ` + fixed0(100*float64(enchanted)/float64(filled)) + `% enchanted · ` +
			commas(int64(len(order))) + ` distinct item` + plural + `</p><div class="tablewrap"><table class="gear-table"><thead><tr><th class="l">Item</th><th>Players</th><th>%</th></tr></thead><tbody>` +
			rows.String() + `</tbody></table></div>` + runeTable + `</section>`)
	}
	var panel, content string
	if len(records) > 0 {
		summary := commas(inspect) + ` in-game inspections and ` + commas(armory) + ` last-logout Armory profiles after character-level deduplication · latest source record: ` + phpEsc(inspectTime(lastT))
		panel = `<section class="panel gear-top-panel"><div class="ptitle">Most equipped by slot</div><div id="gear-top"><div class="gear-top-grid">` + top.String() +
			`</div></div><p class="hint" style="margin:14px 0 0">` + summary + `</p></section>`
		content = `<div id="gear-content"><div class="gear-grid">` + slots.String() + `</div></div>`
	} else {
		panel = `<section class="panel" style="margin-bottom:22px"><p class="hint gear-summary" style="margin:0">No inspected gear for ` + phpEsc(ed.Label) +
			` yet. Gear is collected during the same inspection as talents and will appear in a future snapshot when available.</p></section>`
	}
	wrap := "<div class=\"wrap\">\n    " + panel + "\n    " + content + "\n    " + generatedNote() + "</div>"
	seo := seoLabel(ed.Label)
	return mdDoc(seo+" Gear: Most Equipped Items – WoWCensus",
		seo+" gear from in-game inspections and last-logout Armory profiles: the most equipped items in every slot for each class and spec.",
		pagePath(ed.Dir, "gear"), wrap, nil)
}

// ---- guilds (Guilds.php render_guild_html)

func (s *Server) mdGuilds(ctx context.Context, ed *store.Edition) (string, error) {
	guilds, err := s.guildsFromCounts(ctx, ed.Key)
	if err != nil {
		return "", err
	}
	header, err := s.store.GuildCensusHeader(ctx, ed.Key)
	if err != nil {
		return "", err
	}
	var rows strings.Builder
	n := 0
	for _, g := range guilds {
		if g.Faction != "Alliance" && g.Faction != "Horde" {
			continue
		}
		n++
		if n > 100 {
			break
		}
		scope := g.Realm
		if scope != "" {
			scope += " · "
		}
		scope += g.Faction
		rows.WriteString(`<tr><td class="rank">` + strconv.Itoa(n) + `</td><td>&lt;` + phpEsc(guildDisplayName(g.Name)) + `&gt;</td><td class="scope">` +
			phpEsc(scope) + `</td><td class="members">` + commas(int64(g.Members)) + `</td></tr>`)
	}
	count := header.Guilds
	if count == 0 {
		count = int64(len(guilds))
	}
	updated := "&mdash;"
	if header.LastT != 0 {
		updated = time.Unix(header.LastT, 0).UTC().Format("2006-01-02")
	}
	tiles := `<div class="tile"><div class="k">Guilds found</div><div class="v">` + commas(count) + `</div><div class="s">distinct realm guilds</div></div>` +
		`<div class="tile"><div class="k">Guilded characters</div><div class="v">` + commas(header.Guilded) + `</div><div class="s">latest known guild</div></div>` +
		`<div class="tile"><div class="k">Surveyed</div><div class="v">` + commas(header.Surveyed) + `</div><div class="s">unique characters</div></div>` +
		`<div class="tile"><div class="k">Updated</div><div class="v">` + updated + `</div><div class="s">largest guilds</div></div>`
	body := `<div class="panel"><p class="hint">No guilded characters were found for this selection yet.</p></div>`
	if rows.Len() > 0 {
		body = `<div class="panel census"><div class="ptitle">Most popular guilds</div>` +
			`<p class="hint" style="margin-top:0">Ranked by unique surveyed characters whose latest recorded guild matches this name.</p>` +
			`<table class="guildtable"><thead><tr><th class="rank">#</th><th>Guild</th><th class="scope">Realm · faction</th>` +
			`<th class="members">Characters</th></tr></thead><tbody>` + rows.String() + `</tbody></table></div>`
	}
	wrap := "<div class=\"wrap\">\n  <section class=\"tiles\">" + tiles + "</section>" + body + "\n  " + generatedNote() + "\n</div>"
	label := seoLabel(ed.Label)
	return mdDoc(label+" Guilds by Realm – WoWCensus",
		label+" guild activity by realm and faction: the guilds with the most characters seen and how large they are, from sampled /who results.",
		pagePath(ed.Dir, "guilds"), wrap, nil)
}

func mdGuildView(snap *guildViewData, namer realmNamer) string {
	var rows strings.Builder
	many := len(snap.Realms) > 1
	for i, g := range firstN(snap.Guilds, 100) {
		var scope []string
		if many {
			if n := namer.name(g.Realm, false); n != "" {
				scope = append(scope, n)
			}
		}
		if g.Faction != "" {
			scope = append(scope, g.Faction)
		}
		rows.WriteString(`<tr><td class="rank">` + strconv.Itoa(i+1) + `</td><td>&lt;` + phpEsc(guildDisplayName(g.Name)) + `&gt;</td><td class="scope">` +
			phpEsc(strings.Join(scope, " · ")) + `</td><td class="members">` + commas(int64(g.Members)) + `</td></tr>`)
	}
	names := make([]string, len(snap.Realms))
	for i, r := range snap.Realms {
		names[i] = namer.name(r, false)
	}
	realmText := strings.Join(names, " · ")
	if realmText == "" {
		realmText = "no realm"
	}
	count := int64(len(snap.Guilds))
	if snap.GuildCount != nil {
		count = int64(*snap.GuildCount)
	}
	updated := "&mdash;"
	if snap.LastT != 0 {
		updated = time.Unix(snap.LastT, 0).UTC().Format("2006-01-02")
	}
	tiles := `<div class="tile"><div class="k">Guilds found</div><div class="v">` + commas(count) + `</div><div class="s">distinct realm guilds</div></div>` +
		`<div class="tile"><div class="k">Guilded characters</div><div class="v">` + commas(snap.Guilded) + `</div><div class="s">latest known guild</div></div>` +
		`<div class="tile"><div class="k">Surveyed</div><div class="v">` + commas(snap.Surveyed) + `</div><div class="s">unique characters</div></div>` +
		`<div class="tile"><div class="k">Updated</div><div class="v">` + updated + `</div><div class="s">` + phpEsc(realmText) + `</div></div>`
	body := `<div class="panel"><p class="hint">No guilded characters were found for this selection yet.</p></div>`
	if rows.Len() > 0 {
		body = `<div class="panel census"><div class="ptitle">Most popular guilds</div>` +
			`<p class="hint" style="margin-top:0">Ranked by unique surveyed characters whose latest recorded guild matches this name.</p>` +
			`<table class="guildtable"><thead><tr><th class="rank">#</th><th>Guild</th><th class="scope">Realm · faction</th>` +
			`<th class="members">Characters</th></tr></thead><tbody>` + rows.String() + `</tbody></table></div>`
	}
	return `<section class="tiles">` + tiles + `</section>` + body
}

// ---- geography (Guilds.php render_geography_html, render_geography_view)

var playStyles = []string{"End game", "Leveling", "Capital", "Starting"}

func (s *Server) mdGeography(ctx context.Context, ed *store.Edition) (string, error) {
	c, err := s.mdLoadCensus(ctx, ed.Key)
	if err != nil {
		return "", err
	}
	realms, factions, _, err := s.editionDims(ctx, ed.Key, c)
	if err != nil {
		return "", err
	}
	var panes strings.Builder
	for _, r := range realms {
		for _, f := range factions {
			var from []*mdUnit
			for _, u := range c.units {
				if (r == "all" || u.realm == r) && (f == "all" || u.faction == f) {
					from = append(from, u)
				}
			}
			panes.WriteString(`<div class="vpane">` + mdGeographyView(geoPaneSnapOf(from, c.lastT)) + `</div>`)
		}
	}
	wrap := "<div class=\"wrap\">\n" + panes.String() + "\n" + generatedNote() + "\n</div>"
	label := seoLabel(ed.Label)
	return mdDoc(label+" Population by Zone – WoWCensus",
		label+" player activity by zone, realm and faction: where characters were last seen, from latest-known locations gathered by /who scans.",
		pagePath(ed.Dir, "geography"), wrap, nil)
}

type geoZoneRow struct {
	name     string
	chars    int64
	levelSum float64
	maxLevel float64
	avgLevel int
}

type geoPaneSnap struct {
	zones []*geoZoneRow // "Unknown" left out, most characters first
	total int64
	lastT int64
}

// geoPaneSnapOf is build_guilds_geography()'s geography view over census units.
func geoPaneSnapOf(from []*mdUnit, lastT int64) *geoPaneSnap {
	byZone := map[string]*geoZoneRow{}
	var zones []*geoZoneRow
	var unitChars int64
	for _, u := range from {
		unitChars += u.zoneChars
		for _, z := range u.zones {
			cur := byZone[z.Zone]
			if cur == nil {
				cur = &geoZoneRow{name: z.Zone}
				byZone[z.Zone] = cur
				zones = append(zones, cur)
			}
			cur.chars += z.Characters
			cur.levelSum += z.AvgLevel * float64(z.Characters)
			cur.maxLevel = math.Max(cur.maxLevel, z.MaxLevel)
		}
	}
	var kept []*geoZoneRow
	for _, z := range zones {
		if z.chars > 0 {
			z.avgLevel = jsRound(z.levelSum / float64(z.chars))
		}
		if z.name != "Unknown" {
			kept = append(kept, z)
		}
	}
	sort.SliceStable(kept, func(i, j int) bool {
		if kept[i].chars != kept[j].chars {
			return kept[i].chars > kept[j].chars
		}
		return jsLess(kept[i].name, kept[j].name)
	})
	g := &geoPaneSnap{zones: kept, total: unitChars, lastT: lastT}
	if g.total == 0 {
		for _, z := range kept {
			g.total += z.chars
		}
	}
	return g
}

func (g *geoPaneSnap) observedMax() float64 {
	m := 0.0
	for _, z := range g.zones {
		m = math.Max(m, z.maxLevel)
	}
	return m
}

// activityHint is Guilds.php activity_hint().
func activityHint(z *geoZoneRow, observedMax float64) string {
	switch {
	case capitals[z.name]:
		return "Capital"
	case z.avgLevel <= 10:
		return "Starting"
	case observedMax > 0 && float64(z.avgLevel) >= observedMax*.88:
		return "End game"
	}
	return "Leveling"
}

func avgLevelText(z *geoZoneRow) string {
	if z.avgLevel == 0 {
		return "&mdash;"
	}
	return strconv.Itoa(z.avgLevel)
}

// mdGeographyView is Guilds.php render_geography_view() (the zone window is ZONE_WINDOW_DAYS, 30).
func mdGeographyView(g *geoPaneSnap) string {
	const win = "last 30 days"
	zones, total := g.zones, g.total
	var max, zoneSum int64
	if len(zones) > 0 {
		max = zones[0].chars
	}
	for _, z := range zones {
		zoneSum += z.chars
	}
	observedMax := g.observedMax()
	pct := func(n, of int64) int {
		if of == 0 {
			return 0
		}
		return jsRound(float64(n) / float64(of) * 100)
	}
	var top5, capital int64
	for i, z := range zones {
		if i < 5 {
			top5 += z.chars
		}
		if capitals[z.name] {
			capital += z.chars
		}
	}
	updated := "&mdash;"
	if g.lastT != 0 {
		updated = time.Unix(g.lastT, 0).UTC().Format("2006-01-02")
	}
	tiles := `<section class="tiles">` +
		`<div class="tile"><div class="k">Characters</div><div class="v">` + commas(total) + `</div><div class="s">unique, ` + win + `</div></div>` +
		`<div class="tile"><div class="k">Locations</div><div class="v">` + commas(int64(len(zones))) + `</div><div class="s">with recent sightings</div></div>` +
		`<div class="tile"><div class="k">Top 5 share</div><div class="v">` + strconv.Itoa(pct(top5, total)) + `%</div><div class="s">location concentration</div></div>` +
		`<div class="tile"><div class="k">Updated</div><div class="v">` + updated + `</div><div class="s">last population sample</div></div></section>`
	if len(zones) == 0 {
		return tiles + `<div class="panel"><p class="hint">No location data is available for this selection yet.</p></div>`
	}
	bar := func(list []*geoZoneRow) string {
		var b strings.Builder
		for _, z := range list {
			w := 0.0
			if max != 0 {
				w = math.Max(.8, float64(z.chars)/float64(max)*100)
			}
			b.WriteString(`<div class="geobar"><div class="name">` + phpEsc(strings.ToUpper(z.name)) + `</div><div class="track"><i style="width:` + fixedStr(w) +
				`%"></i></div><div class="value">` + commas(z.chars) + `</div></div>`)
		}
		return b.String()
	}
	visible := firstN(zones, 50)
	bars := bar(firstN(visible, 15))
	more := ""
	if len(visible) > 15 {
		more = `<details class="geomore"><summary><span class="more-closed">&#8595; See more</span><span class="more-open">&#8593; See less</span></summary>` +
			`<div class="morebars">` + bar(visible[15:]) + `</div></details>`
	}
	var rows strings.Builder
	for _, z := range visible {
		rows.WriteString(`<tr><td>` + phpEsc(z.name) + `</td><td>` + commas(z.chars) + `</td><td>` + pctFixed1(z.chars, total) + `%</td><td>` +
			phpEsc(activityHint(z, observedMax)) + ` · avg ` + avgLevelText(z) + `</td></tr>`)
	}
	styleCounts := map[string]int64{}
	for _, z := range zones {
		styleCounts[activityHint(z, observedMax)] += z.chars
	}
	styleMax := int64(1)
	for _, k := range playStyles {
		if styleCounts[k] > styleMax {
			styleMax = styleCounts[k]
		}
	}
	var styleBars strings.Builder
	for _, k := range playStyles {
		styleBars.WriteString(`<div class="geobar"><div class="name">` + phpEsc(strings.ToUpper(k)) + `</div><div class="track"><i style="width:` +
			fixedStr(float64(styleCounts[k])/float64(styleMax)*100) + `%"></i></div><div class="value">` + strconv.Itoa(pct(styleCounts[k], zoneSum)) + `%</div></div>`)
	}
	top := zones[0]
	signals := `<div class="panel"><div class="ptitle">Play-style mix</div>` +
		`<p class="hint" style="margin-top:0">Recent characters grouped by the kind of location they were last seen in.</p>` +
		`<div class="styles">` + styleBars.String() + `</div>` +
		`<div class="ptitle" style="margin-top:18px">How to read this</div>` +
		`<div class="signal"><b>Strongest cluster</b><span>` + phpEsc(top.name) + ` contains ` + pctFixed1(top.chars, total) + `% of characters in this selection.</span></div>` +
		`<div class="signal"><b>Top-five concentration</b><span>` + strconv.Itoa(pct(top5, total)) +
		`% indicates how much the footprint is concentrated in its five leading locations.</span></div>` +
		`<div class="signal"><b>Capital footprint</b><span>` + strconv.Itoa(pct(capital, total)) + `% were last recorded in recognized capitals.</span></div>` +
		`<div class="signal"><b>Level context</b><span>Average level adds context for each location.</span></div></div>`
	return tiles + `<div class="geogrid"><div><div class="panel census" style="margin-bottom:18px"><div class="ptitle">Where players are &middot; ` + win + `</div>` +
		bars + more + `</div>` +
		`<div class="panel census"><div class="ptitle">Location detail</div><table class="geotable"><thead><tr><th>Location</th><th>Characters</th><th>Share</th><th>Activity</th></tr></thead><tbody>` +
		rows.String() + `</tbody></table></div></div>` + signals + `</div>`
}

// geographyAeroView is Guilds.php render_geography_aero_view() (view=aero panes).
func geographyAeroView(g *geoPaneSnap) string {
	zones := g.zones
	max := int64(1)
	if len(zones) > 0 && zones[0].chars > 1 {
		max = zones[0].chars
	}
	observedMax := g.observedMax()
	updated := "Unknown"
	if g.lastT != 0 {
		updated = time.Unix(g.lastT, 0).UTC().Format("Jan 2, 2006")
	}
	var b strings.Builder
	b.WriteString(`<div class="geo-aero"><div class="geo-aero-metrics">` +
		`<div><span>CHARACTERS LOCATED</span><strong>` + commas(g.total) + `</strong><small>Unique, latest known zone</small></div>` +
		`<div><span>LOCATIONS OBSERVED</span><strong>` + commas(int64(len(zones))) + `</strong><small>Last 30 days</small></div>` +
		`<div><span>LATEST OBSERVATION</span><strong class="geo-aero-metric-name">` + phpEsc(updated) + `</strong><small>Population sample</small></div></div>`)
	if len(zones) == 0 {
		return b.String() + `<p class="geo-aero-note">No location data is available for this selection yet.</p></div>`
	}
	b.WriteString(`<section class="geo-aero-section" aria-label="Most observed locations"><div class="geo-aero-heading"><div><span>THE WORLD'S PULSE</span><h2>Most observed locations</h2></div><small>Top three in this selection</small></div><div class="geo-aero-featured">`)
	ornaments := []string{"✦", "◇", "✧"}
	for i, z := range firstN(zones, 3) {
		n := strconv.Itoa(i + 1)
		b.WriteString(`<article class="geo-aero-feature geo-aero-feature-` + n + `"><div class="geo-aero-feature-top"><span>0` + n + `</span><span>` + phpEsc(activityHint(z, observedMax)) + `</span></div>` +
			`<div class="geo-aero-feature-bottom"><span class="geo-aero-ornament" aria-hidden="true">` + ornaments[i] + `</span><h3>` + phpEsc(z.name) + `</h3><p><strong>` + commas(z.chars) +
			`</strong> characters last seen here <span>·</span> avg. level ` + avgLevelText(z) + `</p></div></article>`)
	}
	b.WriteString(`</div></section><section class="geo-aero-section geo-aero-explorer" aria-label="Location rankings"><div class="geo-aero-heading"><div><span>EXPLORE THE MAP</span><h2>Location rankings</h2></div><small>` +
		commas(int64(len(zones))) + ` places in this selection</small></div><div class="geo-aero-filter" role="group" aria-label="Filter locations by type">`)
	for i, t := range []string{"All locations", "Capital", "End game", "Leveling", "Starting"} {
		pressed := "false"
		if i == 0 {
			pressed = "true"
		}
		b.WriteString(`<button type="button" data-geo-filter="` + phpEsc(t) + `" aria-pressed="` + pressed + `">` + phpEsc(t) + `</button>`)
	}
	b.WriteString(`</div><div class="geo-aero-list-head"><span>LOCATION</span><span>CHARACTERS</span><span>AVG. LEVEL</span></div><div class="geo-aero-list">`)
	for i, z := range firstN(zones, 50) {
		t := activityHint(z, observedMax)
		b.WriteString(`<div class="geo-aero-row" data-geo-type="` + phpEsc(t) + `"><div class="geo-aero-row-title"><span class="geo-aero-row-index">` + fmt.Sprintf("%02d", i+1) +
			`</span><div><strong>` + phpEsc(z.name) + `</strong><small>` + phpEsc(t) + `</small></div></div>` +
			`<div class="geo-aero-row-measure"><span class="geo-aero-row-track"><i style="width:` + fixedStr(float64(z.chars)/float64(max)*100) + `%"></i></span><strong>` +
			commas(z.chars) + `</strong></div><span class="geo-aero-row-level">` + avgLevelText(z) + `</span></div>`)
	}
	b.WriteString(`</div><p class="geo-aero-note"><span aria-hidden="true">ⓘ</span> Each character appears once in its latest known location within this sample window. These counts are not simultaneous players or a live population.</p></section></div>`)
	return b.String()
}

// ---- auction house (Market.php render_market_html)

func bigGold(cop float64) string {
	g := math.Floor(cop / 10000)
	switch {
	case g >= 1e6:
		return fixedStr(g/1e6) + "M g"
	case g >= 1e3:
		return strconv.Itoa(jsRound(g/1e3)) + "k g"
	}
	return commas(int64(g)) + " g"
}

func qtyChange(it *mergedItem) string {
	if !it.hasPrevious {
		return "&mdash;"
	}
	if it.Pq == 0 {
		if it.Q > 0 {
			return "NEW"
		}
		return "0%"
	}
	p := jsRound(float64(it.Q-it.Pq) / float64(it.Pq) * 100)
	if p > 0 {
		return "+" + commas(int64(p)) + "%"
	}
	return commas(int64(p)) + "%"
}

func (s *Server) mdAuctionHouse(ctx context.Context, ed *store.Edition) (string, error) {
	m, snaps, threshold, err := s.marketSnaps(ctx, ed)
	if err != nil {
		return "", err
	}
	retail := ed.Key == "retail"
	base := ""
	if ed.Key == professionSource {
		base = "/forever/item/"
	} else if armorySources[ed.Key] {
		base = "/" + ed.Dir + "/item/"
	}
	link := func(it *mergedItem) string {
		name := phpEsc(itemLabelOf(it.Name))
		if base == "" || it.ID == 0 {
			return name
		}
		return `<a href="` + phpEsc(base+strconv.FormatInt(it.ID, 10)) + `">` + name + `</a>`
	}
	// Realms of the edition's collections, for the empty views' message.
	games, aliases, namer, err := s.auctionBasics(ctx)
	if err != nil {
		return "", err
	}
	var beta []string
	seenBeta := map[string]bool{}
	for _, g := range games {
		if g.SourceGame == ed.Key && strings.HasPrefix(g.Game, "realm:") {
			r := strings.TrimPrefix(canonical(aliases, g.Game), "realm:")
			if !seenBeta[r] {
				seenBeta[r] = true
				beta = append(beta, r)
			}
		}
	}
	var sections strings.Builder
	for i, v := range m.views {
		sum := marketViewSummary(snaps[i], threshold, retail)
		label := ""
		if ed.Key == "classic-progression" {
			label = v.realm
			if v.realm == "all" {
				label = "TBC"
			}
			if v.faction == "all" {
				label += " combined"
			} else {
				label += " " + v.faction
			}
		}
		var realmText string
		if sum.itemCount == 0 {
			var names []string
			for _, n := range beta {
				if (v.realm == "all" || reFactionTail.ReplaceAllString(n, "") == v.realm) && (v.faction == "all" || strings.HasSuffix(n, "-"+v.faction)) {
					names = append(names, namer.name(n, false))
				}
			}
			realmText = strings.Join(names, " · ")
		}
		sections.WriteString(`<div class="vpane">` + mdMarketView(&sum, label, realmText, link) + `</div>`)
	}
	sales, err := s.recentSalesTable(ctx, ed)
	if err != nil {
		return "", err
	}
	recent := ""
	if sales != "" {
		recent = `<section class="panel census mkt"><h2 class="ptitle">Recent Sales</h2><p class="hint">Completed auctions across the edition from Journalator and TSM logs.</p>` + sales + `</section>`
	}
	wrap := "<div class=\"wrap\">\n  " + sections.String() + "\n  " + recent + "\n  " + generatedNote() + "\n</div>"
	seo := seoLabel(ed.Label)
	return mdDoc(seo+" Auction House Prices – WoWCensus",
		seo+" auction house prices: item supply, asking prices, total listed value and recent market changes per realm from regular scans.",
		pagePath(ed.Dir, "auctionhouse"), wrap, nil)
}

type mdCol struct {
	label string
	left  bool
	cell  func(*mergedItem) string
}

func mdTopTable(title, hint string, items []*mergedItem, cols []mdCol) string {
	var head, body strings.Builder
	for _, c := range cols {
		head.WriteString(`<th>` + phpEsc(c.label) + `</th>`)
	}
	for _, it := range items {
		body.WriteString(`<tr>`)
		for _, c := range cols {
			body.WriteString(`<td>` + c.cell(it) + `</td>`)
		}
		body.WriteString(`</tr>`)
	}
	rows := body.String()
	if rows == "" {
		rows = `<tr><td colspan="` + strconv.Itoa(len(cols)) + `">No data.</td></tr>`
	}
	return `<div class="panel census mkt"><div class="ptitle">` + phpEsc(title) + `</div><p class="hint" style="margin-top:0">` + phpEsc(hint) + `</p>` +
		`<table class="mkttable"><thead><tr>` + head.String() + `</tr></thead><tbody>` + rows + `</tbody></table></div>`
}

func mdMarketView(sum *mvSummary, analysisLabel, realmText string, link func(*mergedItem) string) string {
	agg := sum.aggregate
	qty := func(it *mergedItem) string { return commas(it.Q) }
	unit := func(it *mergedItem) string { return phpEsc(moneyPlain(it.Asp)) }
	change := qtyChange
	unitLabel := "Unit"
	if agg {
		unitLabel = "Min unit"
	}
	var catBars strings.Builder
	var catMax int64
	if len(sum.cats) > 0 {
		catMax = sum.cats[0][1].(int64)
	}
	_ = catMax
	for _, c := range sum.cats {
		v := c[1].(int64)
		text := bigGold(float64(v))
		if agg {
			text = commas(v) + " units"
		}
		catBars.WriteString(barRow(strings.ToUpper(c[0].(string)), text))
	}
	catTitle, catHint := "Where the gold sits &mdash; listed value by market", "Quantity listed &times; unit price, summed per market."
	if agg {
		catTitle, catHint = "Where supply sits &mdash; listed quantity by market", "Total units currently listed, summed per market."
	}
	cats := catBars.String()
	if cats == "" {
		cats = `<p class="hint">No market data yet.</p>`
	}
	catPanel := `<div class="panel census" style="margin-bottom:22px"><div class="ptitle">` + catTitle + `</div><p class="hint" style="margin-top:0">` + catHint + `</p>` + cats + `</div>`
	scanned := "&mdash;"
	if sum.updatedAt != "" {
		scanned = phpEsc(string(firstN([]byte(sum.updatedAt), 10)))
	}
	value := `<div class="tile"><div class="k">Listed value</div><div class="v">` + phpEsc(bigGold(float64(sum.totalValue))) + `</div><div class="s">asking prices, not sales</div></div>`
	if agg {
		value = `<div class="tile"><div class="k">Price coverage</div><div class="v">MINIMUM</div><div class="s">aggregate browse summaries</div></div>`
	}
	tiles := `<div class="tile"><div class="k">Items listed</div><div class="v">` + commas(int64(sum.itemCount)) + `</div><div class="s">distinct items seen</div></div>` + value +
		`<div class="tile"><div class="k">Quantity</div><div class="v">` + commas(sum.totalQty) + `</div><div class="s">units on the AH</div></div>` +
		`<div class="tile"><div class="k">Scanned</div><div class="v">` + scanned + `</div></div>`
	qtyTable := mdTopTable("Most listed items", "By quantity sitting on the auction house.", sum.byQty,
		[]mdCol{{"Item", true, link}, {"Qty", false, qty}, {"Change", false, change}, {unitLabel, false, unit}})
	priceTitle, priceHint := "Most expensive items", "Highest unit asking price among items currently listed."
	if agg {
		priceTitle, priceHint = "Highest minimum prices", "Highest minimum asking price in Retail's aggregate summary."
	}
	priceTable := mdTopTable(priceTitle, priceHint, sum.byPrice, []mdCol{{"Item", true, link}, {unitLabel, false, unit}, {"Qty", false, qty}, {"Change", false, change}})
	valueTable := mdTopTable("Deepest markets", "Single items holding the most listed value.", sum.byValue,
		[]mdCol{{"Item", true, link}, {"Listed value", false, func(it *mergedItem) string { return phpEsc(bigGold(float64(it.Mv))) }}, {"Qty", false, qty}, {"Change", false, change}})
	var body string
	if sum.itemCount > 0 {
		body = `<div class="mktgrid">` + qtyTable + priceTable + `</div>` + catPanel
		if !agg {
			body += valueTable
		}
	} else {
		if realmText == "" {
			realmText = "this faction"
		}
		body = `<div class="panel"><p class="hint">No auction scan is in the current snapshot for ` + phpEsc(realmText) +
			` yet. Run /ml scan at the auction house, /reload, then rebuild the local site snapshot.</p></div>`
	}
	joke := ""
	if len(sum.joke) > 0 {
		joke = `<div style="margin-top:22px">` + mdTopTable("Excluded as joke listings",
			"Priced above "+bigGold(sum.jokeThreshold)+" a unit — left out of the totals and lists above.", firstN(sum.joke, 10),
			[]mdCol{{"Item", true, link}, {"Unit", false, unit}, {"Qty", false, qty}, {"Change", false, change}}) + `</div>`
	}
	if analysisLabel != "" && sum.itemCount > 0 {
		var sectors []string
		for _, c := range firstN(sum.cats, 3) {
			sectors = append(sectors, strings.ToLower(c[0].(string))+" at "+bigGold(float64(c[1].(int64))))
		}
		breakouts := ""
		if len(sum.breakouts) > 0 {
			var parts []string
			for _, b := range sum.breakouts {
				parts = append(parts, b.it.Name+" (+"+commas(int64(b.pct))+"%)")
			}
			breakouts = "Supply breakouts: " + phpEsc(strings.Join(parts, ", ")) + ". "
		}
		lead, leadQ := "The leading item", int64(0)
		if len(sum.byQty) > 0 {
			if sum.byQty[0].Name != "" {
				lead = sum.byQty[0].Name
			}
			leadQ = sum.byQty[0].Q
		}
		scannedOn := "date unavailable"
		if sum.updatedAt != "" {
			scannedOn = string(firstN([]byte(sum.updatedAt), 10))
		}
		analysis := `<section class="panel market-analysis"><div class="ptitle">` + phpEsc(analysisLabel) + ` market update</div>` +
			`<p>Scanned ` + phpEsc(scannedOn) + `: The auction house held <strong>` + commas(sum.totalQty) + ` units across ` + commas(int64(sum.itemCount)) +
			` items</strong> with <strong>` + phpEsc(bigGold(float64(sum.totalValue))) + `</strong> in listed asking value. Leading sectors: ` + phpEsc(strings.Join(sectors, ", ")) +
			`. ` + breakouts + phpEsc(lead) + ` topped listed quantity at ` + commas(leadQ) + ` units. ` +
			`These are changes in listed supply, not trading volume or confirmed sales.</p></section>`
		return analysis + body + joke
	}
	return `<section class="tiles">` + tiles + `</section>` + body + joke
}

// ---- race pages (RaceProfile.php render_race_profile over race-template.html)

func (s *Server) mdRaceModel(ctx context.Context, ed *store.Edition) (map[string]raceProfile, error) {
	var model map[string]raceProfile
	_, err := cache.Get(ctx, s.cache, "md:racemodel:"+ed.Key, &model, func(ctx context.Context) (map[string]raceProfile, error) {
		_, model, err := s.storedProfiles(ctx, ed.Key)
		return model, err
	})
	return model, err
}

func (s *Server) mdRace(ctx context.Context, ed *store.Edition, def raceDef) (string, error) {
	model, err := s.mdRaceModel(ctx, ed)
	if err != nil {
		return "", err
	}
	D := model[def.Race]
	modern := isModern(ed.Key)
	label, plural := def.label(), def.Plural
	classes := append([]rpClass(nil), D.Classes...)
	sort.SliceStable(classes, func(i, j int) bool { return classes[i].N > classes[j].N })
	type spec struct {
		cf, s string
		n     int
	}
	var specs []spec
	for _, c := range classes {
		for _, sp := range c.Spec {
			if sp.Key != "Unknown build" && !strings.Contains(sp.Key, "/") {
				specs = append(specs, spec{c.CF, sp.Key, sp.N})
			}
		}
	}
	sort.SliceStable(specs, func(i, j int) bool { return specs[i].n > specs[j].n })
	var tank []spec
	for _, x := range specs {
		if (modern && tankSpecs[x.s]) || (!modern && x.s == "Protection") {
			tank = append(tank, x)
		}
	}
	tankName := func(x spec) string {
		if x.s == "Protection" {
			return "Prot " + className(x.cf)
		}
		return x.s + " " + className(x.cf)
	}
	pct := func(a, b int) string { return strconv.Itoa(pctRound(a, b)) }
	var intro string
	if D.N > 0 {
		intro = phpEsc("Among sampled "+plural+", ") + "<strong>" + phpEsc(className(classes[0].CF)) + "</strong>" + phpEsc(" is the most common class")
		if len(specs) > 0 {
			intro += phpEsc(", with ") + "<strong>" + phpEsc(specs[0].s) + "</strong>" + phpEsc(" leading among identified builds.")
		} else {
			intro += phpEsc(". No identified builds are available in this sample.")
		}
		intro += phpEsc(" " + commas(int64(D.Inspect)) + " builds come from in-game inspections and " + commas(int64(D.Armory)) + " from last-logout Armory profiles.")
	} else {
		intro = phpEsc("No " + label + " sampled builds with readable talents are available in this snapshot.")
	}
	with := " with talents"
	if modern {
		with = " with a known spec"
	}
	tile := func(k, v, sub string) string {
		out := `<div class="tile"><div class="k">` + k + `</div><div class="v">` + v + `</div>`
		if sub != "" {
			out += `<div class="s">` + sub + `</div>`
		}
		return out + `</div>`
	}
	t0v, t0s := "Shaman", "202 of 425 · 48%"
	if len(classes) > 0 {
		t0v, t0s = phpEsc(className(classes[0].CF)), phpEsc(strconv.Itoa(classes[0].N)+" of "+strconv.Itoa(D.N)+" · "+pct(classes[0].N, D.N)+"%")
	}
	t1v, t1s := "Enhancement", "152 players · 36%"
	if len(specs) > 0 {
		t1v, t1s = phpEsc(specs[0].s), phpEsc(strconv.Itoa(specs[0].n)+" players · "+pct(specs[0].n, D.N)+"%")
	}
	t2v, t2s := "None classified", "No Protection build observed"
	if modern {
		t2s = "No tank spec observed"
	}
	if len(tank) > 0 {
		t2v, t2s = tankName(tank[0]), strconv.Itoa(tank[0].n)+" sampled"
		if len(tank) > 1 {
			other := className(tank[1].cf)
			if modern {
				other = tankName(tank[1])
			}
			t2s += " · ahead of " + strconv.Itoa(tank[1].n) + " " + other
		}
		t2v, t2s = phpEsc(t2v), phpEsc(t2s)
	}
	med := "—"
	if D.MedLv != nil {
		med = strconv.Itoa(*D.MedLv)
	}
	tiles := "<div class=\"tiles\">\n  " + tile("Top class", t0v, t0s) + "\n  " + tile("Top spec", t1v, t1s) + "\n  " + tile("Top tank spec", t2v, t2s) +
		"\n  " + tile("Median level", phpEsc(med), "") + "\n</div>"
	row := func(cf, sname string, n, i int, hy bool) string {
		rank, name, small := strconv.Itoa(i+1), sname, className(cf)
		if hy {
			rank, name, small = "~", className(cf), sname
		}
		return `<li><span class="rank">` + rank + "</span>\n    <span class=\"sname\">" + phpEsc(name) + `<small>` + phpEsc(small) + "</small></span>\n    <span class=\"track\"><i></i></span>\n    <span class=\"num\"><b>" +
			strconv.Itoa(n) + `</b><span>` + pct(n, D.N) + `%</span></span></li>`
	}
	var board, hyRows, stripKey, cards strings.Builder
	for i, x := range firstN(specs, 12) {
		board.WriteString(row(x.cf, x.s, x.n, i, false))
	}
	type hyb struct {
		cf string
		n  int
	}
	var hybrids []hyb
	for _, c := range classes {
		h := 0
		for _, sp := range c.Spec {
			if strings.Contains(sp.Key, "/") || sp.Key == "Unknown build" {
				h += sp.N
			}
		}
		if h > 0 {
			hybrids = append(hybrids, hyb{c.CF, h})
		}
	}
	sort.SliceStable(hybrids, func(i, j int) bool { return hybrids[i].n > hybrids[j].n })
	for i, h := range hybrids {
		hyRows.WriteString(row(h.cf, "Hybrid / unknown", h.n, i, true))
	}
	for _, c := range classes {
		stripKey.WriteString(`<span><b>` + phpEsc(className(c.CF)) + `</b> ` + pct(c.N, D.N) + `%</span>`)
		ti := map[string]int{}
		for i, t := range c.Trees {
			if _, ok := ti[t.Tree]; !ok {
				ti[t.Tree] = i
			}
		}
		var pure []kn
		hy := 0
		for _, sp := range c.Spec {
			if !strings.Contains(sp.Key, "/") && sp.Key != "Unknown build" {
				pure = append(pure, sp)
			} else {
				hy += sp.N
			}
		}
		idx := func(k string) int {
			if i, ok := ti[k]; ok {
				return i
			}
			return 99
		}
		sort.SliceStable(pure, func(i, j int) bool {
			if a, b := idx(pure[i].Key), idx(pure[j].Key); a != b {
				return a < b
			}
			return pure[i].N > pure[j].N
		})
		var key strings.Builder
		for _, sp := range pure {
			key.WriteString(`<span><b>` + phpEsc(sp.Key) + `</b> ` + pct(sp.N, c.N) + `%</span>`)
		}
		if hy > 0 {
			key.WriteString(`<span class="kh"><b>Hybrid</b> ` + pct(hy, c.N) + `%</span>`)
		}
		var tr strings.Builder
		for _, t := range c.Trees {
			tr.WriteString(`<div class="tree"><div class="tn">` + phpEsc(t.Tree) + `</div><div class="tv">` + jsNumString(t.Avg) + `</div></div>`)
		}
		var tal strings.Builder
		for _, t := range c.Tal {
			tal.WriteString(`<li><span class="tt"><b>` + phpEsc(t.Name) + "</b>\n      <span class=\"meta\"><span class=\"pips\"></span>" + phpEsc(t.Tree) +
				"</span></span>\n      <span class=\"pick\"><b>" + strconv.Itoa(t.Pct) + `%</b><div class="mini"><i></i></div></span></li>`)
		}
		trees := ""
		if len(c.Trees) > 0 {
			trees = `<p class="lbl">Avg points per tree</p><div class="trees">` + tr.String() + `</div>`
		}
		cards.WriteString(`<article class="card">` + "\n    <div class=\"card-h\"><h4>" + phpEsc(className(c.CF)) + "</h4>\n      <div class=\"cn\"><b>" +
			strconv.Itoa(c.N) + `</b>sampled · ` + pct(c.N, D.N) + "%</div></div>\n    <div class=\"card-b\">\n      <p class=\"lbl\">Spec split</p><div class=\"specbar\"></div><div class=\"speckey\">" +
			key.String() + "</div>\n      " + trees + "\n      <p class=\"lbl\">Most-picked talents</p><ul class=\"tal\">" + tal.String() +
			"</ul>\n    </div>\n    <div class=\"card-f\">Median level " + phpEsc(jsIntString(c.MedLv)) + "</div>\n  </article>")
	}
	hybridPanel := ""
	if !modern {
		hybridPanel = "\n    <section class=\"panel\">\n      <div class=\"ptitle\">Hybrids &amp; unknowns</div>\n      <p style=\"margin:0 0 10px;font-size:18px;color:var(--muted)\">Builds with points split across trees. Counted per class, never folded into a spec above.</p>\n      <ol class=\"board\" id=\"hybrids\">" +
			hyRows.String() + "</ol>\n    </section>"
	}
	wrap := "<div class=\"wrap\">\n\n\n\n\n\n<section class=\"hero slab\">\n  \n  <div>\n    <h2>" + phpEsc(label) + " <span>builds</span></h2>\n    <p>" + intro +
		"</p>\n  </div>\n  <div class=\"bignum\"><b>" + commas(int64(D.N)) + `</b><small>` + phpEsc(plural+with) + "</small></div>\n</section>\n\n" + tiles +
		"\n\n<div class=\"split2\">\n  <section class=\"panel\">\n    <div class=\"ptitle\">Most popular specs</div>\n    <ol class=\"board\" id=\"board\">" + board.String() +
		"</ol>\n  </section>\n  <div style=\"display:flex;flex-direction:column;gap:22px;min-width:0\">\n    <section class=\"panel\">\n      <div class=\"ptitle\">Class mix of the sample</div>\n      <div class=\"strip\" id=\"strip\"></div>\n      <div class=\"strip-key\" id=\"stripkey\">" +
		stripKey.String() + "</div>\n    </section>" + hybridPanel + "\n  </div>\n</div>\n\n<div class=\"secthead\">\n  <h3>Talents by class</h3>\n  <div class=\"chips\" id=\"classchips\" role=\"group\" aria-label=\"Class\"></div>\n</div>\n<div class=\"cards\" id=\"cards\">" +
		cards.String() + "</div>\n\n</div>"
	g := gameLabel(ed)
	return mdDoc(g+" "+label+" Specs & Talents – WoWCensus", label+" class builds in "+g+": popular specs and talents from sampled in-game inspections and last-logout Armory profiles.",
		"/"+ed.Dir+"/"+def.slug()+"/", wrap, nil)
}

// ---- class pages (Profiles.php render_class_profile)

func (s *Server) mdClassModel(ctx context.Context, ed *store.Edition) (map[string]classProfile, error) {
	var model map[string]classProfile
	_, err := cache.Get(ctx, s.cache, "md:classmodel:"+ed.Key, &model, func(ctx context.Context) (map[string]classProfile, error) {
		model, _, err := s.storedProfiles(ctx, ed.Key)
		return model, err
	})
	return model, err
}

func (s *Server) mdClass(ctx context.Context, ed *store.Edition, cf string) (string, error) {
	model, err := s.mdClassModel(ctx, ed)
	if err != nil {
		return "", err
	}
	D := model[cf]
	modern := isModern(ed.Key)
	cn := className(cf)
	plural := cn + "s"
	pct := func(a int) string { return strconv.Itoa(pctRound(a, D.N)) }
	named := func(t profTree) string { return `<strong>` + phpEsc(t.Tree) + `</strong> (` + pct(t.N) + `%)` }
	var intro string
	if D.N == 0 {
		what := "readable talents"
		if modern {
			what = "a recognized specialization"
		}
		intro = "No " + phpEsc(cn) + " sampled builds with " + what + " are available in this snapshot."
	} else {
		ranked := append([]profTree(nil), D.Trees...)
		sort.SliceStable(ranked, func(i, j int) bool { return ranked[i].N > ranked[j].N })
		var others []string
		for _, t := range ranked[1:] {
			if t.N > 0 {
				others = append(others, named(t))
			}
		}
		o := strings.Join(others, " and ")
		if o == "" {
			o = "no other single-tree build"
		}
		intro = "Among sampled " + phpEsc(plural) + ", " + named(ranked[0]) + " is the most common build, followed by " + o + ". " +
			commas(int64(D.Inspect)) + " come from in-game inspections and " + commas(int64(D.Armory)) + " from last-logout Armory profiles."
	}
	var key, columns strings.Builder
	for _, t := range D.Trees {
		key.WriteString(`<span><b>` + phpEsc(t.Tree) + `</b> ` + strconv.Itoa(t.N) + ` · ` + pct(t.N) + `%</span>`)
	}
	if D.Hybrid > 0 {
		key.WriteString(`<span class="kh"><b>Hybrid</b> ` + strconv.Itoa(D.Hybrid) + ` · ` + pct(D.Hybrid) + `%</span>`)
	}
	if D.Unknow > 0 {
		key.WriteString(`<span><b>Unknown</b> ` + strconv.Itoa(D.Unknow) + ` · ` + pct(D.Unknow) + `%</span>`)
	}
	for _, t := range D.Trees {
		var body string
		switch {
		case t.N == 0:
			body = `<p class="colnote">No ` + phpEsc(t.Tree) + ` ` + phpEsc(plural) + ` in this sample.</p>`
		case len(t.Talents) == 0:
			body = `<p class="colnote">No readable talent selections for this spec.</p>`
		default:
			var rows strings.Builder
			for k, x := range t.Talents {
				rows.WriteString(`<li><span class="rank">` + strconv.Itoa(k+1) + `</span><span class="tt"><b>` + phpEsc(x.Name) + `</b></span>` +
					`<span class="pick"><b>` + strconv.Itoa(x.Pct) + `%</b><div class="mini"><i></i></div></span></li>`)
			}
			body = `<ol class="ranks">` + rows.String() + `</ol>`
		}
		foot := "No players classified"
		if t.N > 0 {
			foot = "Median level " + jsIntString(t.MedLv)
		}
		columns.WriteString(`<article class="card speccol"><div class="card-h"><h4>` + phpEsc(t.Tree) + `</h4><div class="cn"><b>` + strconv.Itoa(t.N) + `</b>` + pct(t.N) +
			`%</div></div><div class="card-b">` + body + `</div><div class="card-f">` + foot + `</div></article>`)
	}
	list := profileClassList(ed.Key)
	chips := ""
	if len(list) > 1 {
		var b strings.Builder
		for _, c := range list {
			b.WriteString(`<a class="chip" href="/` + ed.Dir + "/" + classSlug(c) + `/"><span>` + phpEsc(className(c)) + `</span></a>`)
		}
		chips = `<div class="chips class-chip-links" aria-label="Class">` + b.String() + `</div>`
	}
	with := "talents"
	if modern {
		with = "known specs"
	}
	wrap := "<div class=\"wrap\">\n\n" + chips + "\n<section class=\"hero slab class-profile-summary\">\n  \n  <div>\n    <h2>" + phpEsc(cn) + " <span>talents</span></h2>\n    <p>" + intro +
		"</p>\n  </div>\n  <div class=\"bignum\"><b>" + commas(int64(D.N)) + `</b><small>` + phpEsc(plural) + ` with ` + with + "</small></div>\n</section>\n<section class=\"panel split\">\n  <div class=\"ptitle\">Spec split</div>\n  <div class=\"specbar\"></div><div class=\"speckey\">" +
		key.String() + "</div>\n</section>\n<div class=\"speccols\">" + columns.String() + "</div>\n\n</div>"
	g := gameLabel(ed)
	return mdDoc(g+" "+cn+" Talents – WoWCensus", cn+" talents in "+g+" from sampled in-game inspections and last-logout Armory profiles, ranked by how often each build appears.",
		"/"+ed.Dir+"/"+classSlug(cf)+"/", wrap, nil)
}
