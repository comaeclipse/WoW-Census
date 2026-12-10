package web

import (
	"context"
	"regexp"
	"sort"
	"strings"
	"unicode"

	"wowcensus.io/go-site/internal/store"
)

// Realms.php realm_explorer_data(): every realm of an edition with its characters by faction,
// built from the census build's census_realm_rows.

var sodRealms = map[string]bool{"Crusader Strike": true, "Living Flame": true, "Lone Wolf": true, "Wild Growth": true, "Chaos Bolt": true, "Lava Lash": true}

var raceFaction = map[string]string{
	"Human": "Alliance", "Dwarf": "Alliance", "Night Elf": "Alliance", "Gnome": "Alliance", "Draenei": "Alliance",
	"Worgen": "Alliance", "Void Elf": "Alliance", "Lightforged Draenei": "Alliance", "Dark Iron Dwarf": "Alliance",
	"Kul Tiran": "Alliance", "Mechagnome": "Alliance", "High Order Skyborne": "Alliance",
	"Orc": "Horde", "Undead": "Horde", "Tauren": "Horde", "Troll": "Horde", "Blood Elf": "Horde", "Goblin": "Horde",
	"Nightborne": "Horde", "Highmountain Tauren": "Horde", "Mag'har Orc": "Horde", "Zandalari Troll": "Horde", "Vulpera": "Horde",
	"Windshaper Skyborne": "Horde",
}

var mopConnected = map[string][][]string{
	"us": {{"Pagle", "Galakras", "Nazgrim", "Lei Shen", "Ra-den", "Immerseus"}, {"Bloodsail Buccaneers"}},
	"eu": {{"Shek'zeer", "Mirage Raceway", "Hoptallus", "Garalon", "Norushen"}},
}

// connectedRealmGroups is connected_realm_groups(): region => groups of members; nil when realms are not connected.
func connectedRealmGroups(source string) map[string][][]crMember {
	switch source {
	case "mop-classic":
		out := map[string][][]crMember{}
		for region, groups := range mopConnected {
			for _, g := range groups {
				var ms []crMember
				for _, n := range g {
					ms = append(ms, crMember{Name: n})
				}
				out[region] = append(out[region], ms)
			}
		}
		return out
	case "retail":
		return retailConnected()
	}
	return nil
}

func connectedIndex(groups map[string][][]crMember) map[string]map[string][]crMember {
	idx := map[string]map[string][]crMember{}
	for region, list := range groups {
		idx[region] = map[string][]crMember{}
		for _, members := range list {
			for _, m := range members {
				for _, n := range append([]string{m.Name}, m.Alt...) {
					idx[region][realmMatchSlug(n)] = members
				}
			}
		}
	}
	return idx
}

var reRealmSlugDrop = regexp.MustCompile(`[^A-Za-z0-9()]`)

func realmSlugPHP(name string) string {
	return strings.ToLower(reRealmSlugDrop.ReplaceAllString(name, ""))
}

// realmURLSlug is realm_url_slug(): "Argent Dawn" -> "argent-dawn".
func realmURLSlug(name string) string {
	var b strings.Builder
	dash := false
	for _, r := range name {
		if unicode.IsLetter(r) || unicode.IsNumber(r) {
			b.WriteRune(r)
			dash = false
		} else if !dash {
			b.WriteByte('-')
			dash = true
		}
	}
	return strings.Trim(strings.ToLower(b.String()), "-")
}

// phpRawURLEncode is rawurlencode().
func phpRawURLEncode(s string) string {
	const hex = "0123456789ABCDEF"
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '-' || c == '_' || c == '.' || c == '~' {
			b.WriteByte(c)
		} else {
			b.WriteByte('%')
			b.WriteByte(hex[c>>4])
			b.WriteByte(hex[c&15])
		}
	}
	return b.String()
}

type exFac struct {
	races, classes, combos ocount
	week, day, chars       int64
}

