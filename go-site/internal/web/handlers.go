package web

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"html/template"
	"net/http"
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
	SeenCoverage                                       string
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
	p, err := cached(s, w, r, "skin:census3:"+ed.Key, s.storedOr("census:"+ed.Key, s.censusModel(ed)))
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

func strp(s string) *string { return &s }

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

type realmsModel struct {
	Rows  []*realmRow
	LastT int64
}

func (s *Server) realmsBuilt(ctx context.Context, ed *store.Edition) (realmsModel, error) {
	data, err := s.realmExplorer(ctx, ed.Key)
	if err != nil {
		return realmsModel{}, err
	}
	return realmsModel{realmRowsFromExplorer(ed, data), data.lastT}, nil
}

func (s *Server) realms(w http.ResponseWriter, r *http.Request) {
	ed, err := s.edition(r)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	m, err := cached(s, w, r, "skin:realms2:"+ed.Key, s.storedOr("realms:"+ed.Key, func(ctx context.Context) (realmsModel, error) {
		return s.realmsBuilt(ctx, &ed)
	}))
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
		if !group && name == one.Name && one.GroupRegion != nil {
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

func bandKey(b string) int {
	n, _ := strconv.Atoi(strings.SplitN(b, "–", 2)[0])
	return n
}

// ---------------------------------------------------------------- characters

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

		ins, err := s.store.InspectCensus(ctx, ed.Key)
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
		if seen != nil && seen.Unlinked != nil {
			p.SeenCoverage = "Seen recently counts distinct verified characters through " +
				time.Unix(seen.LastDay*86400, 0).UTC().Format("Jan 2, 2006") +
				" UTC. Coverage is incomplete. " + commas(*seen.Unlinked) +
				" Armory and inspection records across all dates remain unlinked. Some may describe characters already counted."
		}
		p.Data = jsJSON(data, "", "")
		return p, nil
	}
}
