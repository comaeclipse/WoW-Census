package web

import (
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"math"
	"net/http"
	"sort"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	"wowcensus.io/go-site/internal/store"
)

// The talents and gear pages (wow2008/pages/talents.php, gear.php): the server counts the stored
// talent_page_* and gear_page_* rows, and the page script draws them. Forever falls back to its
// older forever_* tables when an edition has not been built into the shared tables yet.

//go:embed data/talent-icon-fallback.json
var talentIconFallbackJSON []byte

var profileClasses = []string{"PALADIN", "WARRIOR", "DRUID", "HUNTER", "SHAMAN", "PRIEST", "ROGUE", "MAGE", "WARLOCK"}

// profileClassList is class_profiles()[source]['classes'].
func profileClassList(source string) []string {
	modern := append(append([]string{}, profileClasses...), "DEATHKNIGHT", "MONK")
	switch source {
	case "retail":
		return append(modern, "DEMONHUNTER", "EVOKER")
	case "mop-classic":
		return modern
	}
	return profileClasses
}

// talentPages lists the editions with talents and gear pages (PROFILE_GAMES).
var talentPages = map[string]bool{"forever": true, "classic-beta": true, "classic-progression": true, "classic": true, "sod": true,
	"hardcore": true, "mop-classic": true, "retail": true}

func className(cf string) string {
	if m, ok := classMeta[cf]; ok {
		return m[0]
	}
	return cf
}

// inspectTime is inspect_time(): seconds since 1970 as "YYYY-MM-DD HH:MMZ".
func inspectTime(t int64) string {
	if t == 0 {
		return "Unavailable"
	}
	return time.Unix(t, 0).UTC().Format("2006-01-02 15:04") + "Z"
}

func refVal(values map[string][]string, field string, refs []int32, i int) string {
	if i >= len(refs) || refs[i] < 0 || int(refs[i]) >= len(values[field]) {
		return ""
	}
	return values[field][refs[i]]
}

// foreverTalentRecords turns the stored packed rows back into records (talent nodes as name indexes).
func foreverTalentRecords(p *store.TalentPacked) []sampleRecord {
	out := make([]sampleRecord, 0, len(p.Rows))
	for _, row := range p.Rows {
		r := sampleRecord{ClassFile: refVal(p.Values, "classFile", row.Refs, 0), Faction: refVal(p.Values, "faction", row.Refs, 3),
			Classification: refVal(p.Values, "classification", row.Refs, 4), Hybrid: row.Hybrid}
		for _, ref := range row.Talents {
			r.Talents = append(r.Talents, sampleTalent{Node: "#" + strconv.Itoa(int(ref)), Name: p.Names[ref]})
		}
		out = append(out, r)
	}
	return out
}

func foreverGearRecords(p *store.GearPacked) []sampleRecord {
	out := make([]sampleRecord, 0, len(p.Rows))
	for _, row := range p.Rows {
		var r sampleRecord
		for i, slot := range row.Slots {
			it := p.Items[row.Items[i]]
			g := sampleGear{Slot: int(slot), ID: it.ID, Name: it.Name, Icon: it.Icon, Enchant: i < len(row.Enchants) && row.Enchants[i] == 1}
			if it.Quality >= 0 {
				q := it.Quality
				g.Quality = &q
			}
			r.Gear = append(r.Gear, g)
		}
		out = append(out, r)
	}
	return out
}

type talentsBody struct {
	Subtitle, Generated, InspectedAt string
	InspectBuilds, ArmoryBuilds      int64
}

// talentPacked is build-talent-gear.php's talents table, or Forever's older table.
func (s *Server) talentPacked(ctx context.Context, source string) (*store.TalentPacked, error) {
	p, err := s.store.TalentPage(ctx, source)
	if errors.Is(err, store.ErrNotFound) && source == "forever" {
		return s.store.ForeverTalentPacked(ctx)
	}
	return p, err
}

// gearPacked is build-talent-gear.php's gear table, or Forever's older table.
func (s *Server) gearPacked(ctx context.Context, source string) (*store.GearPacked, error) {
	p, err := s.store.GearPage(ctx, source)
	if errors.Is(err, store.ErrNotFound) && source == "forever" {
		return s.store.ForeverGearPacked(ctx)
	}
	return p, err
}

func missingRelation(err error) bool {
	var pg *pgconn.PgError
	return errors.As(err, &pg) && pg.Code == "42P01"
}

func talentCounts(p *store.TalentPacked) (inspect, armory int64) {
	var ok bool
	if inspect, ok = p.Coverage["inspectUsed"]; !ok {
		inspect = p.Coverage["inspected"]
	}
	return inspect, p.Coverage["armoryUsed"]
}

func gearCounts(p *store.GearPacked) (inspect, armory int64) {
	var ok bool
	if inspect, ok = p.Sources["inspect"]; !ok {
		inspect = int64(len(p.Rows))
	}
	return inspect, p.Sources["armory"]
}

type talentsPageModel struct {
	Body          talentsBody
	Data, Classes string
}