func (f *exFac) addFrom(o *exFac) {
	f.chars += o.chars
	f.week += o.week
	f.day += o.day
	for _, k := range o.races.keys {
		f.races.add(k, o.races.m[k])
	}
	for _, k := range o.classes.keys {
		f.classes.add(k, o.classes.m[k])
	}
	for _, k := range o.combos.keys {
		f.combos.add(k, o.combos.m[k])
	}
}

// arsort is PHP arsort(): values descending, ties in their current order.
func (o *ocount) arsort() {
	sort.SliceStable(o.keys, func(i, j int) bool { return o.m[o.keys[i]] > o.m[o.keys[j]] })
}

type exHome struct {
	Name  string `json:"name"`
	Chars int64  `json:"chars"`
	A     int64  `json:"A"`
	H     int64  `json:"H"`
}

type exRealm struct {
	name, displayName, realmType, key string
	region                            *string
	facOrder                          []string
	factions                          map[string]*exFac
	homes                             []exHome
	members, aliases                  []string
	hasHomes, hasMembers              bool
	regionShown                       bool
}

func (r *exRealm) fac(name string) *exFac {
	if r.factions == nil {
		r.factions = map[string]*exFac{}
	}
	f := r.factions[name]
	if f == nil {
		f = &exFac{}
		r.factions[name] = f
		r.facOrder = append(r.facOrder, name)
	}
	return f
}

func (r *exRealm) total() int64 {
	var t int64
	for _, f := range r.factions {
		t += f.chars
	}
	return t
}

func orUnknown(region *string) string {
	if region == nil {
		return "unknown"
	}
	return *region
}

type explorerData struct {
	realms []*exRealm
	lastT  int64
}

func (s *Server) realmExplorer(ctx context.Context, source string) (explorerData, error) {
	rows, err := s.store.RealmRows(ctx, source)
	if err != nil {
		return explorerData{}, err
	}
	_, lastT, err := s.censusRealms(ctx, source)
	if err != nil {
		return explorerData{}, err
	}
	aliases, err := s.store.CollectionAliases(ctx)
	if err != nil {
		return explorerData{}, err
	}
	rg, err := s.store.RegionRealmGames(ctx)
	if err != nil {
		return explorerData{}, err
	}
	namer := newRealmNamer(rg)
	shown := func(name string) bool { return namer.shared[source+"|"+reFactionAny.ReplaceAllString(name, "")] }
	return explorerData{realms: realmExplorerFromRows(source, rows, aliases, namer, shown), lastT: lastT}, nil
}

