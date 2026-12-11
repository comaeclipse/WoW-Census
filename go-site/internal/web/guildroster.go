package web

import (
	"context"
	"encoding/json"
	"math"
	"net/http"
	"path"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"wowcensus.io/go-site/internal/store"
)

// /<edition>/guilds/<12-digit id>/, ported from laragon-php/src/GuildRosters.php (guild_roster),
// GuildMembership.php (guild_apply_membership) and Wow2008.php guild_page + wow2008/pages/guild.php.

const (
	guildActivityLabel = "September 23, 2026"
	trueFreedomID      = "576508665255"
	trueFreedomAliasID = "476173590530"
)

var guildActivityStart = time.Date(2026, 9, 23, 5, 0, 0, 0, time.UTC).Unix()

var (
	trueFreedomHome  = [2]string{"realm:us:mop-classic:Pagle-Alliance", "True Freedom"}
	trueFreedomAlias = [2]string{"realm:us:mop-classic:Nazgrim-Alliance", "True Freedom-Pagle"}

	reGuildIdentRealm = regexp.MustCompile(`(?i)^(?:forever:)?(us|eu|kr|tw):`)
	reGuildIdentScope = regexp.MustCompile(`(?i)^forever:(us|eu|kr|tw):`)
	reRealmKeyStrip   = regexp.MustCompile(`[^\p{L}\p{N}]`)
	reRegionSuffix    = regexp.MustCompile(` \([A-Z]{2}\)$`)
	reCamwowRegion    = regexp.MustCompile(`(?i)CAMWOW\s+(US|EU|KR|AU)`)
	reRealmRegion     = regexp.MustCompile(`(?i)^(us|eu|kr|tw):`)
	reGuildIDPath     = regexp.MustCompile(`^\d{12}$`)
)

// guildRaceAlliance is RACE_FACTION's Alliance races in its order.
var guildRaceAlliance = []string{"Human", "Dwarf", "Night Elf", "Gnome", "Draenei", "Worgen", "Void Elf", "Lightforged Draenei",
	"Dark Iron Dwarf", "Kul Tiran", "Mechagnome", "High Order Skyborne"}

var guildRaceNames = map[int]string{1: "Human", 2: "Orc", 3: "Dwarf", 4: "Night Elf", 5: "Undead", 6: "Tauren", 7: "Gnome", 8: "Troll",
	9: "Goblin", 10: "Blood Elf", 11: "Draenei", 22: "Worgen", 24: "Pandaren", 25: "Pandaren", 26: "Pandaren"}

func guildCanonical(source, game, guild string) (string, string) {
	if source == "mop-classic" && game == trueFreedomAlias[0] && guild == trueFreedomAlias[1] {
		return trueFreedomHome[0], trueFreedomHome[1]
	}
	return game, guild
}

// splitRealm is split_realm(): "Name-Faction" at the last dash.
func splitRealm(label string) (string, string) {
	if i := strings.LastIndex(label, "-"); i > 0 {
		return label[:i], label[i+1:]
	}
	return label, ""
}

func guildScope(source, game string) string {
	if source != "forever" {
		return game
	}
	realm, faction := splitRealm(strings.TrimPrefix(game, "realm:"))
	key, _, ok := foreverRealmGroup(realm)
	if !ok || strings.HasPrefix(key, "au:") {
		return game
	}
	return "forever:" + key + ":" + faction
}

func guildIDFor(source, game, guild string) string {
	game, guild = guildCanonical(source, game, guild)
	return guildHashID(source, guildScope(source, game), guild)
}

func guildRealmKey(realm string) string {
	return reRealmKeyStrip.ReplaceAllString(strings.ToLower(realm), "")
}

func guildDisplayName(g string) string {
	if i := strings.Index(g, "-"); i >= 0 {
		if i == 0 {
			return g
		}
		return g[:i]
	}
	return g
}

// plainRealmName is realm_name() without the region suffix.
func plainRealmName(realm string) string {
	return reRegionSuffix.ReplaceAllString(realmNamer{shared: map[string]bool{}}.name(realm, false), "")
}

// gMember is [name, level, race, class file, zone, last seen, page URL, realm].
type gMember struct {
	Name                  string
	Level                 *int64
	Race, CF, Zone, Realm *string
	Seen                  int64
	URL                   *string
}

