package web

import (
	"context"
	"encoding/json"
	"fmt"
	"html/template"
	"math"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"wowcensus.io/go-site/internal/store"
)

// allianceRaces is RACE_FACTION's Alliance half, for the scripts' race colours.
var allianceRaces = []string{"Human", "Dwarf", "Night Elf", "Gnome", "Draenei", "Worgen", "Pandaren (Alliance)", "Void Elf",
	"Lightforged Draenei", "Dark Iron Dwarf", "Kul Tiran", "Mechagnome", "High Order Skyborne", "Earthen (Alliance)", "Dracthyr (Alliance)"}

func facKey(f string) string {
	switch f {
	case "Alliance":
		return "A"
	case "Horde":
		return "H"
	}
	return "N"
}

func round1(f float64) float64 { return math.Round(f*10) / 10 }

func share(n, of int64) float64 {
	if of == 0 {
		return 0
	}
	return round1(100 * float64(n) / float64(of))
}

type countPair struct {
	Name string
	N    int64
}

func sortedPairs(m map[string]int64) []countPair {
	out := make([]countPair, 0, len(m))
	for k, v := range m {
		out = append(out, countPair{k, v})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].N > out[j].N || out[i].N == out[j].N && out[i].Name < out[j].Name })
	return out
}

// orderedMap marshals as a JSON object in the given key order (PHP arrays keep insertion order).
type orderedMap []countPair

func (m orderedMap) MarshalJSON() ([]byte, error) {
	var b strings.Builder
	b.WriteByte('{')
	for i, p := range m {
		if i > 0 {
			b.WriteByte(',')
		}
		k, _ := json.Marshal(p.Name)
		b.Write(k)
		b.WriteString(":" + strconv.FormatInt(p.N, 10))
	}
	b.WriteByte('}')
	return []byte(b.String()), nil
}

type namedPct struct {
	Name string
	P    float64
}

// pctMap is an ordered JSON object of percentages.
type pctMap []namedPct

func (m pctMap) MarshalJSON() ([]byte, error) {
	var b strings.Builder
	b.WriteByte('{')
	for i, p := range m {
		if i > 0 {
			b.WriteByte(',')
		}
		k, _ := json.Marshal(p.Name)
		b.Write(k)
		b.WriteString(":" + strconv.FormatFloat(p.P, 'f', -1, 64))
	}
	b.WriteByte('}')
	return []byte(b.String()), nil
}

func pcts(m map[string]int64, of int64) pctMap {
	out := pctMap{}
	for _, p := range sortedPairs(m) {
		out = append(out, namedPct{p.Name, share(p.N, of)})
	}
	return out
}

// orderedStrings marshals key/value pairs as a JSON object in order.
type orderedStrings [][2]string

func (m orderedStrings) MarshalJSON() ([]byte, error) {
	var b strings.Builder
	b.WriteByte('{')
	for i, p := range m {
		if i > 0 {
			b.WriteByte(',')
		}
		k, _ := json.Marshal(p[0])
		v, _ := json.Marshal(p[1])
		b.Write(k)
		b.WriteByte(':')
		b.Write(v)
	}
	b.WriteByte('}')
	return []byte(b.String()), nil
}

// ---------------------------------------------------------------- census

type censusPage struct {
	Subtitle, Stamp, ObservedAt string
	Seen                        template.HTML
	Data                        string
}