func realmExplorerFromRows(source string, rows []store.RealmRow, aliases map[string]string, namer realmNamer, shown func(string) bool) []*exRealm {
	var order []string
	realms := map[string]*exRealm{}
	spellings := map[string]*ocount{}
	for _, r := range rows {
		if source == "classic" && sodRealms[r.Realm] {
			continue
		}
		name := r.Realm
		if source == "classic-beta" || source == "forever" {
			name = namer.name(r.Realm, false)
		}
		region := r.Region
		if region == nil {
			if a, ok := aliases[r.Game]; ok {
				if parts := strings.Split(a, ":"); len(parts) > 1 {
					p := parts[1]
					region = &p
				}
			}
		}
		key := orUnknown(region) + ":" + realmSlugPHP(name)
		if spellings[key] == nil {
			spellings[key] = &ocount{}
		}
		spellings[key].add(name, r.N)
		fac := ""
		if strings.HasPrefix(r.Game, "realm:") {
			_, fac = splitRealmLabel(r.Game[6:])
		}
		if fac != "Alliance" && fac != "Horde" {
			fac = raceFaction[r.Race]
			if fac == "" {
				fac = "Unknown"
			}
		}
		rm := realms[key]
		if rm == nil {
			rm = &exRealm{name: name, region: region}
			realms[key] = rm
			order = append(order, key)
		}
		f := rm.fac(fac)
		f.chars += r.N
		f.week += r.Week
		f.day += r.Day
		if r.Race != "" {
			f.races.add(r.Race, r.N)
		}
		if r.ClassFile != "" {
			f.classes.add(r.ClassFile, r.N)
		}
		if r.Race != "" && r.ClassFile != "" {
			f.combos.add(r.Race+"\t"+r.ClassFile, r.N)
		}
	}
	slugOf := func(key string) string { return key[strings.Index(key, ":")+1:] }
	bySlug := map[string][]string{}
	for _, key := range order {
		if realms[key].region != nil {
			bySlug[slugOf(key)] = append(bySlug[slugOf(key)], key)
		}
	}
	var kept []string
	for _, key := range order {
		rm := realms[key]
		into := bySlug[slugOf(key)]
		if rm.region != nil || len(into) != 1 || shown(rm.name) {
			kept = append(kept, key)
			continue
		}
		to := realms[into[0]]
		for _, fn := range rm.facOrder {
			to.fac(fn).addFrom(rm.factions[fn])
		}
		for _, n := range spellings[key].keys {
			spellings[into[0]].add(n, spellings[key].m[n])
		}
		delete(realms, key)
	}
	order = kept
	var list []*exRealm
	for _, key := range order {
		rm := realms[key]
		sp := spellings[key]
		names := append([]string(nil), sp.keys...)
		sort.SliceStable(names, func(i, j int) bool { return len(names[i]) > len(names[j]) })
		rm.name = names[0]
		rm.key = orUnknown(rm.region) + ":" + rm.name
		list = append(list, rm)
	}
	if groups := connectedRealmGroups(source); groups != nil {
		list = connectedGroups(list, groups, source == "retail")
	}
	facRank := func(f string) int {
		switch f {
		case "Alliance":
			return 1
		case "Horde":
			return 2
		}
		return 9
	}
	for _, rm := range list {
		names := rm.members
		if !rm.hasMembers {
			names = []string{rm.name}
		}
		for _, n := range names {
			if shown(n) {
				rm.regionShown = true
			}
		}
		sort.SliceStable(rm.facOrder, func(i, j int) bool { return facRank(rm.facOrder[i]) < facRank(rm.facOrder[j]) })
		for _, f := range rm.factions {
			f.races.arsort()
			f.classes.arsort()
			f.combos.arsort()
		}
	}
	sort.SliceStable(list, func(i, j int) bool {
		a, b := list[i].total(), list[j].total()
		if a != b {
			return a > b
		}
		return list[i].name < list[j].name
	})
	if source == "forever" {
		list = foreverRealmGroups(list)
	}
	return list
}

func connectedGroups(realms []*exRealm, groups map[string][][]crMember, byLargest bool) []*exRealm {
	idx := connectedIndex(groups)
	var order []string
	out := map[string]*exRealm{}
	for _, rm := range realms {
		region := ""
		if rm.region != nil {
			region = *rm.region
		}
		members := idx[region][realmMatchSlug(rm.name)]
		if members == nil {
			members = []crMember{{Name: rm.name}}
		}
		id := orUnknown(rm.region) + ":" + members[0].Name
		g := out[id]
		if g == nil {
			g = &exRealm{name: members[0].Name, region: rm.region, key: id, hasHomes: true, hasMembers: true}
			for _, m := range members {
				g.members = append(g.members, m.Name)
				g.aliases = append(g.aliases, orUnknown(rm.region)+":"+m.Name)
			}
			out[id] = g
			order = append(order, id)
		}
		home := exHome{Name: rm.name}
		for _, fn := range rm.facOrder {
			f := rm.factions[fn]
			home.Chars += f.chars
			if fn == "Alliance" {
				home.A += f.chars
			}
			if fn == "Horde" {
				home.H += f.chars
			}
			g.fac(fn).addFrom(f)
		}
		g.homes = append(g.homes, home)
		g.aliases = append(g.aliases, rm.key)
	}
	var named []string
	byKey := map[string]*exRealm{}
	for _, id := range order {
		g := out[id]
		sort.SliceStable(g.homes, func(i, j int) bool { return g.homes[i].Chars > g.homes[j].Chars })
		if byLargest {
			top := realmMatchSlug(g.homes[0].Name)
			for _, m := range g.members {
				if realmMatchSlug(m) == top {
					g.name = m
				}
			}
			g.key = orUnknown(g.region) + ":" + g.name
		}
		if len(g.members) > 1 {
			g.name += " group"
		}
		seen := map[string]bool{g.key: true}
		var al []string
		for _, a := range g.aliases {
			if !seen[a] {
				seen[a] = true
				al = append(al, a)
			}
		}
		g.aliases = al
		if _, ok := byKey[g.key]; !ok {
			named = append(named, g.key)
		}
		byKey[g.key] = g
	}
	res := make([]*exRealm, 0, len(named))
	for _, k := range named {
		res = append(res, byKey[k])
	}
	return res
}