type gSpec struct {
	CF, Spec string
	N        int
}

type gRoster struct {
	ID, Game, Scope, Name, Realm, Faction string
	FirstT, LastT                         int64
	Members                               []gMember
	Specs                                 []gSpec
	Official, ArmorySpecs                 bool
	memberURLs                            map[string]string
}

var guildCatalogs = struct {
	sync.Mutex
	at map[string]time.Time
	m  map[string]map[string]gRoster
}{at: map[string]time.Time{}, m: map[string]map[string]gRoster{}}

// armoryGuildCatalog is armory_guild_catalog(): imported guild identities by id.
func (s *Server) armoryGuildCatalog(ctx context.Context, source string) (map[string]gRoster, error) {
	edition := map[string]string{"classic": "classic-era", "classic-progression": "tbc-anniversary", "mop-classic": "mop-classic",
		"sod": "sod", "hardcore": "hardcore", "retail": "retail"}[source]
	if edition == "" {
		return nil, nil
	}
	guildCatalogs.Lock()
	defer guildCatalogs.Unlock()
	if m, ok := guildCatalogs.m[source]; ok && time.Since(guildCatalogs.at[source]) < 10*time.Minute {
		return m, nil
	}
	rows, err := s.store.ArmoryGuildCatalog(ctx, source)
	if err != nil {
		return nil, err
	}
	out := make(map[string]gRoster, len(rows))
	for _, r := range rows {
		realm := r.Region + ":" + edition + ":" + r.RealmName
		game := "realm:" + realm + "-" + r.Faction
		id := guildIDFor(source, game, r.GuildName)
		out[id] = gRoster{ID: id, Game: game, Scope: game, Name: r.GuildName, Realm: realm, Faction: r.Faction}
	}
	guildCatalogs.m[source], guildCatalogs.at[source] = out, time.Now()
	return out, nil
}

// rostersFromRows is guild_rosters_from_rows() for one guild id.
func rostersFromRows(source, want string, rows []store.GuildMemberRow, connected bool, specOf map[string]string) *gRoster {
	var g *gRoster
	memberAt := map[string]int{}
	specCount := map[string]int{}
	var specOrder []string
	for _, c := range rows {
		game, guild := guildCanonical(source, c.Game, c.Guild)
		id := guildIDFor(source, game, guild)
		if id != want {
			continue
		}
		scope := guildScope(source, game)
		if g == nil {
			realm, faction := splitRealm(strings.TrimPrefix(game, "realm:"))
			if scope != game {
				if _, label, ok := foreverRealmGroup(realm); ok {
					realm = label
				}
			}
			if faction == "" {
				faction = "Unknown"
			}
			g = &gRoster{ID: id, Game: game, Scope: scope, Name: guild, Realm: realm, Faction: faction, FirstT: math.MaxInt64}
		}
		if c.FirstSeen != nil && *c.FirstSeen != 0 && *c.FirstSeen < g.FirstT {
			g.FirstT = *c.FirstSeen
		}
		var last int64
		if c.LastSeen != nil {
			last = *c.LastSeen
		}
		g.LastT = max(g.LastT, last)
		m := gMember{Name: sv(c.Name), Level: c.Level, Race: c.Race, CF: c.ClassFile, Zone: c.Zone, Seen: last, Realm: c.Realm}
		nameKey := strings.ToLower(sv(c.Name))
		if source == "mop-classic" && sv(c.Realm) != "" {
			nameKey += "\t" + guildRealmKey(*c.Realm)
		} else if source == "mop-classic" && id == trueFreedomID && sv(c.Ckey) != "" {
			nameKey = *c.Ckey
		}
		if at, ok := memberAt[nameKey]; ok {
			if last > g.Members[at].Seen {
				g.Members[at] = m
			}
			continue
		}
		memberAt[nameKey] = len(g.Members)
		g.Members = append(g.Members, m)
		gameKey := c.Game
		if connected {
			gameKey = ""
		}
		if spec, ok := specOf[gameKey+"\t"+sv(c.Ckey)]; ok && c.ClassFile != nil {
			k := *c.ClassFile + "\t" + spec
			if _, seen := specCount[k]; !seen {
				specOrder = append(specOrder, k)
			}
			specCount[k]++
		}
	}
	if g == nil {
		return nil
	}
	if g.FirstT == math.MaxInt64 {
		g.FirstT = 0
	}
	sortMembers(g.Members, false)
	sort.SliceStable(specOrder, func(i, j int) bool { return specCount[specOrder[i]] > specCount[specOrder[j]] })
	g.Specs = []gSpec{}
	for _, k := range specOrder {
		cf, spec, _ := strings.Cut(k, "\t")
		g.Specs = append(g.Specs, gSpec{cf, spec, specCount[k]})
	}
	return g
}

