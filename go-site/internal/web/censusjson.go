package web

import (
	"context"
	"net/http"
	"regexp"
	"sort"
	"strings"
)

// /<edition>/census.json: Site.php census_json() over Data.php load_census().

// ocount is a PHP array of counts: insertion-ordered keys.
type ocount struct {
	keys []string
	m    map[string]int64
}

func (o *ocount) add(k string, n int64) {
	if o.m == nil {
		o.m = map[string]int64{}
	}
	if _, ok := o.m[k]; !ok {
		o.keys = append(o.keys, k)
	}
	o.m[k] += n
}

func (o *ocount) set(k string, n int64) {
	if o.m == nil {
		o.m = map[string]int64{}
	}
	if _, ok := o.m[k]; !ok {
		o.keys = append(o.keys, k)
	}
	o.m[k] = n
}

func (o *ocount) obj() jobj {
	out := jobj{}
	for _, k := range o.keys {
		out = append(out, jkv{k, o.m[k]})
	}
	return out
}

type censusUnit struct {
	game, realm, faction           string
	races, classes, combos         ocount
	wAll, wWeek, wDay              ocount
	zoneChars, chars, samples, obs int64
	basis                          string
}

func splitRealmLabel(label string) (string, string) {
	if i := strings.LastIndex(label, "-"); i > 0 {
		return label[:i], label[i+1:]
	}
	return label, ""
}