func (s *Server) census(w http.ResponseWriter, r *http.Request) {
	ed, err := s.edition(r)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	p, err := cached(s, w, r, "skin:census:"+ed.Key, func(ctx context.Context) (censusPage, error) {
		facets, err := s.store.Facets(ctx, ed.Key)
		if err != nil {
			return censusPage{}, err
		}
		days, err := s.store.Days(ctx, ed.Key)
		if err != nil {
			return censusPage{}, err
		}
		n := map[string]int64{}
		combos := map[string]map[string]int64{"A": {}, "H": {}}
		races := map[string]map[string]int64{"A": {}, "H": {}}
		classes := map[string]map[string]int64{"A": {}, "H": {}}
		for _, f := range facets {
			k := facKey(f.Faction)
			if k == "N" {
				continue
			}
			n[k] += f.N
			if f.Race != "" {
				races[k][f.Race] += f.N
			}
			if f.Class != "" {
				classes[k][f.Class] += f.N
				if f.Race != "" {
					combos[k][f.Race+" "+f.Class] += f.N
				}
			}
		}
		top := map[string][][3]any{}
		race := map[string][][2]any{}
		cls := map[string]orderedMap{}
		for _, k := range []string{"A", "H"} {
			top[k] = [][3]any{}
			for i, c := range sortedPairs(combos[k]) {
				if i == 3 {
					break
				}
				top[k] = append(top[k], [3]any{c.Name, c.N, share(c.N, n[k])})
			}
			race[k] = [][2]any{}
			for _, rc := range sortedPairs(races[k]) {
				race[k] = append(race[k], [2]any{rc.Name, rc.N})
			}
			cls[k] = sortedPairs(classes[k])
		}
		data := map[string]any{"top": top, "race": race, "cls": cls, "n": map[string]int64{"A": n["A"], "H": n["H"]}}
		observed := "—"
		if ed.Newest != nil {
			observed = utcStamp(*ed.Newest)
		}
		return censusPage{Subtitle: editionSubtitle(&ed) + " · POPULATION SURVEY", Stamp: "Page generated: " + utcStamp(time.Now()),
			ObservedAt: observed, Seen: seenHTML(seenActivity(days)), Data: jsData(data)}, nil
	})
	if err != nil {
		s.fail(w, r, err)
		return
	}
	s.render(w, r, view{tmpl: "census", title: ed.Label + " Population Census – WoWCensus", pageKey: "census", ed: &ed, body: p,
		script: "census", vars: map[string]string{"data": p.Data}})
}

// ---------------------------------------------------------------- realms

var realmTypeRe = regexp.MustCompile(`(RP-PvP|RP|PvP|PvE)$`)

type realmRow struct {
	ID          string   `json:"id"`
	Name        string   `json:"name"`
	DisplayName string   `json:"displayName"`
	RealmType   *string  `json:"realmType"`
	GroupRegion *string  `json:"groupRegion"`
	Region      *string  `json:"region"`
	Known       bool     `json:"known"`
	PvP         bool     `json:"pvp"`
	Seen        int64    `json:"seen"`
	D7          int64    `json:"d7"`
	D24         int64    `json:"d24"`
	A           int64    `json:"A"`
	H           *int64   `json:"H"`
	Top         string   `json:"top"`
	TopA        [][3]any `json:"topA"`
	TopH        [][3]any `json:"topH"`
	Cls         pctMap   `json:"cls"`
	ClsA        *pctMap  `json:"clsA"`
	ClsH        *pctMap  `json:"clsH"`
	Race        pctMap   `json:"race"`
	Homes       []any    `json:"homes"`
	Members     []string `json:"members"`
	Aliases     []string `json:"aliases"`
	Path        string   `json:"path"`
}

type facAgg struct {
	chars                  int64
	classes, races, combos map[string]int64
}

func strp(s string) *string { return &s }