func lvl(m gMember) int64 {
	if m.Level == nil {
		return -1
	}
	return *m.Level
}

func sortMembers(ms []gMember, byRealm bool) {
	sort.SliceStable(ms, func(i, j int) bool {
		a, b := ms[i], ms[j]
		if lvl(a) != lvl(b) {
			return lvl(a) > lvl(b)
		}
		if a.Name != b.Name {
			return a.Name < b.Name
		}
		return byRealm && sv(a.Realm) < sv(b.Realm)
	})
}

// guildIdentity is guild_blizzard_identity().
func guildIdentity(source string, g *gRoster) *store.GuildIdentity {
	m := reGuildIdentRealm.FindStringSubmatch(g.Realm)
	if m == nil {
		m = reGuildIdentScope.FindStringSubmatch(g.Scope)
	}
	if m == nil {
		return nil
	}
	name, home, hasHome := strings.Cut(g.Name, "-")
	realmKey := ""
	if source != "forever" {
		if !hasHome {
			home = plainRealmName(g.Realm)
		}
		realmKey = guildRealmKey(home)
	}
	return &store.GuildIdentity{Region: strings.ToLower(m[1]), RealmKey: realmKey, NameKey: strings.ToLower(name), Faction: g.Faction}
}

type rosterEntry struct {
	Character struct {
		ID         int64   `json:"id"`
		Name       *string `json:"name"`
		Surname    *string `json:"surname"`
		NameSearch *string `json:"name_search"`
		Level      *int64  `json:"level"`
		Realm      struct {
			Slug *string `json:"slug"`
			Name *string `json:"name"`
		} `json:"realm"`
		Race struct {
			ID int `json:"id"`
		} `json:"playable_race"`
		Class struct {
			ID *int `json:"id"`
		} `json:"playable_class"`
	} `json:"character"`
}

func (e rosterEntry) nameRealm(forever bool) (string, string) {
	c := e.Character
	name := sv(c.Name)
	if forever {
		if c.NameSearch != nil {
			name = *c.NameSearch
		} else {
			name = sv(c.Name) + " " + sv(c.Surname)
		}
		return strings.TrimSpace(name), ""
	}
	realm := sv(c.Realm.Slug)
	if c.Realm.Slug == nil {
		realm = sv(c.Realm.Name)
	}
	return name, guildRealmKey(realm)
}

func (s *Server) characterPath(ed *store.Edition, source, id string) string {
	if source == "forever" {
		return "/forever/character/" + id + "/"
	}
	return "/" + ed.Dir + "/character/" + id + "/"
}