func (s *Server) talentsModel(ctx context.Context, ed *store.Edition) (talentsPageModel, error) {
	p, err := s.talentPacked(ctx, ed.Key)
	if err != nil {
		return talentsPageModel{}, err
	}
	var icons map[string]map[string]string
	if ed.Key == "forever" {
		byFile, err := s.store.ForeverTalentIcons(ctx)
		if err != nil && !missingRelation(err) {
			return talentsPageModel{}, err
		}
		icons = map[string]map[string]string{}
		for cf, m := range byFile {
			icons[className(cf)] = m
		}
	}
	inspect, armory := talentCounts(p)
	data, classes := talentsData(foreverTalentRecords(p), ed.Key, icons)
	return talentsPageModel{
		Body: talentsBody{Subtitle: editionSubtitle(ed), Generated: utcStamp(time.Now()), InspectedAt: inspectTime(p.LastT),
			InspectBuilds: inspect, ArmoryBuilds: armory},
		Data: jsData(data), Classes: jsData(classes),
	}, nil
}

func (s *Server) talents(w http.ResponseWriter, r *http.Request) {
	ed, err := s.edition(r)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	if !talentPages[ed.Key] {
		s.fail(w, r, store.ErrNotFound)
		return
	}
	m, err := cached(s, w, r, "skin:talents:"+ed.Key, s.storedOr("talents:"+ed.Key, func(ctx context.Context) (talentsPageModel, error) {
		return s.talentsModel(ctx, &ed)
	}))
	if err != nil {
		s.fail(w, r, err)
		return
	}
	s.render(w, r, view{tmpl: "talents", title: seoLabel(ed.Label) + " Talent Builds & Popular Specs – WoWCensus", pageKey: "talents", ed: &ed, body: m.Body,
		desc:      seoLabel(ed.Label) + " talent builds from in-game inspections and last-logout Armory profiles: common builds per class and talent popularity.",
		canonical: "/" + ed.Dir + "/talents", markdown: "/" + ed.Dir + "/talents.md",
		script: "talents", vars: map[string]string{"data": m.Data, "classes": m.Classes}})
}

// talentsData is talents_page()'s TALENT_DATA and class list.
func talentsData(records []sampleRecord, source string, icons map[string]map[string]string) (map[string]any, []string) {
	builds := map[string]map[string]int{"A": {}, "H": {}}
	buildOrder := map[string][]string{}
	totals := map[string]int{}
	type pick struct {
		cls, name string
		n         int
	}
	names := map[string]string{}
	picks := map[string]*pick{}
	var pickOrder []string
	for _, row := range records {
		cls := className(row.ClassFile)
		if len(row.Talents) > 0 {
			totals[cls]++
			for _, t := range row.Talents {
				key := row.ClassFile + "\t" + t.Node
				if _, ok := names[key]; !ok {
					names[key] = t.Name
				}
				if picks[key] == nil {
					picks[key] = &pick{cls: cls, name: names[key]}
					pickOrder = append(pickOrder, key)
				}
				picks[key].n++
			}
		}
		k := "N"
		switch row.Faction {
		case "Alliance":
			k = "A"
		case "Horde":
			k = "H"
		}
		c := row.Classification
		if k == "N" || c == "" || c == "Unknown build" {
			continue
		}
		if row.Hybrid {
			c += " Hybrid"
		}
		key := cls + "|" + c
		if builds[k][key] == 0 {
			buildOrder[k] = append(buildOrder[k], key)
		}
		builds[k][key]++
	}
	outBuilds := map[string][][3]any{}
	for _, k := range []string{"A", "H"} {
		keys := buildOrder[k]
		sort.SliceStable(keys, func(i, j int) bool { return builds[k][keys[i]] > builds[k][keys[j]] })
		out := [][3]any{}
		for _, key := range keys {
			for i := 0; i < len(key); i++ {
				if key[i] == '|' {
					out = append(out, [3]any{key[:i], key[i+1:], builds[k][key]})
					break
				}
			}
		}
		outBuilds[k] = out
	}
	var fallback map[string]map[string]map[string]string
	talents := [][4]any{}
	for _, key := range pickOrder {
		pk := picks[key]
		var icon any
		if icons != nil && icons[pk.cls] != nil && icons[pk.cls][pk.name] != "" {
			icon = icons[pk.cls][pk.name]
		} else {
			if fallback == nil {
				_ = json.Unmarshal(talentIconFallbackJSON, &fallback)
			}
			if v := fallback[source][pk.cls][pk.name]; v != "" {
				icon = v
			}
		}
		talents = append(talents, [4]any{pk.cls, pk.name, pk.n, icon})
	}
	classes := []string{}
	seen := map[string]bool{}
	for _, cf := range profileClassList(source) {
		if c := className(cf); totals[c] > 0 {
			classes = append(classes, c)
			seen[c] = true
		}
	}
	var extra []string
	for c := range totals {
		if !seen[c] {
			extra = append(extra, c)
		}
	}
	sort.Strings(extra)
	classes = append(classes, extra...)
	return map[string]any{"builds": outBuilds, "totals": totals, "talents": talents}, classes
}

