package web

import (
	"context"
	"encoding/json"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"

	"wowcensus.io/go-site/internal/store"
)

// /<edition>/guilds, ported from Wow2008.php guilds_page and GuildMembership.php guild_directory_membership().

type dirGuild struct {
	Name    string `json:"name"`
	Members int    `json:"members"`
	Realm   string `json:"realm"`
	Faction string `json:"faction"`
	Game    string `json:"game"`
}

type guildViewData struct {
	Guilds     []dirGuild `json:"guilds"`
	GuildCount *int       `json:"guildCount"`
	Guilded    int64      `json:"guildedCharacters"`
	Surveyed   int64      `json:"surveyedCharacters"`
	LastT      int64      `json:"lastT"`
	Realms     []string   `json:"realms"`
}

type dirRow struct {
	members *int
	fetched time.Time
}

func identKey(i *store.GuildIdentity) string {
	return i.Region + "\t" + i.RealmKey + "\t" + i.NameKey + "\t" + i.Faction
}

// guildDirectory is guild_directory_membership(): guilds with active members, largest first.
func (s *Server) guildDirectory(ctx context.Context, source, _ string, guilds []dirGuild) ([]dirGuild, error) {
	known := map[string]bool{}
	for _, g := range guilds {
		known[guildIDFor(source, g.Game, g.Name)] = true
	}
	cat, err := s.armoryGuildCatalog(ctx, source)
	if err != nil {
		return nil, err
	}
	var extra []string
	for id := range cat {
		if !known[id] {
			extra = append(extra, id)
		}
	}
	sort.Strings(extra)
	for _, id := range extra {
		g := cat[id]
		guilds = append(guilds, dirGuild{Name: g.Name, Realm: g.Realm, Faction: g.Faction, Game: g.Game})
	}
	identity := func(g dirGuild) *store.GuildIdentity {
		return guildIdentity(source, &gRoster{Name: g.Name, Realm: g.Realm, Faction: g.Faction, Scope: guildScope(source, g.Game)})
	}
	snaps, err := s.store.RosterSnapshots(ctx, source)
	if err != nil {
		return nil, err
	}
	forever := source == "forever"
	var req []store.RosterRequest
	reqSeen := map[string]bool{}
	snapKeys := make([][]string, len(snaps))
	for i, x := range snaps {
		if x.Region == nil || *x.Region == "" {
			continue
		}
		var roster []rosterEntry
		if err := json.Unmarshal([]byte(x.Members), &roster); err != nil {
			return nil, err
		}
		keys := []string{}
		dup := map[string]bool{}
		for _, e := range roster {
			name, realmKey := e.nameRealm(forever)
			if e.Character.ID == 0 || name == "" {
				continue
			}
			k := *x.Region + ":" + strconv.FormatInt(e.Character.ID, 10)
			if !dup[k] {
				dup[k] = true
				keys = append(keys, k)
			}
			if !reqSeen[k] {
				reqSeen[k] = true
				req = append(req, store.RosterRequest{Region: *x.Region, CharacterID: e.Character.ID, NameKey: strings.ToLower(name), RealmKey: realmKey})
			}
		}
		snapKeys[i] = keys
	}
	activity, err := s.store.RosterActivity(ctx, source, req, guildActivityStart)
	if err != nil {
		return nil, err
	}
	byID := map[string]dirRow{}
	byIdentity := map[string]dirRow{}
	for i, x := range snaps {
		row := dirRow{fetched: x.FetchedAt}
		if snapKeys[i] != nil {
			n := 0
			for _, k := range snapKeys[i] {
				if _, ok := activity[k]; ok {
					n++
				}
			}
			row.members = &n
		}
		byID[x.GuildID] = row
		if !forever && sv(x.Region) != "" && sv(x.RealmSlug) != "" && sv(x.GuildName) != "" && sv(x.Faction) != "" {
			key := *x.Region + "\t" + guildRealmKey(*x.RealmSlug) + "\t" + strings.ToLower(*x.GuildName) + "\t" + *x.Faction
			if old, ok := byIdentity[key]; !ok || x.FetchedAt.After(old.fetched) {
				byIdentity[key] = row
			}
		}
	}
	wanted := map[string]bool{}
	for _, g := range guilds {
		if id := identity(g); id != nil {
			wanted[identKey(id)] = true
		}
	}
	counts, ok, err := s.store.RosterActiveCounts(ctx, source, guildActivityStart)
	if err != nil {
		return nil, err
	}
	if ok {
		for _, c := range counts {
			key := c.Region + "\t" + c.RealmKey + "\t" + c.NameKey + "\t" + c.Faction
			if !wanted[key] {
				continue
			}
			var at time.Time
			if c.FetchedAt != nil {
				at = *c.FetchedAt
			}
			if old, ok := byIdentity[key]; ok && at.Unix() <= old.fetched.Unix() {
				continue
			}
			n := c.Members
			byIdentity[key] = dirRow{members: &n, fetched: at}
		}
	}
	censusCounts, err := s.store.CensusGuildActive(ctx, source)
	if err != nil {
		return nil, err
	}
	profileCounts := map[string]int{}
	if !forever {
		pc, _, err := s.store.ProfileActiveCounts(ctx, source, guildActivityStart)
		if err != nil {
			return nil, err
		}
		for _, p := range pc {
			profileCounts[p.Region+"\t"+p.RealmKey+"\t"+p.NameKey+"\t"+p.Faction] = p.Members
		}
	}
	type slot struct {
		g        dirGuild
		priority [4]int
	}
	var order []string
	dir := map[string]*slot{}
	put := func(k string, g dirGuild, pr [4]int) {
		if d, ok := dir[k]; ok {
			d.g, d.priority = g, pr
			return
		}
		order = append(order, k)
		dir[k] = &slot{g, pr}
	}
	for _, g := range guilds {
		id := guildIDFor(source, g.Game, g.Name)
		row, hasRow := byID[id]
		ident := identity(g)
		key := ""
		if ident != nil {
			key = identKey(ident)
		}
		auto, hasAuto := byIdentity[key]
		if hasAuto && (!hasRow || auto.fetched.After(row.fetched)) {
			row, hasRow = auto, true
		}
		if hasRow && row.members != nil {
			g.Members = *row.members
		} else {
			g.Members = max(censusCounts[g.Game+"\n"+g.Name], profileCounts[key])
		}
		if g.Members == 0 {
			continue
		}
		if forever || key == "" {
			put("id:"+id, g, [4]int{})
			continue
		}
		home := 0
		if guildRealmKey(plainRealmName(g.Realm)) == ident.RealmKey {
			home = 1
		}
		pr := [4]int{0, 0, g.Members, home}
		if _, ok := byID[id]; ok {
			pr[0] = 1
		}
		if hasAuto {
			pr[1] = home
		}
		if d, ok := dir["k:"+key]; ok && !priorityLess(d.priority, pr) {
			continue
		}
		put("k:"+key, g, pr)
	}
	out := make([]dirGuild, 0, len(order))
	for _, k := range order {
		out = append(out, dir[k].g)
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].Members != out[j].Members {
			return out[i].Members > out[j].Members
		}
		return out[i].Name < out[j].Name
	})
	return out, nil
}