// applyMembership is guild_apply_membership().
func (s *Server) applyMembership(ctx context.Context, ed *store.Edition, source string, g *gRoster) error {
	kept := g.Members[:0:0]
	for _, m := range g.Members {
		if m.Seen >= guildActivityStart {
			kept = append(kept, m)
		}
	}
	g.Members, g.LastT = kept, 0
	for _, m := range kept {
		g.LastT = max(g.LastT, m.Seen)
	}
	ident := guildIdentity(source, g)
	if ident == nil {
		return nil
	}
	forever := source == "forever"
	slug := strings.ToLower(strings.ReplaceAll(guildDisplayName(g.Name), " ", "-"))
	raw, err := s.store.OfficialRoster(ctx, source, g.ID, ident, slug, g.Faction)
	if err != nil {
		return err
	}
	stored := map[string]gMember{}
	var storedOrder []string
	for _, m := range g.Members {
		k := strings.ToLower(m.Name) + "\t"
		if !forever {
			k += guildRealmKey(sv(m.Realm))
		}
		if _, ok := stored[k]; !ok {
			storedOrder = append(storedOrder, k)
		}
		stored[k] = m
	}
	var members []gMember
	switch {
	case raw != "":
		var roster []rosterEntry
		if err := json.Unmarshal([]byte(raw), &roster); err != nil {
			return err
		}
		var req []store.RosterRequest
		seenReq := map[string]bool{}
		for _, e := range roster {
			name, realmKey := e.nameRealm(forever)
			if e.Character.ID == 0 || name == "" {
				continue
			}
			k := ident.Region + ":" + strconv.FormatInt(e.Character.ID, 10)
			if !seenReq[k] {
				seenReq[k] = true
				req = append(req, store.RosterRequest{Region: ident.Region, CharacterID: e.Character.ID, NameKey: strings.ToLower(name), RealmKey: realmKey})
			}
		}
		activity, err := s.store.RosterActivity(ctx, source, req, guildActivityStart)
		if err != nil {
			return err
		}
		var ids []int64
		for _, r := range req {
			if _, ok := activity[r.Region+":"+strconv.FormatInt(r.CharacterID, 10)]; ok {
				ids = append(ids, r.CharacterID)
			}
		}
		profiles, err := s.store.RosterProfiles(ctx, source, ident.Region, ids)
		if err != nil {
			return err
		}
		done := map[int64]bool{}
		for _, e := range roster {
			c := e.Character
			name, _ := e.nameRealm(forever)
			last, ok := activity[ident.Region+":"+strconv.FormatInt(c.ID, 10)]
			if name == "" || !ok || last == 0 || done[c.ID] {
				continue
			}
			done[c.ID] = true
			p, hasP := profiles[c.ID]
			var realm *string
			switch {
			case hasP && p.RealmName != nil:
				realm = p.RealmName
			case c.Realm.Name != nil:
				realm = c.Realm.Name
			default:
				realm = c.Realm.Slug
			}
			k := strings.ToLower(name) + "\t"
			if !forever {
				k += guildRealmKey(sv(realm))
			}
			seen, hasSeen := stored[k]
			m := gMember{Name: name, Realm: realm, Seen: last}
			switch {
			case hasP && p.Level != nil:
				m.Level = p.Level
			case c.Level != nil:
				m.Level = c.Level
			case hasSeen:
				m.Level = seen.Level
			}
			switch {
			case hasP && p.Race != nil:
				m.Race = p.Race
			case hasSeen && seen.Race != nil:
				m.Race = seen.Race
			default:
				if r, ok := guildRaceNames[c.Race.ID]; ok {
					m.Race = &r
				}
			}
			classID := 0
			if hasP && p.ClassID != nil {
				classID = int(*p.ClassID)
			} else if c.Class.ID != nil {
				classID = *c.Class.ID
			}
			if cf, ok := classFiles[classID]; ok {
				m.CF = &cf
			} else if hasSeen {
				m.CF = seen.CF
			}
			if hasSeen {
				m.Zone = seen.Zone
				m.Seen = max(seen.Seen, last)
			}
			if hasP && sv(p.PublicID) != "" {
				u := s.characterPath(ed, source, *p.PublicID)
				m.URL = &u
			}
			members = append(members, m)
		}
		g.Official = true
		g.LastT = 0
	case !forever && armorySources[source]:
		if ident.RealmKey == "" {
			return nil
		}
		profiles, err := s.store.GuildArmoryProfiles(ctx, source, ident.Region, guildDisplayName(g.Name), g.Faction, ident.RealmKey)
		if err != nil || len(profiles) == 0 {
			return err
		}
		for _, p := range profiles {
			k := strings.ToLower(p.Name) + "\t" + guildRealmKey(sv(p.RealmSlug))
			seen, hasSeen := stored[k]
			var login int64
			if p.Login != nil {
				login = int64(*p.Login)
			}
			last := max(seen.Seen, login)
			if last < guildActivityStart {
				continue
			}
			m := gMember{Name: p.Name, Level: p.Level, Race: p.Race, Zone: seen.Zone, Seen: last, Realm: p.RealmName}
			if m.Level == nil && hasSeen {
				m.Level = seen.Level
			}
			if m.Race == nil && hasSeen {
				m.Race = seen.Race
			}
			cid := 0
			if p.ClassID != nil {
				cid = int(*p.ClassID)
			}
			if cf, ok := classFiles[cid]; ok {
				m.CF = &cf
			} else if hasSeen {
				m.CF = seen.CF
			}
			u := s.characterPath(ed, source, sv(p.PublicID))
			m.URL = &u
			if !hasSeen {
				storedOrder = append(storedOrder, k)
			}
			stored[k] = m
		}
		for _, k := range storedOrder {
			members = append(members, stored[k])
		}
	default:
		return nil
	}
	g.Members = members
	for _, m := range members {
		g.LastT = max(g.LastT, m.Seen)
	}
	sortMembers(g.Members, true)
	return nil
}