var (
	reForeverRealm = regexp.MustCompile(`(?i)^CAMWOW\s+(US|EU|KR|TW|AU)(\d*)\s+(?:Realm|서버)\s+(\d+)\s+(RP PvP|PvP|PvE|RP)$`)
	reForeverAU    = regexp.MustCompile(`(?i)^CAMWOW\s+AU\d*\s`)
	reForeverReg   = regexp.MustCompile(`(?i)^CAMWOW\s+(US|EU|KR|TW)\d*\s`)
)

// foreverRealmDisplay is forever_realm_display(): the realm type of a collector realm.
func foreverRealmType(name string) string {
	m := reForeverRealm.FindStringSubmatch(name)
	if m == nil {
		return "Other"
	}
	return map[string]string{"rp pvp": "RP-PvP", "pvp": "PvP", "pve": "PvE", "rp": "RP"}[strings.ToLower(m[4])]
}

func foreverRealmGroups(realms []*exRealm) []*exRealm {
	var order []string
	groups := map[string]*exRealm{}
	for _, rm := range realms {
		region := rm.region
		if reForeverAU.MatchString(rm.name) {
			au := "au"
			region = &au
		}
		if region == nil {
			if m := reForeverReg.FindStringSubmatch(rm.name); m != nil {
				r := strings.ToLower(m[1])
				region = &r
			}
		}
		typ := foreverRealmType(rm.name)
		key := orUnknown(region) + ":" + typ
		g := groups[key]
		if g == nil {
			label := "Unknown"
			if region != nil {
				label = *region
			}
			name := strings.ToUpper(label) + " " + typ
			g = &exRealm{key: key, name: name, displayName: name, realmType: typ, region: region}
			groups[key] = g
			order = append(order, key)
		}
		g.aliases = append(g.aliases, rm.key)
		for _, fn := range rm.facOrder {
			g.fac(fn).addFrom(rm.factions[fn])
		}
	}
	regionRank := map[string]int{"us": 0, "au": 1, "eu": 2, "kr": 3, "tw": 4}
	typeRank := map[string]int{"PvE": 0, "PvP": 1, "RP": 2, "RP-PvP": 3}
	rank := func(m map[string]int, k string) int {
		if v, ok := m[k]; ok {
			return v
		}
		return 9
	}
	var list []*exRealm
	for _, k := range order {
		g := groups[k]
		seen := map[string]bool{}
		var al []string
		for _, a := range g.aliases {
			if !seen[a] {
				seen[a] = true
				al = append(al, a)
			}
		}
		g.aliases = al
		for _, f := range g.factions {
			f.races.arsort()
			f.classes.arsort()
			f.combos.arsort()
		}
		list = append(list, g)
	}
	sort.SliceStable(list, func(i, j int) bool {
		ri, rj := rank(regionRank, deref(list[i].region)), rank(regionRank, deref(list[j].region))
		if ri != rj {
			return ri < rj
		}
		return rank(typeRank, list[i].realmType) < rank(typeRank, list[j].realmType)
	})
	return list
}