func priorityLess(a, b [4]int) bool {
	for i := range a {
		if a[i] != b[i] {
			return a[i] < b[i]
		}
	}
	return false
}

type guildsIndexPage struct {
	Subtitle, Updated, InGuild, Covers string
	GuildCount, Guilded, Surveyed      int64
	Raw, GuildBase, RealmNames, Colors string
}

func (s *Server) guildsIndexModel(ctx context.Context, ed *store.Edition) (*guildsIndexPage, error) {
	source := ed.Key
	guilds, err := s.guildsFromCounts(ctx, source)
	if err != nil {
		return nil, err
	}
	header, err := s.store.GuildCensusHeader(ctx, source)
	if err != nil {
		return nil, err
	}
	var snap guildViewData
	snap.Guilded = header.Guilded
	snap.Surveyed = header.Surveyed
	snap.LastT = header.LastT
	snap.Guilds = guilds
	if header.Guilds != 0 {
		n := int(header.Guilds)
		snap.GuildCount = &n
	}
	groupLabels := map[string]string{}
	var groupOrder []string
	if source == "forever" {
		for i, g := range guilds {
			if key, label, ok := foreverRealmGroup(g.Realm); ok {
				if _, seen := groupLabels[key]; !seen {
					groupOrder = append(groupOrder, key)
				}
				groupLabels[key] = label
				guilds[i].Realm = key
			} else if region, ruleset, ok := strings.Cut(g.Realm, ":"); ok && ruleset != "" && !strings.Contains(ruleset, ":") {
				if _, seen := groupLabels[g.Realm]; !seen {
					groupOrder = append(groupOrder, g.Realm)
				}
				groupLabels[g.Realm] = strings.ToUpper(region) + " " + ruleset
			}
		}
	}
	type ranked struct {
		dirGuild
		rank int
	}
	var top []ranked
	perRealm := map[string]int{}
	i := 0
	for _, g := range guilds {
		if g.Faction != "Alliance" && g.Faction != "Horde" {
			continue
		}
		perRealm[g.Realm+"|"+g.Faction]++
		if i < 100 || perRealm[g.Realm+"|"+g.Faction] <= 25 {
			top = append(top, ranked{g, i + 1})
		}
		i++
	}
	var realms []string
	seenRealm := map[string]bool{}
	for _, pass := range []bool{true, false} {
		for _, g := range top {
			if (!pass || g.rank <= 100) && !seenRealm[g.Realm] {
				seenRealm[g.Realm] = true
				realms = append(realms, g.Realm)
			}
		}
	}
	var rest []string
	for _, r := range realms {
		if _, ok := groupLabels[r]; !ok {
			rest = append(rest, r)
		}
	}
	labels := map[string]string{}
	labelOrder := append([]string(nil), groupOrder...)
	for k, v := range groupLabels {
		labels[k] = v
	}
	for _, r := range rest {
		labels[r] = r
		labelOrder = append(labelOrder, r)
	}
	keys := map[string]string{}
	names, colors := orderedStrings{}, orderedStrings{}
	for i, r := range realms {
		k := "r" + strconv.Itoa(i)
		keys[r] = k
		names = append(names, [2]string{k, labels[r]})
		colors = append(colors, [2]string{k, realmPalette[i%len(realmPalette)]})
	}
	lines := make([]string, 0, len(top))
	rep := strings.NewReplacer("|", "¦", "\n", " ")
	for _, g := range top {
		lines = append(lines, rep.Replace(guildDisplayName(g.Name))+"|"+keys[g.Realm]+"|"+facKey(g.Faction)+"|"+strconv.Itoa(g.Members)+
			"|"+guildIDFor(source, g.Game, g.Name)+"|"+strconv.Itoa(g.rank))
	}
	p := &guildsIndexPage{Subtitle: editionSubtitle(ed), Guilded: snap.Guilded, Surveyed: snap.Surveyed, Updated: "—", InGuild: "0",
		Raw: jsData(strings.Join(lines, "\n")), GuildBase: jsData(edURL(ed, "guilds") + "/"), RealmNames: jsData(names), Colors: jsData(colors)}
	p.GuildCount = int64(len(snap.Guilds))
	if snap.GuildCount != nil {
		p.GuildCount = int64(*snap.GuildCount)
	}
	if snap.Surveyed != 0 {
		p.InGuild = phpNum(phpRound(100*float64(snap.Guilded)/float64(snap.Surveyed), 1))
	}
	if snap.LastT != 0 {
		p.Updated = time.Unix(snap.LastT, 0).UTC().Format("2006-01-02")
	}
	if len(labelOrder) <= 6 {
		list := make([]string, len(labelOrder))
		for i, r := range labelOrder {
			list[i] = labels[r]
		}
		p.Covers = " · covers " + strings.Join(list, ", ")
	}
	return p, nil
}