// memberCharacterURLs is guild_member_character_urls(): lower-case name -> page path.
func (s *Server) memberCharacterURLs(ctx context.Context, ed *store.Edition, source string, g *gRoster) (map[string]string, error) {
	out := map[string]string{}
	var names []string
	seen := map[string]bool{}
	for _, m := range g.Members {
		n := strings.ToLower(m.Name)
		if n != "" && !seen[n] {
			seen[n] = true
			names = append(names, n)
		}
	}
	var ids map[string]string
	var err error
	if source == "forever" {
		m := reCamwowRegion.FindStringSubmatch(g.Game)
		if m == nil {
			return out, nil
		}
		region := strings.ToLower(m[1])
		if region == "au" {
			region = "us"
		}
		ids, err = s.store.ForeverCharacterIDs(ctx, region, names)
	} else {
		if !armorySources[source] {
			return out, nil
		}
		var region *string
		if m := reRealmRegion.FindStringSubmatch(g.Realm); m != nil {
			r := strings.ToLower(m[1])
			region = &r
		}
		guildName, guildRealm, ok := strings.Cut(g.Name, "-")
		var realmKey *string
		if ok {
			k := guildRealmKey(guildRealm)
			realmKey = &k
		}
		ids, err = s.store.ArmoryCharacterIDs(ctx, source, plainRealmName(g.Realm), names, region, guildName, realmKey)
	}
	for n, id := range ids {
		out[n] = s.characterPath(ed, source, id)
	}
	return out, err
}

// guildRoster is guild_roster(): nil when the edition has no guild with this id.
func (s *Server) guildRoster(ctx context.Context, ed *store.Edition, id string) (*gRoster, error) {
	source := ed.Key
	var matches []store.GuildMatch
	if source == "mop-classic" && (id == trueFreedomID || id == trueFreedomAliasID) {
		matches = []store.GuildMatch{{Game: trueFreedomHome[0], Guild: trueFreedomHome[1], ID: trueFreedomID},
			{Game: trueFreedomAlias[0], Guild: trueFreedomAlias[1], ID: trueFreedomID}}
	} else {
		var err error
		if matches, err = s.store.CensusGuildMatches(ctx, source, id); err != nil {
			return nil, err
		}
	}
	var imported *gRoster
	if len(matches) == 0 {
		cat, err := s.armoryGuildCatalog(ctx, source)
		if err != nil {
			return nil, err
		}
		if g, ok := cat[id]; ok {
			imported = &g
			matches = []store.GuildMatch{{Game: g.Game, Guild: g.Name, ID: id}}
		}
	}
	if len(matches) == 0 {
		return nil, nil
	}
	current := matches[0].ID
	games, guilds := make([]string, len(matches)), make([]string, len(matches))
	for i, m := range matches {
		games[i], guilds[i] = m.Game, m.Guild
	}
	rows, err := s.store.CensusGuildMembers(ctx, source, games, guilds)
	if err != nil {
		return nil, err
	}
	connected := source == "mop-classic"
	g := rostersFromRows(source, current, rows, connected, nil)
	if g == nil {
		if imported == nil {
			cat, err := s.armoryGuildCatalog(ctx, source)
			if err != nil {
				return nil, err
			}
			if c, ok := cat[id]; ok {
				imported = &c
			}
		}
		if imported == nil {
			return nil, nil
		}
		c := *imported
		c.Specs = []gSpec{}
		g = &c
	}
	if err := s.applyMembership(ctx, ed, source, g); err != nil {
		return nil, err
	}
	var specs []store.GuildSpec
	have := false
	switch source {
	case "forever":
		specs, have, err = s.foreverGuildSpecs(ctx, ed, g)
	case "classic", "sod", "hardcore", "mop-classic", "retail":
		specs, have, err = s.classicGuildSpecs(ctx, ed, source, g)
	case "classic-progression":
		var refresh bool
		if refresh, err = s.store.GuildHasArmoryRefresh(ctx, source, current); err == nil && refresh {
			specs, have, err = s.classicGuildSpecs(ctx, ed, source, g)
		}
	}
	if err != nil {
		return nil, err
	}
	if have {
		g.Specs = []gSpec{}
		for _, sp := range specs {
			g.Specs = append(g.Specs, gSpec{sp.Class, sp.Spec, sp.N})
		}
		g.ArmorySpecs = true
	} else if !g.Official {
		var active []store.GuildMemberRow
		for _, r := range rows {
			if r.LastSeen != nil && *r.LastSeen >= guildActivityStart {
				active = append(active, r)
			}
		}
		specOf, err := s.guildMemberSpecs(ctx, source, active, connected)
		if err != nil {
			return nil, err
		}
		g.Specs = []gSpec{}
		if r := rostersFromRows(source, current, active, connected, specOf); r != nil {
			g.Specs = r.Specs
		}
	}
	return g, nil
}