// realmRows folds an edition's facets into Realm Viewer rows: one per realm, or for Forever (which has
// no player-visible realms) one per region and realm type.
func realmRows(ed *store.Edition, facets []store.Facet) []*realmRow {
	group := ed.Key == "forever"
	rows := map[string]*realmRow{}
	facs := map[string]map[string]*facAgg{}
	aliases := map[string]map[string]bool{}
	for _, f := range facets {
		if f.Realm == "" {
			continue
		}
		region := strings.ToUpper(f.Region)
		var id, name string
		var rtype *string
		if group {
			t := realmTypeRe.FindString(f.Realm)
			if t == "" || region == "" {
				continue
			}
			id, name, rtype = f.Region+":"+t, region+" "+t, strp(t)
		} else {
			id, name = f.Region+":"+f.Realm, f.Realm
		}
		row := rows[id]
		if row == nil {
			row = &realmRow{ID: id, Name: name, DisplayName: name, RealmType: rtype, Known: region != "", Aliases: []string{},
				Path: realmPath(ed, f.Region, name, rtype)}
			if region != "" {
				row.GroupRegion = strp(region)
				if !group {
					row.Region = strp(region)
				}
			}
			rows[id], facs[id], aliases[id] = row, map[string]*facAgg{}, map[string]bool{}
		}
		if group {
			aliases[id][f.Region+":"+f.Realm] = true
		}
		row.Seen += f.N
		row.D7 += f.Week
		row.D24 += f.Day
		k := facKey(f.Faction)
		if k == "N" {
			continue
		}
		fa := facs[id][k]
		if fa == nil {
			fa = &facAgg{classes: map[string]int64{}, races: map[string]int64{}, combos: map[string]int64{}}
			facs[id][k] = fa
		}
		fa.chars += f.N
		if f.Class != "" {
			fa.classes[f.Class] += f.N
		}
		if f.Race != "" {
			fa.races[f.Race] += f.N
			if f.Class != "" {
				fa.combos[f.Race+" "+f.Class] += f.N
			}
		}
	}
	topList := func(fa *facAgg) [][3]any {
		out := [][3]any{}
		for i, c := range sortedPairs(fa.combos) {
			if i == 3 {
				break
			}
			out = append(out, [3]any{c.Name, c.N, share(c.N, fa.chars)})
		}
		return out
	}
	out := make([]*realmRow, 0, len(rows))
	for id, row := range rows {
		classes, races := map[string]int64{}, map[string]int64{}
		for _, fa := range facs[id] {
			for c, n := range fa.classes {
				classes[c] += n
			}
			for rc, n := range fa.races {
				races[rc] += n
			}
		}
		if p := sortedPairs(classes); len(p) > 0 {
			row.Top = p[0].Name
		}
		row.Cls, row.Race = pcts(classes, row.Seen), pcts(races, row.Seen)
		row.TopA = [][3]any{}
		if a := facs[id]["A"]; a != nil {
			m := pcts(a.classes, a.chars)
			row.A, row.TopA, row.ClsA = a.chars, topList(a), &m
		}
		if h := facs[id]["H"]; h != nil {
			m := pcts(h.classes, h.chars)
			row.H, row.TopH, row.ClsH = &h.chars, topList(h), &m
		}
		for a := range aliases[id] {
			row.Aliases = append(row.Aliases, a)
		}
		sort.Strings(row.Aliases)
		out = append(out, row)
	}
	sort.Slice(out, func(i, j int) bool {
		return out[i].Seen > out[j].Seen || out[i].Seen == out[j].Seen && out[i].ID < out[j].ID
	})
	return out
}

var slugRe = regexp.MustCompile(`[^a-z0-9]+`)

func slug(s string) string {
	return strings.Trim(slugRe.ReplaceAllString(strings.ToLower(s), "-"), "-")
}

func realmPath(ed *store.Edition, region, name string, rtype *string) string {
	if region == "" {
		region = "-"
	}
	if rtype != nil {
		name = *rtype
	}
	return "/" + ed.Dir + "/realms/" + region + "/" + slug(name)
}

type realmsPage struct {
	One                                         bool
	OneName, OneSubtitle, ListSubtitle, Stamp   string
	PvPNotice                                   template.HTML
	Count, Enough, Seen, Week                   int64
	CountLabel, BusiestLabel, Busiest           string
	BusiestPct                                  float64
	Scanned, ListTitle, ListSub, Unit, Footnote string
	DetailTitle                                 string
	Picker                                      template.HTML
	Connected                                   bool
}