func deref(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

// realmRowsFromExplorer is Wow2008.php realms_page()'s rows.
func realmRowsFromExplorer(ed *store.Edition, data explorerData) []*realmRow {
	out := []*realmRow{}
	for _, r := range data.realms {
		var seen, week, day int64
		classes, races := &ocount{}, &ocount{}
		for _, fn := range r.facOrder {
			f := r.factions[fn]
			seen += f.chars
			week += f.week
			day += f.day
			for _, cf := range f.classes.keys {
				classes.add(className(cf), f.classes.m[cf])
			}
			for _, rc := range f.races.keys {
				races.add(rc, f.races.m[rc])
			}
		}
		classes.arsort()
		races.arsort()
		pct := func(o *ocount, of int64) pctMap {
			m := pctMap{}
			for _, k := range o.keys {
				v := 0.0
				if of != 0 {
					v = phpRound(100*float64(o.m[k])/float64(of), 1)
				}
				m = append(m, namedPct{k, v})
			}
			return m
		}
		topList := func(f *exFac) [][3]any {
			out := [][3]any{}
			for i, k := range f.combos.keys {
				if i == 3 {
					break
				}
				race, cf, _ := strings.Cut(k, "\t")
				v := 0.0
				if f.chars != 0 {
					v = phpRound(100*float64(f.combos.m[k])/float64(f.chars), 1)
				}
				out = append(out, [3]any{race + " " + className(cf), f.combos.m[k], v})
			}
			return out
		}
		facClasses := func(f *exFac) *pctMap {
			o := &ocount{}
			for _, cf := range f.classes.keys {
				o.add(className(cf), f.classes.m[cf])
			}
			m := pct(o, f.chars)
			return &m
		}
		row := &realmRow{ID: r.key, Name: r.name, DisplayName: r.name, Known: r.region != nil, Seen: seen, D7: week, D24: day,
			TopA: [][3]any{}, Cls: pct(classes, seen), Race: pct(races, seen), Aliases: r.aliases}
		if r.displayName != "" {
			row.DisplayName = r.displayName
		}
		if r.realmType != "" {
			row.RealmType = strp(r.realmType)
		}
		if r.region != nil {
			row.GroupRegion = strp(strings.ToUpper(*r.region))
			if r.regionShown {
				row.Region = strp(strings.ToUpper(*r.region))
			}
		}
		if row.Aliases == nil {
			row.Aliases = []string{}
		}
		if len(classes.keys) > 0 {
			row.Top = classes.keys[0]
		}
		if a := r.factions["Alliance"]; a != nil {
			row.A, row.TopA, row.ClsA = a.chars, topList(a), facClasses(a)
		}
		if h := r.factions["Horde"]; h != nil {
			c := h.chars
			row.H, row.TopH, row.ClsH = &c, topList(h), facClasses(h)
		}
		if r.hasHomes {
			row.Homes = []any{}
			for _, h := range r.homes {
				row.Homes = append(row.Homes, h)
			}
		}
		if r.hasMembers {
			row.Members = r.members
		}
		region, name, _ := strings.Cut(r.key, ":")
		row.Path = "/" + ed.Dir + "/realms/" + phpRawURLEncode(region) + "/" + phpRawURLEncode(realmURLSlug(name))
		out = append(out, row)
	}
	return out
}

// findExplorerRealm is find_explorer_realm(): the row a /<edition>/realms/<region>/<slug> request names.
func findExplorerRealm(rows []*realmRow, region, slug string) *realmRow {
	want := realmMatchSlug(slug)
	match := func(key string) bool {
		reg, name, _ := strings.Cut(key, ":")
		return reg == region && realmMatchSlug(name) == want
	}
	for _, r := range rows {
		if match(r.ID) {
			return r
		}
	}
	for _, r := range rows {
		for _, a := range r.Aliases {
			if match(a) {
				return r
			}
		}
	}
	return nil
}