func (s *Server) memberPageIDs(ctx context.Context, ed *store.Edition, source string, g *gRoster) ([]string, error) {
	var urls []string
	if g.Official {
		for _, m := range g.Members {
			if m.URL != nil && *m.URL != "" {
				urls = append(urls, *m.URL)
			}
		}
	} else {
		if g.memberURLs == nil {
			byName, err := s.memberCharacterURLs(ctx, ed, source, g)
			if err != nil {
				return nil, err
			}
			g.memberURLs = byName
		}
		for _, m := range g.Members {
			if u, ok := g.memberURLs[strings.ToLower(m.Name)]; ok {
				urls = append(urls, u)
			}
		}
	}
	seen := map[string]bool{}
	var ids []string
	for _, u := range urls {
		id := path.Base(strings.TrimRight(u, "/"))
		if !seen[id] {
			seen[id] = true
			ids = append(ids, id)
		}
	}
	return ids, nil
}

// foreverGuildSpecs is forever_guild_armory_specs().
func (s *Server) foreverGuildSpecs(ctx context.Context, ed *store.Edition, g *gRoster) ([]store.GuildSpec, bool, error) {
	m := reGuildIdentScope.FindStringSubmatch(g.Scope)
	if m == nil {
		return nil, false, nil
	}
	ids, err := s.memberPageIDs(ctx, ed, "forever", g)
	if err != nil || len(ids) == 0 {
		return nil, false, err
	}
	rows, ok, err := s.store.ForeverGuildArmorySpecs(ctx, strings.ToLower(m[1]), ids)
	if err != nil || !ok {
		return nil, false, err
	}
	byName := map[string]string{}
	for cf, meta := range classMeta {
		byName[strings.ToLower(meta[0])] = cf
	}
	out := []store.GuildSpec{}
	for _, r := range rows {
		if cf, ok := byName[strings.ToLower(r.Class)]; ok {
			out = append(out, store.GuildSpec{Class: cf, Spec: r.Spec, N: r.N})
		}
	}
	return out, true, nil
}

// classicGuildSpecs is classic_guild_armory_specs(): no result when no member has an Armory build.
func (s *Server) classicGuildSpecs(ctx context.Context, ed *store.Edition, source string, g *gRoster) ([]store.GuildSpec, bool, error) {
	ids, err := s.memberPageIDs(ctx, ed, source, g)
	if err != nil || len(ids) == 0 {
		return nil, false, err
	}
	rows, ok, err := s.store.ClassicGuildArmorySpecs(ctx, source, ids)
	if err != nil || !ok {
		return nil, false, err
	}
	var out []store.GuildSpec
	for _, r := range rows {
		cid, _ := strconv.Atoi(r.Class)
		if cf, ok := classFiles[cid]; ok {
			out = append(out, store.GuildSpec{Class: cf, Spec: r.Spec, N: r.N})
		}
	}
	return out, len(out) > 0, nil
}