func (s *Server) realms(w http.ResponseWriter, r *http.Request) {
	ed, err := s.edition(r)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	rows, err := cached(s, w, r, "skin:realms:"+ed.Key, func(ctx context.Context) ([]*realmRow, error) {
		facets, err := s.store.Facets(ctx, ed.Key)
		if err != nil {
			return nil, err
		}
		return realmRows(&ed, facets), nil
	})
	if err != nil {
		s.fail(w, r, err)
		return
	}
	if len(rows) == 0 {
		s.fail(w, r, store.ErrNotFound)
		return
	}
	group := ed.Key == "forever"
	sub := editionSubtitle(&ed)
	p := realmsPage{Scanned: "—"}
	if ed.Newest != nil {
		p.Scanned = ed.Newest.UTC().Format("Jan 2, 2006")
	}
	p.Stamp = "Scanned: " + p.Scanned + " · Page generated: " + utcStamp(time.Now())
	only := "null"
	var one *realmRow
	if sl := r.PathValue("slug"); sl != "" {
		want := "/" + ed.Dir + "/realms/" + r.PathValue("region") + "/" + sl
		for _, row := range rows {
			if row.Path == want {
				one = row
			}
		}
		if one == nil {
			s.fail(w, r, store.ErrNotFound)
			return
		}
		p.One, p.OneName = true, one.DisplayName
		if !group && one.Region != nil {
			p.OneName += " (" + *one.Region + ")"
		}
		p.OneSubtitle = sub + " · REALM POPULATION"
		if group {
			p.OneSubtitle = sub + " · REGION / TYPE GROUP"
		}
		only = jsData(one.ID)
	}
	var busiest *realmRow
	for _, row := range rows {
		p.Seen += row.Seen
		p.Week += row.D7
		if row.Seen >= 20 {
			p.Enough++
		}
		if busiest == nil || row.Seen > busiest.Seen {
			busiest = row
		}
	}
	p.Count = int64(len(rows))
	p.Busiest = busiest.DisplayName
	if !group && busiest.Region != nil {
		p.Busiest += " (" + *busiest.Region + ")"
	}
	p.BusiestPct = share(busiest.Seen, p.Seen)
	if group {
		p.ListSubtitle, p.CountLabel, p.BusiestLabel = sub+" · POPULATION BY REGION AND TYPE", "Region / type groups", "Largest group"
		p.ListTitle, p.ListSub, p.Unit, p.DetailTitle = "Region / Type Groups", "Click a group to view its details", "Region / Type", "Group Details"
		p.Footnote = "Forever has no player-visible realms. Collector buckets are combined by region and realm type. Counts are characters seen by scans, not players online."
		p.Picker = `<select class="realm-pick" id="pick" aria-label="Choose group"></select>`
		if one == nil || strings.Contains(*one.RealmType, "PvP") {
			which, rough := "the PvP and RP-PvP groups below", "PvE and RP groups are not affected."
			if one != nil {
				which, rough = "the numbers for this group", "Treat them as a rough guide."
			}
			p.PvPNotice = template.HTML("Due to faction imbalance, we may not be able to collect accurate data on PvP realms at this time, so " + which +
				" may be incomplete or out of date. " + rough + " " + discordLink("Join our Discord") + " to learn how you can contribute and help make it more accurate!")
		}
	} else {
		p.ListSubtitle, p.CountLabel, p.BusiestLabel = sub+" · POPULATION BY REALM", "Realms scanned", "Busiest realm"
		p.ListTitle, p.ListSub, p.Unit, p.DetailTitle = "Realm List", "Click a realm to view its details", "Realm", "Realm Details"
		p.Footnote = "These are characters seen by scans, not players online. Each character counts once, under its home realm, so players seen through a connected realm count on their own realm. Realms with fewer than 20 characters seen are listed but not ranked."
		p.Picker = `<select class="realm-pick" id="pick" aria-label="Choose realm"></select>`
	}
	title := "Realm Viewer"
	if one != nil {
		title = p.OneName
	}
	s.render(w, r, view{tmpl: "realms", title: ed.Label + " " + title + " – WoWCensus", pageKey: "realms", ed: &ed, body: p,
		script: "realms", vars: map[string]string{"data": jsData(rows), "allianceRaces": jsData(allianceRaces),
			"groupForever": strconv.FormatBool(group), "only": only}})
}

// ---------------------------------------------------------------- guilds

var realmPalette = []string{"#c9a050", "#8a5ac8", "#3aa060", "#4a8ad0", "#d0603a", "#3ab0b0", "#b04a8a", "#8aa030", "#a07050", "#6a6ad0"}