// mergeMopGuilds is merge_guild_list() for MoP Classic: the True Freedom alias folds into its home guild.
func mergeMopGuilds(guilds []dirGuild) []dirGuild {
	var order []string
	merged := map[string]*dirGuild{}
	for _, g := range guilds {
		game, name := guildCanonical("mop-classic", g.Game, g.Name)
		if game != g.Game {
			g.Game, g.Name, g.Realm = game, name, "us:mop-classic:Pagle"
		}
		id := guildIDFor("mop-classic", game, name)
		if m, ok := merged[id]; ok {
			m.Members += g.Members
			continue
		}
		c := g
		merged[id] = &c
		order = append(order, id)
	}
	out := make([]dirGuild, 0, len(order))
	for _, id := range order {
		out = append(out, *merged[id])
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].Members != out[j].Members {
			return out[i].Members > out[j].Members
		}
		return out[i].Name < out[j].Name
	})
	return out
}

// guildsFromCounts reads wc.census_cnt_guild by index: the 100 largest guilds,
// plus each collection's own top 25, in member order.
func (s *Server) guildsFromCounts(ctx context.Context, source string) ([]dirGuild, error) {
	top, err := s.store.TopGuildCounts(ctx, source, nil, 100)
	if err != nil {
		return nil, err
	}
	var games []string
	seenGame := map[string]bool{}
	for _, row := range top {
		if seenGame[row.CGame] {
			continue
		}
		seenGame[row.CGame] = true
		games = append(games, row.CGame)
	}
	per, err := s.store.RealmGuildCountsFor(ctx, source, games, 25)
	if err != nil {
		return nil, err
	}
	seen := map[string]bool{}
	var guilds []dirGuild
	add := func(rows []store.GuildCount) {
		for _, row := range rows {
			id := row.CGame + "\n" + row.Guild
			if seen[id] {
				continue
			}
			seen[id] = true
			guilds = append(guilds, guildCountRow(row))
		}
	}
	add(top)
	add(per)
	if source == "mop-classic" {
		guilds = mergeMopGuilds(guilds)
	}
	sort.SliceStable(guilds, func(i, j int) bool {
		if guilds[i].Members != guilds[j].Members {
			return guilds[i].Members > guilds[j].Members
		}
		if guilds[i].Name != guilds[j].Name {
			return guilds[i].Name < guilds[j].Name
		}
		return guilds[i].Game < guilds[j].Game
	})
	return guilds, nil
}