// guildMemberSpecs is guild_member_specs(): "game\tcharacter key" -> classification of recent inspections.
func (s *Server) guildMemberSpecs(ctx context.Context, source string, rows []store.GuildMemberRow, connected bool) (map[string]string, error) {
	var keys []string
	seen := map[string]bool{}
	for _, r := range rows {
		if k := sv(r.Ckey); k != "" && !seen[k] {
			seen[k] = true
			keys = append(keys, k)
		}
	}
	out := map[string]string{}
	if len(keys) == 0 {
		return out, nil
	}
	inspects, latest, err := s.store.GuildInspects(ctx, source, keys)
	if err != nil {
		return nil, err
	}
	var aliases map[string]string
	if !connected {
		if aliases, err = s.store.CollectionAliases(ctx); err != nil {
			return nil, err
		}
	}
	for _, r := range inspects {
		if r.CapturedAt < latest-14*86400 || sv(r.Game) == "" || r.Ckey == nil {
			continue
		}
		class, hybrid, _, _ := describeBuild(sv(r.ClassFile), r.SpecID, listFromNodes(sv(r.Nodes)), source)
		if class == "Unknown build" {
			continue
		}
		key := ""
		if !connected {
			key = *r.Game
			if a, ok := aliases[key]; ok {
				key = a
			}
		}
		key += "\t" + *r.Ckey
		if _, ok := out[key]; !ok {
			if hybrid {
				class += " Hybrid"
			}
			out[key] = class
		}
	}
	return out, nil
}

// ---------------------------------------------------------------- page

type guildRosterPage struct {
	Name, Faction, Subtitle, Stamp, AvgLevel, FirstSeen, LastSeen, Inspected string
	Members                                                                  int64
	MaxLevel                                                                 int
	Official, ArmorySpecs                                                    bool
	Vars                                                                     map[string]string
}

func phpDate(t int64) string { return time.Unix(t, 0).UTC().Format("Jan 2, 2006") }

func (s *Server) guildRosterModel(ctx context.Context, ed *store.Edition, id string) (*guildRosterPage, error) {
	g, err := s.guildRoster(ctx, ed, id)
	if err != nil || g == nil {
		return nil, err
	}
	var urls map[string]string
	if !g.Official {
		if g.memberURLs != nil {
			urls = g.memberURLs
		} else if urls, err = s.memberCharacterURLs(ctx, ed, ed.Key, g); err != nil {
			return nil, err
		}
	}
	classes, races := orderedCounter{}, orderedCounter{}
	colors := orderedStrings{}
	colorAt := map[string]int{}
	setColor := func(name, cf string) {
		c := "#C0C0C0"
		if m, ok := classMeta[cf]; ok {
			c = "#" + m[1]
		}
		if i, ok := colorAt[name]; ok {
			colors[i][1] = c
			return
		}
		colorAt[name] = len(colors)
		colors = append(colors, [2]string{name, c})
	}
	var levels []int64
	for _, m := range g.Members {
		if m.CF != nil {
			classes.add(className(*m.CF))
			setColor(className(*m.CF), *m.CF)
		}
		if sv(m.Race) != "" {
			races.add(*m.Race)
		}
		if m.Level != nil && *m.Level != 0 {
			levels = append(levels, *m.Level)
		}
	}
	var maxL, sum int64
	for _, l := range levels {
		maxL = max(maxL, l)
		sum += l
	}
	bands := orderedCounter{}
	for _, l := range levels {
		band := strconv.FormatInt(maxL, 10)
		if l != maxL {
			lo := (l-1)/10*10 + 1
			band = strconv.FormatInt(lo, 10) + "–" + strconv.FormatInt(min(maxL-1, (l-1)/10*10+10), 10)
		}
		bands.add(band)
	}
	sort.SliceStable(bands.keys, func(i, j int) bool { return bandKey(bands.keys[i]) > bandKey(bands.keys[j]) })
	members := make([][]any, 0, len(g.Members))
	for _, m := range g.Members {
		var cls, seen, url any
		if m.CF != nil {
			cls = className(*m.CF)
		}
		if m.Seen != 0 {
			seen = time.Unix(m.Seen, 0).UTC().Format("2006-01-02")
		}
		if m.URL != nil {
			url = *m.URL
		} else if u, ok := urls[strings.ToLower(m.Name)]; ok {
			url = u
		}
		members = append(members, []any{m.Name, m.Level, m.Race, cls, m.Zone, seen, url, m.Realm})
	}
	specs := make([][]any, 0, len(g.Specs))
	inspected := 0
	for _, sp := range g.Specs {
		specs = append(specs, []any{className(sp.CF), sp.Spec, sp.N})
		setColor(className(sp.CF), sp.CF)
		inspected += sp.N
	}
	p := &guildRosterPage{Name: guildDisplayName(g.Name), Faction: g.Faction, Members: int64(len(g.Members)), MaxLevel: int(maxL),
		Official: g.Official, ArmorySpecs: g.ArmorySpecs, Inspected: commas(int64(inspected)), AvgLevel: "0", FirstSeen: "—", LastSeen: "—"}
	if len(levels) > 0 {
		p.AvgLevel = phpNum(phpRound(float64(sum)/float64(len(levels)), 1))
	}
	if g.FirstT != 0 {
		p.FirstSeen = phpDate(g.FirstT)
	}
	if g.LastT != 0 {
		p.LastSeen = phpDate(g.LastT)
	}
	p.Subtitle = editionSubtitle(ed) + " · " + strings.ToUpper(g.Faction)
	realmCell, colspan := "", "6"
	if g.Official {
		realmCell, colspan = "<td>${realm ? esc(realm) : '—'}</td>", "7"
	}
	p.Vars = map[string]string{"members": jsData(members), "classes": classes.sorted().js(), "races": races.sorted().js(), "bands": bands.js(),
		"specs": jsData(specs), "armorySpecs": strconv.FormatBool(g.ArmorySpecs), "classColor": jsData(colors),
		"allianceRaces": jsData(guildRaceAlliance), "realmCell": realmCell, "colspan": colspan}
	return p, nil
}