// guildGroup is the realm a guild is listed under on the Guilds page.
func guildGroup(ed *store.Edition, g store.Guild) string {
	if ed.Key == "forever" {
		if t := realmTypeRe.FindString(g.Realm); t != "" && g.Region != "" {
			return strings.ToUpper(g.Region) + " " + t
		}
	}
	if g.Region != "" {
		return g.Realm + " (" + strings.ToUpper(g.Region) + ")"
	}
	return g.Realm
}

func guildID(g store.Guild) string {
	seg := func(s string) string {
		if s == "" {
			return "-"
		}
		return url.PathEscape(s)
	}
	return seg(g.Region) + "/" + seg(g.Realm) + "/" + seg(g.Name)
}

type guildsPage struct {
	Subtitle, Stamp, Updated      string
	GuildCount, Guilded, Surveyed int64
	InGuild                       float64
	Raw, RealmNames, RealmColors  string
}

func (s *Server) guilds(w http.ResponseWriter, r *http.Request) {
	ed, err := s.edition(r)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	p, err := cached(s, w, r, "skin:guilds:"+ed.Key, func(ctx context.Context) (guildsPage, error) {
		gs, err := s.store.Guilds(ctx, ed.Key, 1000000)
		if err != nil {
			return guildsPage{}, err
		}
		p := guildsPage{Subtitle: editionSubtitle(&ed), Surveyed: ed.Characters, GuildCount: int64(len(gs)), Updated: "—"}
		groupSize := map[string]int64{}
		var newest time.Time
		for _, g := range gs {
			p.Guilded += g.Members
			groupSize[guildGroup(&ed, g)] += g.Members
			if g.LastSeen != nil && g.LastSeen.After(newest) {
				newest = *g.LastSeen
			}
		}
		if !newest.IsZero() {
			p.Updated = newest.UTC().Format("2006-01-02")
		}
		p.InGuild = share(p.Guilded, p.Surveyed)
		p.Stamp = "Updated: " + p.Updated + " · Page generated: " + utcStamp(time.Now())
		keys := map[string]string{}
		names, colors := orderedStrings{}, orderedStrings{}
		for i, g := range sortedPairs(groupSize) {
			k := "r" + strconv.Itoa(i)
			keys[g.Name] = k
			names = append(names, [2]string{k, g.Name})
			colors = append(colors, [2]string{k, realmPalette[i%len(realmPalette)]})
		}
		// The overall top 100, then each realm and faction's top 25.
		perGroup := map[string]int{}
		var lines []string
		for i, g := range gs {
			fk := facKey(g.Faction)
			if fk == "N" {
				continue
			}
			key := keys[guildGroup(&ed, g)]
			if i >= 100 && perGroup[key+fk] >= 25 {
				continue
			}
			perGroup[key+fk]++
			name := strings.NewReplacer("|", "¦", "\n", " ").Replace(g.Name)
			lines = append(lines, fmt.Sprintf("%s|%s|%s|%d|%s|%d", name, key, fk, g.Members, guildID(g), i+1))
		}
		p.Raw, p.RealmNames, p.RealmColors = jsData(strings.Join(lines, "\n")), jsData(names), jsData(colors)
		return p, nil
	})
	if err != nil {
		s.fail(w, r, err)
		return
	}
	s.render(w, r, view{tmpl: "guilds", title: ed.Label + " Guilds – WoWCensus", pageKey: "guilds", ed: &ed, body: p, script: "guilds",
		vars: map[string]string{"raw": p.Raw, "guildBase": jsData("/" + ed.Dir + "/guild/"), "realmNames": p.RealmNames, "realmColors": p.RealmColors}})
}

type guildPage struct {
	Name, Faction, Subtitle, Stamp, AvgLevel, FirstSeen, LastSeen string
	Members                                                       int64
	MaxLevel                                                      int
}