func (s *Server) censusJSON(ctx context.Context, source string) (string, error) {
	rr, err := s.store.CensusRollups(ctx, source)
	if err != nil {
		return "", err
	}
	var order []string
	units := map[string]*censusUnit{}
	realms := map[string]bool{}
	unit := func(game string) *censusUnit {
		if u := units[game]; u != nil {
			return u
		}
		name, fac := splitRealmLabel(strings.TrimPrefix(game, "realm:"))
		if fac == "" {
			fac = "Unknown"
		}
		realms[name] = true
		u := &censusUnit{game: game, realm: name, faction: fac}
		units[game] = u
		order = append(order, game)
		return u
	}
	for _, r := range rr.Combos {
		u := unit(r.CGame)
		u.basis = "sightings"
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
	var lastT int64
	for _, sc := range rr.Scans {
		u := unit(sc.Game)
		u.samples += sc.Samples
		u.obs += sc.Observed
		if sc.Last > lastT {
			lastT = sc.Last
		}
	}
	for _, g := range rr.GuildGames {
		unit(g)
	}
	for _, z := range rr.Zones {
		unit(z.CGame).zoneChars += z.Characters
	}
	windows := func(a, w, d *ocount) jobj {
		return jobj{{"all", a.obj()}, {"week", w.obj()}, {"day", d.obj()}}
	}
	// Groups: merge_census_units().
	type group struct {
		faction                string
		races, classes, combos ocount
		wAll, wWeek, wDay      ocount
		chars, samples, obs    int64
		games                  []any
	}
	var groups []*group
	byFac := map[string]*group{}
	var unitList []any
	for _, gname := range order {
		u := units[gname]
		g := byFac[u.faction]
		if g == nil {
			g = &group{faction: u.faction}
			byFac[u.faction] = g
			groups = append(groups, g)
		}
		g.chars += u.chars
		g.samples += u.samples
		g.obs += u.obs
		g.games = append(g.games, u.game)
		for _, k := range jsKeyOrder(u.races.keys) {
			g.races.add(k, u.races.m[k])
		}
		for _, w := range [][2]*ocount{{&g.wAll, &u.wAll}, {&g.wWeek, &u.wWeek}, {&g.wDay, &u.wDay}} {
			for _, k := range jsKeyOrder(w[1].keys) {
				w[0].add(k, w[1].m[k])
			}
		}
		for _, k := range jsKeyOrder(u.classes.keys) {
			g.classes.add(k, u.classes.m[k])
		}
		for _, k := range jsKeyOrder(u.combos.keys) {
			g.combos.add(k, u.combos.m[k])
		}
		o := jobj{{"game", u.game}, {"realm", u.realm}, {"faction", u.faction}, {"races", u.races.obj()},
			{"raceWindows", windows(&u.wAll, &u.wWeek, &u.wDay)}, {"classes", u.classes.obj()}, {"combos", u.combos.obj()},
			{"zoneCharacters", u.zoneChars}, {"characters", u.chars}, {"samples", u.samples}, {"observed", u.obs}}
		if u.basis != "" {
			o = append(o, jkv{"basis", u.basis})
		}
		unitList = append(unitList, o)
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
	var groupList []any
	for _, g := range groups {
		groupList = append(groupList, jobj{{"faction", g.faction}, {"races", g.races.obj()},
			{"raceWindows", windows(&g.wAll, &g.wWeek, &g.wDay)}, {"classes", g.classes.obj()}, {"combos", g.combos.obj()},
			{"characters", g.chars}, {"samples", g.samples}, {"observed", g.obs}, {"games", g.games}})
	}
	var realmList []any
	names := make([]string, 0, len(realms))
	for n := range realms {
		names = append(names, n)
	}
	sort.Slice(names, func(i, j int) bool { return phpStringLess(names[i], names[j]) })
	for _, n := range names {
		realmList = append(realmList, n)
	}
	if groupList == nil {
		groupList = []any{}
	}
	if unitList == nil {
		unitList = []any{}
	}
	if realmList == nil {
		realmList = []any{}
	}
	payload := jobj{{"groups", groupList}, {"units", unitList}, {"realms", realmList}, {"lastT", lastT}, {"zoneWindowDays", int64(30)}}
	return jsJSON(payload, "", "") + "\n", nil
}

var reJSIntKey = regexp.MustCompile(`^(0|[1-9]\d*)$`)

// jsKeyOrder is js_keys(): integer-like keys first in numeric order, then the rest in insertion order.
func jsKeyOrder(keys []string) []string {
	var ints, rest []string
	for _, k := range keys {
		if reJSIntKey.MatchString(k) && len(k) < 10 {
			ints = append(ints, k)
		} else {
			rest = append(rest, k)
		}
	}
	if len(ints) == 0 {
		return keys
	}
	sort.SliceStable(ints, func(i, j int) bool {
		if len(ints[i]) != len(ints[j]) {
			return len(ints[i]) < len(ints[j])
		}
		return ints[i] < ints[j]
	})
	return append(ints, rest...)
}

// phpStringLess is sort(SORT_STRING): byte order.
func phpStringLess(a, b string) bool { return a < b }

func (s *Server) censusJSONFile(w http.ResponseWriter, r *http.Request) {
	ed, err := s.edition(r)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	body, err := cached(s, w, r, "censusjson:"+ed.Key, func(ctx context.Context) (string, error) { return s.censusJSON(ctx, ed.Key) })
	if err != nil {
		s.fail(w, r, err)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "public, max-age=60")
	w.Header().Set("Cloudflare-CDN-Cache-Control", "public, max-age=300")
	w.Write([]byte(body))
}

// censusRealms is load_census()'s realm count and lastT.
func (s *Server) censusRealms(ctx context.Context, source string) (int64, int64, error) {
	rr, err := s.store.CensusRollups(ctx, source)
	if err != nil {
		return 0, 0, err
	}
	realms := map[string]bool{}
	add := func(game string) {
		name, _ := splitRealmLabel(strings.TrimPrefix(game, "realm:"))
		realms[name] = true
	}
	for _, r := range rr.Combos {
		add(r.CGame)
	}
	for _, r := range rr.RaceWindows {
		add(r.CGame)
	}
	var lastT int64
	for _, r := range rr.Scans {
		add(r.Game)
		lastT = max(lastT, r.Last)
	}
	for _, g := range rr.GuildGames {
		add(g)
	}
	for _, z := range rr.Zones {
		add(z.CGame)
	}
	return int64(len(realms)), lastT, nil
}