// orderedCounter counts keys in first-seen order and sorts by count like PHP's stable arsort().
type orderedCounter struct {
	keys []string
	n    map[string]int
}

func (c *orderedCounter) add(k string) {
	if c.n == nil {
		c.n = map[string]int{}
	}
	if _, ok := c.n[k]; !ok {
		c.keys = append(c.keys, k)
	}
	c.n[k]++
}

func (c orderedCounter) sorted() orderedCounter {
	keys := append([]string(nil), c.keys...)
	sort.SliceStable(keys, func(i, j int) bool { return c.n[keys[i]] > c.n[keys[j]] })
	return orderedCounter{keys, c.n}
}

func (c orderedCounter) js() string {
	var b strings.Builder
	b.WriteString("{")
	for i, k := range c.keys {
		if i > 0 {
			b.WriteString(",")
		}
		b.WriteString(jsData(k) + ":" + strconv.Itoa(c.n[k]))
	}
	b.WriteString("}")
	return b.String()
}

func (s *Server) guildRosterPage(w http.ResponseWriter, r *http.Request) {
	ed, err := s.edition(r)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	id := r.PathValue("id")
	if !reGuildIDPath.MatchString(id) {
		s.fail(w, r, store.ErrNotFound)
		return
	}
	p, err := cached(s, w, r, "skin:guildroster:"+ed.Key+":"+id, func(ctx context.Context) (*guildRosterPage, error) {
		return s.guildRosterModel(ctx, &ed, id)
	})
	if err != nil {
		s.fail(w, r, err)
		return
	}
	if p == nil {
		s.fail(w, r, store.ErrNotFound)
		return
	}
	p.Stamp = "Last seen: " + p.LastSeen + " · Page generated: " + utcStamp(time.Now())
	s.render(w, r, view{tmpl: "guild", title: p.Name + " – " + p.Faction + " Guild Roster – WoWCensus", pageKey: "guilds", ed: &ed, body: p,
		desc:   "Characters seen in the " + seoLabel(ed.Label) + " guild <" + p.Name + "> and their class, race and spec mix.",
		script: "guild", vars: p.Vars})
}
