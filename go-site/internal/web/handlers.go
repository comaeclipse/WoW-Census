package web

import (
	"bytes"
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

// decodeOrdered walks a JSON object in key order, so the ordered types below survive the Redis
// round trip (without it the cached page model never decodes and every request recomputes).
func decodeOrdered(data []byte, each func(key string, raw json.RawMessage) error) error {
	dec := json.NewDecoder(bytes.NewReader(data))
	t, err := dec.Token()
	if err != nil || t == nil {
		return err
	}
	if d, ok := t.(json.Delim); !ok || d != '{' {
		return fmt.Errorf("ordered object: want {, got %v", t)
	}
	for dec.More() {
		kt, err := dec.Token()
		if err != nil {
			return err
		}
		var raw json.RawMessage
		if err := dec.Decode(&raw); err != nil {
			return err
		}
		if err := each(kt.(string), raw); err != nil {
			return err
		}
	}
	_, err = dec.Token()
	return err
}

// orderedMap marshals as a JSON object in the given key order (PHP arrays keep insertion order).
type orderedMap []countPair

func (m *orderedMap) UnmarshalJSON(data []byte) error {
	*m = (*m)[:0]
	return decodeOrdered(data, func(k string, raw json.RawMessage) error {
		var n int64
		err := json.Unmarshal(raw, &n)
		*m = append(*m, countPair{k, n})
		return err
	})
}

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

func (m *pctMap) UnmarshalJSON(data []byte) error {
	*m = pctMap{}
	return decodeOrdered(data, func(k string, raw json.RawMessage) error {
		var p float64
		err := json.Unmarshal(raw, &p)
		*m = append(*m, namedPct{k, p})
		return err
	})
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

func (m *orderedStrings) UnmarshalJSON(data []byte) error {
	*m = (*m)[:0]
	return decodeOrdered(data, func(k string, raw json.RawMessage) error {
		var v string
		err := json.Unmarshal(raw, &v)
		*m = append(*m, [2]string{k, v})
		return err
	})
}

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

type censusCoverage struct {
	Inspected, WithTalents, Linked, Unmatched int64
}

type censusDatabase struct {
	Characters, WithSpec, WithTalents int64
	Fetched                           string
}

type censusPage struct {
	Subtitle, Stamp, ObservedAt, InspectedAt, RoleNote string
	Seen                                               template.HTML
	Data                                               string
	Coverage                                           censusCoverage
	Database                                           *censusDatabase
	Roles                                              *roleSplitData
	InspectLastT                                       int64
}

type roleSplitData struct {
	Tank, Healer, Damage, Feral int64
	Label                       string
}

var retailSpecRoles = map[int64]string{250: "TANK", 581: "TANK", 104: "TANK", 268: "TANK", 66: "TANK", 73: "TANK",
	105: "HEALER", 1468: "HEALER", 270: "HEALER", 65: "HEALER", 256: "HEALER", 257: "HEALER", 264: "HEALER"}

var healerTrees = map[string]bool{"Holy": true, "Discipline": true, "Restoration": true}

func (s *Server) census(w http.ResponseWriter, r *http.Request) {
	ed, err := s.edition(r)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	p, err := cached(s, w, r, "skin:census3:"+ed.Key, s.censusModel(ed))
	if err != nil {
		s.fail(w, r, err)
		return
	}
	title, desc := seoLabel(ed.Label)+" Population Census – WoWCensus", seoLabel(ed.Label)+" population census: realm population, faction balance and the race and class mix of characters seen in sampled /who results."
	switch ed.Key {
	case "forever":
		title, desc = "WoW: Forever Population Census – WoWCensus", "WoW: Forever launch census, realms, auctions, and inspected talent builds."
	case "classic-beta":
		title, desc = "WoW: Forever (Beta) Census Archive – WoWCensus", "Archived WoW: Forever beta census, realms, auctions, and inspected talent builds."
	}
	s.render(w, r, view{tmpl: "census", title: title, desc: desc, pageKey: "census", ed: &ed, body: p,
		verify: true, canonical: edURL(&ed, "census"), markdown: edURL(&ed, "census") + "index.md",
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
	type realmsModel struct {
		Rows  []*realmRow
		LastT int64
	}
	m, err := cached(s, w, r, "skin:realms2:"+ed.Key, func(ctx context.Context) (realmsModel, error) {
		data, err := s.realmExplorer(ctx, ed.Key)
		if err != nil {
			return realmsModel{}, err
		}
		return realmsModel{realmRowsFromExplorer(&ed, data), data.lastT}, nil
	})
	rows := m.Rows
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
	if m.LastT != 0 {
		p.Scanned = time.Unix(m.LastT, 0).UTC().Format("Jan 2, 2006")
	}
	p.Stamp = "Scanned: " + p.Scanned + " · Page generated: " + utcStamp(time.Now())
	only := "null"
	var one *realmRow
	if sl := r.PathValue("slug"); sl != "" {
		one = findExplorerRealm(rows, r.PathValue("region"), sl)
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
		if group && (busiest == nil || row.Seen > busiest.Seen) {
			busiest = row
		}
	}
	if !group {
		busiest = rows[0]
	}
	p.Count = int64(len(rows))
	p.Busiest = busiest.DisplayName
	if !group && busiest.Region != nil {
		p.Busiest += " (" + *busiest.Region + ")"
	}
	if p.Seen != 0 {
		p.BusiestPct = phpRound(100*float64(busiest.Seen)/float64(p.Seen), 1)
	}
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
	seo := seoLabel(ed.Label)
	title, desc, canon := seo+" Realm Explorer – WoWCensus", seo+" realms compared: characters seen, faction balance, race and class mix and top race and class pairs per realm, from /who scans.", "/"+ed.Dir+"/realms"
	if one != nil {
		// explorer_realm_title(): the display name when the realm has one, else name (REGION).
		name := one.DisplayName
		if name == one.Name && one.GroupRegion != nil {
			name += " (" + *one.GroupRegion + ")"
		}
		title = name + " – " + seo + " Realm Census – WoWCensus"
		desc = name + " (" + seo + "): characters seen, Alliance / Horde balance, class and race mix and top race and class pairs, from /who scans."
		canon = r.URL.EscapedPath()
	}
	s.render(w, r, view{tmpl: "realms", title: title, desc: desc, canonical: canon, pageKey: "realms", ed: &ed, body: p,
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

type guildPage struct {
	Name, Faction, Subtitle, Stamp, AvgLevel, FirstSeen, LastSeen string
	Members                                                       int64
	MaxLevel                                                      int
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
	// Production's realm-free 12-digit page ids are Armory character pages.
	if raw := r.PathValue("id"); len(raw) == 12 && isDigits(raw) {
		s.armoryCharacterPage(w, r, ed, raw)
		return
	}
	// Live serves only the 12-digit public ids.
	s.fail(w, r, store.ErrNotFound)
}

func isDigits(s string) bool {
	for _, r := range s {
		if r < '0' || r > '9' {
			return false
		}
	}
	return s != ""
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

// censusModel builds the census page model (also read by its Markdown copy).
func (s *Server) censusModel(ed store.Edition) func(context.Context) (censusPage, error) {
	return func(ctx context.Context) (censusPage, error) {
		var p censusPage
		ex, err := s.realmExplorer(ctx, ed.Key)
		if err != nil {
			return p, err
		}
		type facSum struct {
			chars                  int64
			races, classes, combos ocount
		}
		by := map[string]*facSum{}
		for _, rm := range ex.realms {
			for _, fn := range rm.facOrder {
				f := rm.factions[fn]
				g := by[fn]
				if g == nil {
					g = &facSum{}
					by[fn] = g
				}
				g.chars += f.chars
				for _, k := range f.races.keys {
					g.races.add(k, f.races.m[k])
				}
				for _, k := range f.classes.keys {
					g.classes.add(k, f.classes.m[k])
				}
				for _, k := range f.combos.keys {
					g.combos.add(k, f.combos.m[k])
				}
			}
		}
		top, race, cls, n := jobj{}, jobj{}, jobj{}, jobj{}
		for _, fk := range [][2]string{{"A", "Alliance"}, {"H", "Horde"}} {
			g := by[fk[1]]
			if g == nil {
				g = &facSum{}
			}
			g.combos.arsort()
			t := []any{}
			for i, k := range g.combos.keys {
				if i == 3 {
					break
				}
				rc, cf, _ := strings.Cut(k, "	")
				v := 0.0
				if g.chars != 0 {
					v = phpRound(100*float64(g.combos.m[k])/float64(g.chars), 1)
				}
				t = append(t, []any{rc + " " + className(cf), g.combos.m[k], v})
			}
			top = append(top, jkv{fk[0], t})
			g.races.arsort()
			rl := []any{}
			for _, k := range g.races.keys {
				rl = append(rl, []any{k, g.races.m[k]})
			}
			race = append(race, jkv{fk[0], rl})
			co := &ocount{}
			for _, k := range g.classes.keys {
				co.add(className(k), g.classes.m[k])
			}
			cls = append(cls, jkv{fk[0], co.obj()})
			n = append(n, jkv{fk[0], g.chars})
		}
		data := jobj{{"top", top}, {"race", race}, {"cls", cls}, {"n", n}}

		ins, err := s.store.InspectSamples(ctx, ed.Key)
		if err != nil {
			return p, err
		}
		specBased := ed.Key == "retail" || ed.Key == "mop-classic"
		counts := map[string]int64{}
		var feral int64
		linked := map[string]bool{}
		for _, row := range ins.Rows {
			var spec *int
			if row.SpecID != nil {
				v := int(*row.SpecID)
				spec = &v
			}
			classification, _, talents, ordered := describeBuild(sv(row.ClassFile), spec, listFromNodes(sv(row.NodesJSON)), ed.Key)
			p.Coverage.Inspected++
			if len(talents) > 0 {
				p.Coverage.WithTalents++
			}
			if g := sv(row.Game); g != "" {
				linked[g+":"+sv(row.CharacterKey)] = true
			} else {
				p.Coverage.Unmatched++
			}
			role := ""
			if specBased {
				role = sv(row.RawRole)
			} else if classification != "Unknown build" && len(ordered) > 0 {
				tree := ordered[0].Tree
				if tree == "Feral Combat" {
					feral++
					continue
				}
				role = "DAMAGER"
				if tree == "Protection" {
					role = "TANK"
				} else if healerTrees[tree] {
					role = "HEALER"
				}
			}
			if role == "TANK" || role == "HEALER" || role == "DAMAGER" {
				counts[role]++
			}
		}
		p.Coverage.Linked = int64(len(linked))
		label := "inspected characters"
		split := counts["TANK"] > 0 || counts["HEALER"] > 0
		if ed.Key == "retail" {
			db, err := s.store.RetailDatabaseSpecs(ctx)
			if err != nil {
				return p, err
			}
			if db != nil {
				counts, feral, label, split = map[string]int64{}, 0, "characters with a known spec", true
				for id, c := range db.Specs {
					role := retailSpecRoles[id]
					if role == "" {
						role = "DAMAGER"
					}
					counts[role] += c
				}
				p.Database = &censusDatabase{Characters: db.Characters, WithSpec: db.WithSpec, WithTalents: db.WithTalents, Fetched: "unavailable"}
				if db.FetchedAt != nil && db.FetchedAt.Unix() != 0 {
					p.Database.Fetched = utcStamp(*db.FetchedAt)
				}
			}
		}
		switch ed.Key {
		case "retail", "classic-progression", "mop-classic", "classic":
			if split {
				total := counts["TANK"] + counts["HEALER"] + counts["DAMAGER"]
				pc := func(k string) float64 { return phpRound(100*float64(counts[k])/float64(total), 0) }
				data = append(data, jkv{"roles", []any{[]any{"Tank", pc("TANK"), "#4a7ac8"}, []any{"Healer", pc("HEALER"), "#3aa020"},
					[]any{"Damage", pc("DAMAGER"), "#b02a1a"}}})
				p.Roles = &roleSplitData{Tank: counts["TANK"], Healer: counts["HEALER"], Damage: counts["DAMAGER"], Feral: feral, Label: label}
				p.RoleNote = commas(total) + " " + label
				if feral > 0 {
					p.RoleNote += " · " + commas(feral) + " Feral druids not counted"
				}
				data = append(data, jkv{"roleNote", p.RoleNote})
			}
		}
		seen, err := s.seenActivity(ctx, ed.Key)
		if err != nil {
			return p, err
		}
		observed := "unavailable"
		if ex.lastT != 0 {
			observed = utcStamp(time.Unix(ex.lastT, 0))
		}
		p.Subtitle = editionSubtitle(&ed) + " · POPULATION SURVEY"
		p.Stamp = "Page generated: " + utcStamp(time.Now())
		p.ObservedAt, p.InspectedAt, p.InspectLastT = observed, inspectTime(ins.LastT), ins.LastT
		p.Seen = seenBox(seen)
		p.Data = jsJSON(data, "", "")
		return p, nil
	}
}