var gearGroups = []struct {
	label string
	ids   []int
}{{"Head", []int{1}}, {"Neck", []int{2}}, {"Shoulder", []int{3}}, {"Back", []int{15}}, {"Chest", []int{5}}, {"Wrist", []int{9}},
	{"Hands", []int{10}}, {"Waist", []int{6}}, {"Legs", []int{7}}, {"Feet", []int{8}}, {"Rings", []int{11, 12}},
	{"Trinkets", []int{13, 14}}, {"Main Hand", []int{16}}, {"Off Hand", []int{17}}, {"Ranged", []int{18}}, {"Shirt", []int{4}},
	{"Tabard", []int{19}}}

type gearBody struct {
	Subtitle                    string
	InspectBuilds, ArmoryBuilds int64
}

type gearPageModel struct {
	Body gearBody
	Data string
}

func (s *Server) gearModel(ctx context.Context, ed *store.Edition) (gearPageModel, error) {
	p, err := s.gearPacked(ctx, ed.Key)
	if err != nil {
		return gearPageModel{}, err
	}
	inspect, armory := gearCounts(p)
	data := jobj{{"latest", inspectTime(p.LastT)}, {"generated", utcStamp(time.Now())}, {"slots", gearSlots(foreverGearRecords(p))},
		{"inspectBuilds", inspect}, {"armoryBuilds", armory}, {"itemBase", "/" + ed.Dir + "/item/"}}
	return gearPageModel{Body: gearBody{Subtitle: editionSubtitle(ed), InspectBuilds: inspect, ArmoryBuilds: armory}, Data: jsData(data)}, nil
}

func (s *Server) gear(w http.ResponseWriter, r *http.Request) {
	ed, err := s.edition(r)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	if !talentPages[ed.Key] {
		s.fail(w, r, store.ErrNotFound)
		return
	}
	m, err := cached(s, w, r, "skin:gear:"+ed.Key, s.storedOr("gear:"+ed.Key, func(ctx context.Context) (gearPageModel, error) {
		return s.gearModel(ctx, &ed)
	}))
	if err != nil {
		s.fail(w, r, err)
		return
	}
	s.render(w, r, view{tmpl: "gear", title: seoLabel(ed.Label) + " Gear: Most Equipped Items – WoWCensus", pageKey: "gear", ed: &ed, body: m.Body,
		desc:      seoLabel(ed.Label) + " gear from in-game inspections and last-logout Armory profiles: the most equipped items in every slot for each class and spec.",
		canonical: "/" + ed.Dir + "/gear", markdown: "/" + ed.Dir + "/gear.md",
		script: "gear", vars: map[string]string{"data": m.Data}})
}

// gearSlots is gear_page()'s per-slot counts over the records that wore anything.
func gearSlots(records []sampleRecord) []jobj {
	type item struct {
		id      int64
		name    string
		quality int
		icon    string
	}
	items := map[int64]item{}
	for _, r := range records {
		for _, g := range r.Gear {
			if _, ok := items[g.ID]; !ok {
				q := -1
				if g.Quality != nil {
					q = *g.Quality
				}
				items[g.ID] = item{g.ID, g.Name, q, g.Icon}
			}
		}
	}
	slots := []jobj{}
	for _, grp := range gearGroups {
		in := map[int]bool{}
		for _, id := range grp.ids {
			in[id] = true
		}
		filled, enchanted := 0, 0
		counts := map[int64]int{}
		for _, r := range records {
			worn, ench := false, false
			seen := map[int64]bool{}
			for _, g := range r.Gear {
				if !in[g.Slot] {
					continue
				}
				worn = true
				ench = ench || g.Enchant
				if !seen[g.ID] {
					seen[g.ID] = true
					counts[g.ID]++
				}
			}
			if worn {
				filled++
				if ench {
					enchanted++
				}
			}
		}
		if filled == 0 {
			continue
		}
		keys := make([]int64, 0, len(counts))
		for k := range counts {
			keys = append(keys, k)
		}
		sort.Slice(keys, func(i, j int) bool {
			if counts[keys[i]] != counts[keys[j]] {
				return counts[keys[i]] > counts[keys[j]]
			}
			return items[keys[i]].name < items[keys[j]].name
		})
		top := [][6]any{}
		for _, k := range keys[:min(10, len(keys))] {
			it := items[k]
			q := it.quality
			if q < 0 {
				q = 1
			}
			var icon any
			if it.icon != "" {
				icon = it.icon
			}
			top = append(top, [6]any{it.name, q, it.id, counts[k], math.Round(1000*float64(counts[k])/float64(filled)) / 10, icon})
		}
		slots = append(slots, jobj{{"slot", grp.label}, {"filled", filled}, {"of", len(records)},
			{"ench", int(math.Round(100 * float64(enchanted) / float64(filled)))}, {"distinct", len(counts)}, {"items", top}})
	}
	return slots
}