func (s *Server) guild(w http.ResponseWriter, r *http.Request) {
	ed, err := s.edition(r)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	un := func(v string) string {
		if v == "-" {
			return ""
		}
		return v
	}
	region, realm, name := un(r.PathValue("region")), un(r.PathValue("realm")), r.PathValue("guild")
	type roster struct {
		Guild   store.Guild
		Members []store.Character
	}
	ro, err := cached(s, w, r, "skin:guild:"+ed.Key+":"+region+":"+realm+":"+name, func(ctx context.Context) (roster, error) {
		g, m, err := s.store.GuildRoster(ctx, ed.Key, region, realm, name)
		return roster{g, m}, err
	})
	if err != nil {
		s.fail(w, r, err)
		return
	}
	g := ro.Guild
	members := [][]any{}
	classes, races, bands := map[string]int64{}, map[string]int64{}, map[string]int64{}
	var first time.Time
	var levelSum, levelN int
	for _, c := range ro.Members {
		var lvl, race, cls, seen any
		if c.Level > 0 {
			lvl = c.Level
			levelSum += c.Level
			levelN++
			lo := c.Level / 10 * 10
			bands[fmt.Sprintf("%d–%d", max(lo, 1), lo+9)]++
		}
		if c.Race != "" {
			race = c.Race
			races[c.Race]++
		}
		if c.Class != "" {
			cls = c.Class
			classes[c.Class]++
		}
		if c.LastSeen != nil {
			seen = c.LastSeen.UTC().Format("2006-01-02")
		}
		if c.FirstSeen != nil && (first.IsZero() || c.FirstSeen.Before(first)) {
			first = *c.FirstSeen
		}
		members = append(members, []any{c.Name, lvl, race, cls, nil, seen, fmt.Sprintf("/%s/character/%d", ed.Dir, c.ID)})
	}
	bandList := sortedPairs(bands)
	sort.Slice(bandList, func(i, j int) bool { return bandKey(bandList[i].Name) > bandKey(bandList[j].Name) })
	p := guildPage{Name: g.Name, Faction: g.Faction, Members: int64(len(ro.Members)), MaxLevel: g.MaxLevel, FirstSeen: "—", LastSeen: "—", AvgLevel: "—"}
	if levelN > 0 {
		p.AvgLevel = strconv.FormatFloat(round1(float64(levelSum)/float64(levelN)), 'f', -1, 64)
	}
	if !first.IsZero() {
		p.FirstSeen = first.UTC().Format("Jan 2, 2006")
	}
	if g.LastSeen != nil {
		p.LastSeen = g.LastSeen.UTC().Format("2006-01-02")
	}
	p.Subtitle = editionSubtitle(&ed) + " · " + strings.ToUpper(g.Faction)
	p.Stamp = "Last seen: " + p.LastSeen + " · Page generated: " + utcStamp(time.Now())
	s.render(w, r, view{tmpl: "guild", title: "<" + g.Name + "> – " + ed.Label + " Guild – WoWCensus", pageKey: "guilds", ed: &ed, body: p,
		script: "guild", vars: map[string]string{"members": jsData(members), "classes": jsData(orderedMap(sortedPairs(classes))),
			"races": jsData(orderedMap(sortedPairs(races))), "bands": jsData(orderedMap(bandList)), "specs": "[]", "armorySpecs": "false",
			"classColor": jsData(classColors), "allianceRaces": jsData(allianceRaces)}})
}

func bandKey(b string) int {
	n, _ := strconv.Atoi(strings.SplitN(b, "–", 2)[0])
	return n
}

// ---------------------------------------------------------------- characters

type cell struct {
	Text, Href, Color string
	Num               bool
}

type searchPage struct {
	Title, Subtitle, Sub, Q, Placeholder string
	Cols                                 [][2]any
	Rows                                 [][]cell
}