// guildScope is one realm and faction of the guild list. WoW: Forever reads
// wc.census_cnt_guild_scope, so each row's game is already "forever:region:ruleset:faction".
// The header is the edition totals row.
func (s *Server) guildScope(ctx context.Context, ed *store.Edition, realm, faction string) (*guildViewData, error) {
	header, err := s.store.GuildCensusHeader(ctx, ed.Key)
	if err != nil {
		return nil, err
	}
	var rows []store.GuildCount
	if realm == "all" && faction == "all" {
		rows, err = s.store.TopGuildCounts(ctx, ed.Key, nil, 100)
	} else {
		var games []string
		games, err = s.store.GuildCollections(ctx, ed.Key)
		if err != nil {
			return nil, err
		}
		var match []string
		for _, g := range games {
			if cgameMatches(g, realm, faction) {
				match = append(match, g)
			}
		}
		rows, err = s.store.RealmGuildCountsFor(ctx, ed.Key, match, 100)
	}
	if err != nil {
		return nil, err
	}
	snap := &guildViewData{Guilded: header.Guilded, Surveyed: header.Surveyed, LastT: header.LastT}
	if header.Guilds != 0 && realm == "all" && faction == "all" {
		n := int(header.Guilds)
		snap.GuildCount = &n
	}
	seenRealm := map[string]bool{}
	for _, row := range rows {
		g := guildCountRow(row)
		if faction != "all" && g.Faction != faction {
			continue
		}
		snap.Guilds = append(snap.Guilds, g)
		if g.Realm != "" && !seenRealm[g.Realm] {
			seenRealm[g.Realm] = true
			snap.Realms = append(snap.Realms, g.Realm)
		}
	}
	return snap, nil
}