func (s *Server) characterSearch(w http.ResponseWriter, r *http.Request) {
	ed, err := s.edition(r)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	q := strings.TrimSpace(r.URL.Query().Get("q"))
	p := searchPage{Title: "Characters", Subtitle: editionSubtitle(&ed) + " · CHARACTER SEARCH", Sub: "Name starts with…", Q: q,
		Placeholder: "Find a character…", Cols: [][2]any{{"Name", false}, {"Level", true}, {"Race", false}, {"Class", false},
			{"Guild", false}, {"Realm", false}, {"Last Seen", false}}}
	if len([]rune(q)) >= 2 {
		hits, err := s.store.SearchCharacters(r.Context(), ed.Key, q, 100)
		if err != nil {
			s.fail(w, r, err)
			return
		}
		for _, c := range hits {
			guild := cell{Text: "—"}
			if c.Guild != "" {
				guild = cell{Text: "<" + c.Guild + ">", Href: guildURL(ed.Dir, c.Region, c.Realm, c.Guild)}
			}
			seen := "—"
			if c.LastSeen != nil {
				seen = c.LastSeen.UTC().Format("2006-01-02")
			}
			p.Rows = append(p.Rows, []cell{{Text: c.Name, Href: fmt.Sprintf("/%s/character/%d", ed.Dir, c.ID)}, {Text: levelText(c.Level), Num: true},
				{Text: orDash(c.Race)}, {Text: orDash(c.Class), Color: classColors[c.Class]}, guild, {Text: realmText(c.Region, c.Realm)}, {Text: seen}})
		}
	}
	s.render(w, r, view{tmpl: "search", title: ed.Label + " Characters – WoWCensus", pageKey: "characters", ed: &ed, body: p})
}

func levelText(l int) string {
	if l <= 0 {
		return "—"
	}
	return strconv.Itoa(l)
}

func orDash(s string) string {
	if s == "" {
		return "—"
	}
	return s
}

func realmText(region, realm string) string {
	if region == "" {
		return orDash(realm)
	}
	return realm + " (" + strings.ToUpper(region) + ")"
}

type characterPage struct {
	Name, Kicker, Level, Race, Class, ClassColor, ClassIcon string
	Guild, GuildURL, Realm, Faction, FacKey                 string
	Sightings                                               int64
	FirstSeen, LastSeen, LastAgo                            string
}

func (s *Server) character(w http.ResponseWriter, r *http.Request) {
	ed, err := s.edition(r)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		s.fail(w, r, store.ErrNotFound)
		return
	}
	c, err := cached(s, w, r, fmt.Sprintf("char:%d", id), func(ctx context.Context) (store.Character, error) {
		return s.store.Character(ctx, id)
	})
	if err != nil {
		s.fail(w, r, err)
		return
	}
	if c.Edition != ed.Key {
		s.fail(w, r, store.ErrNotFound)
		return
	}
	icon := strings.ReplaceAll(strings.ToLower(c.Class), " ", "-")
	if icon == "" {
		icon = "warrior"
	}
	p := characterPage{Name: c.Name, Level: levelText(c.Level), Race: orDash(c.Race), Class: orDash(c.Class), ClassColor: classColors[c.Class],
		ClassIcon: "/wow2008/class-icons/" + icon + ".png", Guild: c.Guild, Realm: realmText(c.Region, c.Realm), Faction: orDash(c.Faction),
		FacKey: facKey(c.Faction), Sightings: int64(c.SeenCount), FirstSeen: "—", LastSeen: "—", LastAgo: "latest census sighting"}
	if p.ClassColor == "" {
		p.ClassColor = "#ffd75a"
	}
	if c.Guild != "" {
		p.GuildURL = guildURL(ed.Dir, c.Region, c.Realm, c.Guild)
	}
	p.Kicker = strings.Join(nonEmpty(ed.Label, strings.ToUpper(c.Region), c.Faction), " · ")
	if c.FirstSeen != nil {
		p.FirstSeen = c.FirstSeen.UTC().Format("Jan 2, 2006")
	}
	if c.LastSeen != nil {
		p.LastSeen = c.LastSeen.UTC().Format("Jan 2, 2006")
		p.LastAgo = dur(time.Since(*c.LastSeen).Seconds()) + " ago"
	}
	s.render(w, r, view{tmpl: "character", title: c.Name + " – " + ed.Label + " Character – WoWCensus", pageKey: "characters", ed: &ed, body: p})
}

func nonEmpty(ss ...string) []string {
	var out []string
	for _, s := range ss {
		if s != "" {
			out = append(out, s)
		}
	}
	return out
}