func cgameMatches(cgame, realm, faction string) bool {
	if r, f, ok := scopeParts(cgame); ok {
		if realm != "all" && r != realm && cgame != realm {
			return false
		}
		if faction != "all" && f != faction {
			return false
		}
		return true
	}
	label := cgame
	if strings.HasPrefix(label, "realm:") {
		label = strings.TrimPrefix(label, "realm:")
	}
	name, fac := splitRealm(label)
	if realm != "all" && name != realm && label != realm {
		return false
	}
	if faction != "all" && fac != faction {
		return false
	}
	return true
}

// scopeParts parses a merged Forever scope ("forever:us:PvE:Horde") into the
// realm group key ("us:PvE") and the faction. Other collection names are not scopes.
func scopeParts(cgame string) (realm, faction string, ok bool) {
	rest, found := strings.CutPrefix(cgame, "forever:")
	if !found {
		return "", "", false
	}
	region, rest, ok1 := strings.Cut(rest, ":")
	ruleset, faction, ok2 := strings.Cut(rest, ":")
	if !ok1 || !ok2 || region == "" || ruleset == "" || strings.Contains(faction, ":") {
		return "", "", false
	}
	return region + ":" + ruleset, faction, true
}

func guildCountRow(row store.GuildCount) dirGuild {
	if realm, faction, ok := scopeParts(row.CGame); ok {
		if faction != "Alliance" && faction != "Horde" {
			faction = ""
		}
		return dirGuild{Name: row.Guild, Members: row.Members, Realm: realm, Faction: faction, Game: row.CGame}
	}
	label := row.CGame
	if i := strings.LastIndex(row.CGame, ":"); i >= 0 {
		label = row.CGame[i+1:]
	}
	realm, faction := splitRealm(label)
	if faction != "Alliance" && faction != "Horde" {
		faction = ""
	}
	return dirGuild{Name: row.Guild, Members: row.Members, Realm: realm, Faction: faction, Game: row.CGame}
}

func (s *Server) guildsIndex(w http.ResponseWriter, r *http.Request) {
	ed, err := s.edition(r)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	p, err := cached(s, w, r, "skin:guildsindex:"+ed.Key, func(ctx context.Context) (*guildsIndexPage, error) {
		return s.guildsIndexModel(ctx, &ed)
	})
	if err != nil {
		s.fail(w, r, err)
		return
	}
	stamp := "Updated: " + p.Updated + " · Page generated: " + utcStamp(time.Now())
	label := seoLabel(ed.Label)
	s.render(w, r, view{tmpl: "guilds", title: label + " Guilds by Realm – WoWCensus", pageKey: "guilds", ed: &ed,
		verify: true, canonical: "/" + ed.Dir + "/guilds", markdown: "/" + ed.Dir + "/guilds.md",
		desc: label + " guild activity by realm and faction: the guilds with the most characters seen and how large they are, from sampled /who results.",
		body: struct {
			*guildsIndexPage
			Stamp string
		}{p, stamp},
		script: "guilds", vars: map[string]string{"raw": p.Raw, "guildBase": p.GuildBase, "realmNames": p.RealmNames, "realmColors": p.Colors}})
}
