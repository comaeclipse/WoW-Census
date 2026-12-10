package web

import (
	"context"
	_ "embed"
	"encoding/json"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"

	"wowcensus.io/go-site/internal/store"
)

// The professions pages (Professions.php professions_model_build, Wow2008.php professions_page / profession_page).

type profDef struct {
	Slug, Name, Kind, Role, Icon, Crafter, Blurb string
	Cats                                         []string
	Names                                        *regexp.Regexp
}

func pd(slug, name, kind, role, icon, crafter, blurb string, cats []string, names string) profDef {
	d := profDef{Slug: slug, Name: name, Kind: kind, Role: role, Icon: icon, Crafter: crafter, Blurb: blurb, Cats: cats}
	if names != "" {
		d.Names = regexp.MustCompile(names)
	}
	return d
}

var classicProfessions = []profDef{
	pd("alchemy", "Alchemy", "primary", "Crafting", "trade_alchemy", "Alchemy", "Brews potions, elixirs and transmutes from herbs gathered in the wild.", []string{"Herbs"}, `^(Empty|Leaded|Crystal|Imbued) Vial$`),
	pd("blacksmithing", "Blacksmithing", "primary", "Crafting", "inv_hammer_20", "Blacksmithing", "Hammers bars and stone into mail, plate, weapons and sharpening stones.", []string{"Ore & Bars"}, `(Flux|^Elemental (Earth|Fire))$`),
	pd("enchanting", "Enchanting", "primary", "Crafting", "inv_enchant_dustarcane", "Enchanting", "Disenchants magic gear into dust and essences, then binds them onto armor and weapons.", []string{"Enchanting Mats"}, `^(Simple Wood|Star Wood)$`),
	pd("engineering", "Engineering", "primary", "Crafting", "trade_engineering", "Engineering", "Builds bombs, scopes, gadgets and goggles out of metal parts and blasting powder.", []string{"Engineering Supplies", "Ore & Bars"}, ""),
	pd("leatherworking", "Leatherworking", "primary", "Crafting", "inv_misc_armorkit_17", "Leatherworking", "Cures hides into leather and mail armor, armor kits and bags.", []string{"Leather & Hides"}, `(Thread|Dye|^Salt)$`),
	pd("tailoring", "Tailoring", "primary", "Crafting", "inv_fabric_silk_02", "Tailoring", "Weaves cloth dropped by humanoids into robes, cloth armor, shirts and bags.", []string{"Cloth"}, `(Dye|^Bleach)$`),
	pd("herbalism", "Herbalism", "primary", "Gathering", "inv_misc_flower_02", "", "Picks herbs from the world for alchemists and scribes.", []string{"Herbs"}, ""),
	pd("mining", "Mining", "primary", "Gathering", "inv_pick_02", "Mining", "Digs ore and gems from mineral veins and smelts ore into bars.", []string{"Ore & Bars"}, `^(Aquamarine|Jade|Malachite|Moss Agate|Tigerseye|Shadowgem|Lesser Moonstone|Citrine|Star Ruby|Azerothian Diamond|Blue Sapphire|Large Opal|Huge Emerald|Arcane Crystal|Elemental Earth)$`),
	pd("skinning", "Skinning", "primary", "Gathering", "inv_misc_pelt_wolf_01", "", "Strips leather, hides and scales from slain beasts.", []string{"Leather & Hides"}, ""),
	pd("cooking", "Cooking", "secondary", "Secondary", "inv_misc_food_14", "Cooking", "Turns meat, fish and spices into food that restores health and grants buffs.", []string{"Cooking Ingredients"}, `(Spices|^Simple Flour|^Small Egg)$`),
	pd("first-aid", "First Aid", "secondary", "Secondary", "spell_holy_sealofsacrifice", "First Aid", "Sews cloth into bandages and makes anti-venoms.", nil, `^(Linen Cloth|Wool Cloth|Silk Cloth|Mageweave Cloth|Runecloth|Felcloth|Small Venom Sac|Large Venom Sac)$`),
	pd("fishing", "Fishing", "secondary", "Secondary", "trade_fishing", "", "Reels in fish for cooks and alchemists, plus the odd clam and trophy catch.", nil, `^(Raw .+|Oily Blackmouth|Firefin Snapper|Stonescale Eel|Whimsyfin|Deviate Fish|Sickly Looking Fish|\d+ Pound .+)$`),
}

var retailProfessions = []profDef{
	pd("alchemy", "Alchemy", "primary", "Crafting", "trade_alchemy", "Alchemy", "Creates potions, phials, cauldrons and transmuted materials.", []string{"Herbs"}, `(?i)(Vial|Potion|Phial|Cauldron)`),
	pd("blacksmithing", "Blacksmithing", "primary", "Crafting", "inv_hammer_20", "Blacksmithing", "Forges plate armor, weapons, tools and alloys.", []string{"Ore & Bars", "Metal & Stone"}, `(?i)(Flux|Alloy|Whetstone)`),
	pd("enchanting", "Enchanting", "primary", "Crafting", "inv_enchant_dustarcane", "Enchanting", "Turns magical materials into equipment enchantments and finishing reagents.", []string{"Enchanting Mats", "Enchanting"}, `(?i)(Dust|Shard|Crystal|Enchant)`),
	pd("engineering", "Engineering", "primary", "Crafting", "trade_engineering", "Engineering", "Builds devices, scopes, explosives, toys and profession equipment.", []string{"Engineering Supplies"}, `(?i)(Gear|Bolt|Widget|Blasting|Scope)`),
	pd("herbalism", "Herbalism", "primary", "Gathering", "inv_misc_flower_02", "", "Gathers herbs used by alchemists and scribes.", []string{"Herbs"}, ""),
	pd("inscription", "Inscription", "primary", "Crafting", "10prof_table_inscription01", "Inscription", "Mills herbs and creates inks, missives, contracts and glyphs.", []string{"Inscription"}, `(?i)(Pigment|Ink|Missive|Glyph|Contract)`),
	pd("jewelcrafting", "Jewelcrafting", "primary", "Crafting", "inv_misc_gem_01", "Jewelcrafting", "Cuts gems and crafts rings, necklaces and profession accessories.", []string{"Gems"}, `(?i)(Gem|Setting|Clasp)`),
	pd("leatherworking", "Leatherworking", "primary", "Crafting", "inv_misc_armorkit_17", "Leatherworking", "Crafts leather and mail armor, armor kits and profession equipment.", []string{"Leather & Hides"}, `(?i)(Hide|Leather|Scale|Armor Kit)`),
	pd("mining", "Mining", "primary", "Gathering", "inv_pick_02", "Mining", "Gathers ore, stone and gems from mineral deposits.", []string{"Ore & Bars", "Metal & Stone"}, `(?i)(Ore|Stone)`),
	pd("skinning", "Skinning", "primary", "Gathering", "inv_misc_pelt_wolf_01", "", "Collects leather, hides and scales from beasts.", []string{"Leather & Hides"}, `(?i)(Hide|Leather|Scale)`),
	pd("tailoring", "Tailoring", "primary", "Crafting", "inv_fabric_silk_02", "Tailoring", "Sews cloth armor, bags, bolts and profession equipment.", []string{"Cloth"}, `(?i)(Cloth|Bolt|Thread)`),
	pd("cooking", "Cooking", "secondary", "Secondary", "inv_misc_food_14", "Cooking", "Prepares food and feasts from gathered ingredients.", []string{"Cooking Ingredients"}, `(?i)(Meat|Fish|Spice|Feast)`),
	pd("fishing", "Fishing", "secondary", "Secondary", "trade_fishing", "", "Catches fish and other aquatic materials.", []string{"Fish"}, `(?i)(Fish|Minnow|Eel)`),
}

const professionSource = "forever"

func profByslug(list []profDef, slug string) profDef {
	for _, p := range list {
		if p.Slug == slug {
			return p
		}
	}
	return profDef{}
}

// professionCatalog is Professions.php profession_catalog().
func professionCatalog(source string) []profDef {
	switch source {
	case "retail":
		return retailProfessions
	case "classic-progression":
		return append(append([]profDef{}, classicProfessions...), profByslug(retailProfessions, "jewelcrafting"))
	case "mop-classic":
		return append(append([]profDef{}, retailProfessions...), profByslug(classicProfessions, "first-aid"))
	}
	return classicProfessions
}

// branchFile is item_cache()'s file for an edition's branch (Retail's branch is "").
func branchFile(source string) string {
	if b := editionBranch[source]; b != "" {
		return b
	}
	return "retail"
}

// ---- item recipes and roles

var profRecipePrefix = []struct{ prefix, slug string }{
	{"Plans", "blacksmithing"}, {"Formula", "enchanting"}, {"Schematic", "engineering"}, {"Manual", "first-aid"},
	{"Expert Cookbook", "cooking"}, {"Expert First Aid", "first-aid"}, {"Expert Fishing", "fishing"},
}

var (
	reRecipeName  = regexp.MustCompile(`^(Pattern|Recipe): (.+)$`)
	reLeatherPat  = regexp.MustCompile(`Leather|Scorpid|Whelp|Suede|Hide|Armor Kit|Mail|Kilt|Barbaric|Voodoo|Overalls|Deviate|Chimeric|Dusky|Raptor|Harness|Murloc|Bandit|Living|Wildthorn|Swift Boots|Herbalist|Pilferer|Heavy Earthen|Shadowskin|Guardian|Gem-studded|Hillman|Moonglow|Ball|Quiver|Ammo Pouch`)
	reAlchemyRec  = regexp.MustCompile(`Potion|Elixir|Flask|Transmute|Philosopher|Gift of Arthas|Draught|Rocket Fuel|Oil\b|Elemental`)
	reRecipeAny   = regexp.MustCompile(`(?i)^(Recipe|Pattern|Plans|Formula|Schematic):`)
	reItemPlaceID = regexp.MustCompile(`^item:\d+$`)
)

func professionForRecipe(name string, craftedBy map[string]string) string {
	for _, p := range profRecipePrefix {
		if strings.HasPrefix(name, p.prefix) {
			return p.slug
		}
	}
	m := reRecipeName.FindStringSubmatch(name)
	if m == nil {
		return ""
	}
	prefix, taught := m[1], m[2]
	pair := [2]string{"alchemy", "cooking"}
	if prefix == "Pattern" {
		pair = [2]string{"tailoring", "leatherworking"}
	}
	if c := craftedBy[taught]; c != "" && (c == pair[0] || c == pair[1]) {
		return c
	}
	if prefix == "Pattern" {
		if reLeatherPat.MatchString(taught) {
			return "leatherworking"
		}
		return "tailoring"
	}
	if reAlchemyRec.MatchString(taught) {
		return "alchemy"
	}
	return "cooking"
}

type profRole struct{ slug, role string }

func hasCat(cats []string, c string) bool {
	for _, x := range cats {
		if x == c {
			return true
		}
	}
	return false
}

// editionProfessionRoles is Professions.php edition_profession_roles() (profession_roles() for Forever).
func editionProfessionRoles(source string, catalog []profDef, name, cat, crafter string, craftedBy map[string]string) []profRole {
	var out []profRole
	if source == professionSource {
		if cat == "Recipes" {
			if slug := professionForRecipe(name, craftedBy); slug != "" {
				out = append(out, profRole{slug, "recipes"})
			}
			return out
		}
		for _, p := range classicProfessions {
			if crafter != "" && p.Crafter != "" && p.Crafter == crafter {
				out = append(out, profRole{p.Slug, "crafted"})
			} else if hasCat(p.Cats, cat) || (p.Names != nil && p.Names.MatchString(name)) {
				out = append(out, profRole{p.Slug, "mats"})
			}
		}
		return out
	}
	for _, p := range catalog {
		role := ""
		if crafter != "" && strings.EqualFold(p.Crafter, crafter) {
			role = "crafted"
		} else if hasCat(p.Cats, cat) || (p.Names != nil && p.Names.MatchString(name)) {
			role = "mats"
			if p.Role != "Gathering" && reRecipeAny.MatchString(name) {
				role = "recipes"
			}
		}
		if role != "" {
			out = append(out, profRole{p.Slug, role})
		}
	}
	return out
}

// ---- realm names (Census.php realm_name, Edition.php realm_labels, Realms.php connected realm groups)

//go:embed data/retail-connected-realms.json
var retailConnectedJSON []byte

type crMember struct {
	Name string   `json:"name"`
	Alt  []string `json:"alt"`
}

var retailConnected = sync.OnceValue(func() map[string][][]crMember {
	var raw map[string]json.RawMessage
	_ = json.Unmarshal(retailConnectedJSON, &raw)
	out := map[string][][]crMember{}
	for _, region := range []string{"us", "eu"} {
		var groups []struct {
			Realms []crMember `json:"realms"`
		}
		_ = json.Unmarshal(raw[region], &groups)
		for _, g := range groups {
			out[region] = append(out[region], g.Realms)
		}
	}
	return out
})

func realmMatchSlug(name string) string {
	var b strings.Builder
	for _, r := range name {
		if unicode.IsLetter(r) || unicode.IsNumber(r) {
			b.WriteRune(unicode.ToLower(r))
		}
	}
	return b.String()
}

var retailConnectedIndex = sync.OnceValue(func() map[string]map[string][]crMember {
	idx := map[string]map[string][]crMember{}
	for region, list := range retailConnected() {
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
})

var retailVerifiedRegions = map[string]string{"realm:Draenor-Horde": "eu", "realm:Draenor-Alliance": "eu", "realm:Illidan-Alliance": "us",
	"realm:Illidan": "us", "realm:Lordaeron-Alliance": "eu", "realm:Kilrogg-Horde": "eu", "realm:Chants éternels-Horde": "eu"}

var (
	reRegionRealm = regexp.MustCompile(`(?i)^([a-z]{2}):[^:]+:(.+)$`)
	reFactionTail = regexp.MustCompile(`-(Alliance|Horde)$`)
)

// retailAuctionGroupLabel is Edition.php retail_auction_group_label(): "EU · Aegwynn".
func retailAuctionGroupLabel(realm string) string {
	var region, name string
	if m := reRegionRealm.FindStringSubmatch(realm); m != nil {
		region, name = strings.ToLower(m[1]), m[2]
	} else {
		r, ok := retailVerifiedRegions["realm:"+realm]
		if !ok {
			return realm
		}
		region, name = r, realm
	}
	name = reFactionTail.ReplaceAllString(name, "")
	names := []string{name}
	if members := retailConnectedIndex()[region][realmMatchSlug(name)]; members != nil {
		names = names[:0]
		for _, m := range members {
			names = append(names, m.Name)
		}
	}
	return strings.ToUpper(region) + " · " + strings.Join(names, " / ")
}

var (
	reSharedRealm  = regexp.MustCompile(`^realm:([a-z]{2}):([^:]+):(.+?)(?:-(?:Alliance|Horde|Neutral))?$`)
	reRealmName    = regexp.MustCompile(`(?i)^(us|eu|kr|tw|cn):([a-z0-9-]+):(.+)$`)
	reClassicBeta  = regexp.MustCompile(`(?i)^Classic Beta\s+`)
	reBetaNumber   = regexp.MustCompile(`\s+\d+(-|$)`)
	reRegionPrefix = regexp.MustCompile(`^(realm:)?[a-z]{2}:`)
	reFactionAny   = regexp.MustCompile(`-(Alliance|Horde|Neutral)$`)
)

type realmNamer struct{ shared map[string]bool }

func newRealmNamer(games [][2]string) realmNamer {
	regions := map[string]map[string]bool{}
	add := func(k, region string) {
		if regions[k] == nil {
			regions[k] = map[string]bool{}
		}
		regions[k][region] = true
	}
	for _, g := range games {
		if m := reSharedRealm.FindStringSubmatch(g[0]); m != nil {
			add(m[2]+"|"+m[3], m[1])
			add(g[1]+"|"+m[3], m[1])
		}
	}
	for region, list := range retailConnected() {
		for _, members := range list {
			for _, m := range members {
				add("retail|"+m.Name, region)
			}
		}
	}
	out := realmNamer{shared: map[string]bool{}}
	for k, r := range regions {
		if len(r) > 1 {
			out.shared[k] = true
		}
	}
	return out
}

func (rn realmNamer) name(n string, withRegion bool) string {
	s := strings.TrimPrefix(n, "realm:")
	if m := reRealmName.FindStringSubmatch(s); m != nil {
		if withRegion || rn.shared[m[2]+"|"+reFactionAny.ReplaceAllString(m[3], "")] {
			return m[3] + " (" + strings.ToUpper(m[1]) + ")"
		}
		return m[3]
	}
	if !reClassicBeta.MatchString(s) {
		return s
	}
	short := strings.TrimSpace(replaceFirst(reBetaNumber, reClassicBeta.ReplaceAllString(s, ""), "$1"))
	if short != "" {
		return short
	}
	return s
}

func replaceFirst(re *regexp.Regexp, s, repl string) string {
	loc := re.FindStringSubmatchIndex(s)
	if loc == nil {
		return s
	}
	var dst []byte
	dst = re.ExpandString(dst, repl, s, loc)
	return s[:loc[0]] + string(dst) + s[loc[1]:]
}

// labels is Edition.php realm_labels().
func (rn realmNamer) labels(names []string) map[string]string {
	seen := map[string]bool{}
	for _, n := range names {
		seen[rn.name(n, false)] = true
	}
	distinct := len(seen) == len(names)
	out := map[string]string{}
	for _, n := range names {
		if distinct {
			out[n] = rn.name(n, false)
		} else if reRegionPrefix.MatchString(n) {
			out[n] = rn.name(n, true)
		} else if s := strings.TrimSpace(reClassicBeta.ReplaceAllString(n, "")); s != "" {
			out[n] = s
		} else {
			out[n] = n
		}
	}
	return out
}

// ---- item name and icon caches

var itemNameCaches = struct {
	sync.Mutex
	m map[string]map[int64]string
}{m: map[string]map[int64]string{}}

func itemNameCache(branch string) map[int64]string {
	itemNameCaches.Lock()
	defer itemNameCaches.Unlock()
	if m, ok := itemNameCaches.m[branch]; ok {
		return m
	}
	m := map[int64]string{}
	if raw, err := os.ReadFile(filepath.Join(filepath.Dir(itemIcons.dir), "item-names", branch+".json")); err == nil {
		var any map[string]any
		if json.Unmarshal(raw, &any) == nil {
			for k, v := range any {
				if s, ok := v.(string); ok {
					if id, err := strconv.ParseInt(k, 10, 64); err == nil {
						m[id] = s
					}
				}
			}
		}
	}
	itemNameCaches.m[branch] = m
	return m
}

// ---- the market model

type mergedItem struct {
	ID          int64
	Name, Cat   string
	Q, Pq, Mv   int64
	Asp         int64
	hasPrevious bool
}

// mergeItems is Edition.php merge_items().
func mergeItems(snaps [][]store.AuctionItem) []*mergedItem {
	byID := map[int64]*mergedItem{}
	var order []*mergedItem
	for _, snap := range snaps {
		for _, row := range snap {
			cur := byID[row.ID]
			if cur == nil {
				cur = &mergedItem{ID: row.ID, Name: row.Name, Cat: row.Cat}
				byID[row.ID] = cur
				order = append(order, cur)
			}
			cur.Q += row.Q
			if row.Pq == nil {
				cur.Pq += row.Q
			} else {
				cur.Pq += *row.Pq
				cur.hasPrevious = true
			}
			cur.Mv += row.Mv
			if reItemPlaceID.MatchString(cur.Name) && !reItemPlaceID.MatchString(row.Name) {
				cur.Name = row.Name
			}
			if cur.Cat == "" {
				cur.Cat = row.Cat
			}
		}
	}
	for _, it := range order {
		if it.Q > 0 {
			it.Asp = int64(jsRound(float64(it.Mv) / float64(it.Q)))
		}
	}
	return order
}

type auctionSnap struct {
	realm, faction string
	items          []store.AuctionItem
	updatedAt      string
	connectedApi   bool
}

type marketSnapshot struct {
	items     []*mergedItem
	updatedAt string
}

type marketView struct {
	realm, faction string
	count          int
	snapshot       *marketSnapshot                 // eager views (every edition but Retail)
	load           func() (*marketSnapshot, error) // Retail: loaded per view
}

type dimOpt struct{ Key, Label string }

type marketModel struct {
	views        []marketView
	realms, facs []dimOpt
	crafter      map[int64]string
	namer        realmNamer
}

func (s *Server) auctionBasics(ctx context.Context) ([]store.AuctionGame, map[string]string, realmNamer, error) {
	games, err := s.store.AuctionGames(ctx)
	if err != nil {
		return nil, nil, realmNamer{}, err
	}
	aliases, err := s.store.CollectionAliases(ctx)
	if err != nil {
		return nil, nil, realmNamer{}, err
	}
	rg, err := s.store.RegionRealmGames(ctx)
	if err != nil {
		return nil, nil, realmNamer{}, err
	}
	return games, aliases, newRealmNamer(rg), nil
}

func canonical(aliases map[string]string, g string) string {
	if a, ok := aliases[g]; ok {
		return a
	}
	return g
}

func fixNames(items []*mergedItem, names map[int64]string, saved map[int64]string) {
	for _, it := range items {
		if reItemPlaceID.MatchString(it.Name) {
			if n := names[it.ID]; n != "" {
				it.Name = n
			} else if n := saved[it.ID]; n != "" {
				it.Name = n
			}
		}
	}
}

// editionMarket is Edition.php model_auctionhouse() with edition_snaps() and edition_dims().
func (s *Server) editionMarket(ctx context.Context, source string) (*marketModel, error) {
	games, aliases, namer, err := s.auctionBasics(ctx)
	if err != nil {
		return nil, err
	}
	connected := source == "mop-classic"
	byRealm := map[string]*auctionSnap{}
	var snaps []*auctionSnap
	var betaRealms []string
	seenBeta := map[string]bool{}
	for _, g := range games {
		if g.SourceGame != source || !strings.HasPrefix(g.Game, "realm:") {
			continue
		}
		realm := strings.TrimPrefix(canonical(aliases, g.Game), "realm:")
		if !seenBeta[realm] {
			seenBeta[realm] = true
			betaRealms = append(betaRealms, realm)
		}
		if !g.HasItems {
			continue
		}
		if cur := byRealm[realm]; cur != nil && cur.updatedAt >= g.UpdatedAt {
			continue
		}
		items, err := s.store.AuctionItems(ctx, g.Game)
		if err != nil {
			return nil, err
		}
		fac := "Neutral"
		if m := reFactionTail.FindStringSubmatch(realm); m != nil {
			fac = m[1]
		}
		sn := &auctionSnap{realm: realm, faction: fac, items: items, updatedAt: g.UpdatedAt,
			connectedApi: source == "mop-classic" && len(items) > 0 && items[0].Src == "Blizzard MoP connected-realm API"}
		if cur := byRealm[realm]; cur != nil {
			*cur = *sn
		} else {
			byRealm[realm] = sn
			snaps = append(snaps, sn)
		}
	}
	// Factions of the census units, sorted.
	combos, err := s.store.CensusCombos(ctx, source)
	if err != nil {
		return nil, err
	}
	facSet := map[string]bool{}
	for _, c := range combos {
		if m := regexp.MustCompile(`-(Alliance|Horde)$`).FindStringSubmatch(c.CGame); m != nil {
			facSet[m[1]] = true
		}
	}
	var factions []string
	for f := range facSet {
		factions = append(factions, f)
	}
	sort.Strings(factions)
	nameSet := map[string]bool{}
	var realmNames []string
	for _, r := range betaRealms {
		n := reFactionTail.ReplaceAllString(r, "")
		if !nameSet[n] {
			nameSet[n] = true
			realmNames = append(realmNames, n)
		}
	}
	sort.Strings(realmNames)
	labels := namer.labels(realmNames)
	allLabel := "All realms"
	if connected {
		allLabel = "Latest connected scan"
	}
	m := &marketModel{namer: namer, crafter: map[int64]string{}}
	m.realms = append(m.realms, dimOpt{"all", allLabel})
	for _, r := range realmNames {
		l := labels[r]
		if connected {
			l += " scan"
		}
		m.realms = append(m.realms, dimOpt{r, l})
	}
	m.facs = append(m.facs, dimOpt{"all", "Both"})
	for _, f := range factions {
		m.facs = append(m.facs, dimOpt{f, f})
	}
	names := itemNameCache(branchFile(source))
	saved, err := s.saved.get(ctx, s.store, source)
	if err != nil {
		return nil, err
	}
	newest := func(from []*auctionSnap) *auctionSnap {
		latest := from[0]
		for _, sn := range from[1:] {
			if sn.updatedAt > latest.updatedAt {
				latest = sn
			}
		}
		return latest
	}
	for _, r := range m.realms {
		for _, f := range m.facs {
			var from []*auctionSnap
			for _, sn := range snaps {
				if (r.Key == "all" || reFactionTail.ReplaceAllString(sn.realm, "") == r.Key) && (f.Key == "all" || sn.faction == f.Key) {
					from = append(from, sn)
				}
			}
			selected := from
			if connected && len(from) > 1 {
				latest := newest(from)
				if latest.connectedApi {
					selected = []*auctionSnap{latest}
				} else {
					var rest []*auctionSnap
					for _, sn := range from {
						if !sn.connectedApi {
							rest = append(rest, sn)
						}
					}
					selected = nil
					var facOrder []string
					seen := map[string]bool{}
					for _, sn := range rest {
						if !seen[sn.faction] {
							seen[sn.faction] = true
							facOrder = append(facOrder, sn.faction)
						}
					}
					for _, fac := range facOrder {
						var of []*auctionSnap
						for _, sn := range rest {
							if sn.faction == fac {
								of = append(of, sn)
							}
						}
						selected = append(selected, newest(of))
					}
				}
			}
			var lists [][]store.AuctionItem
			updated := ""
			for _, sn := range selected {
				lists = append(lists, sn.items)
				if sn.updatedAt > updated {
					updated = sn.updatedAt
				}
			}
			items := mergeItems(lists)
			fixNames(items, names, saved)
			m.views = append(m.views, marketView{realm: r.Key, faction: f.Key, snapshot: &marketSnapshot{items: items, updatedAt: updated}})
		}
	}
	for _, sn := range snaps {
		for _, it := range sn.items {
			if it.Crafter != "" {
				m.crafter[it.ID] = it.Crafter
			}
		}
	}
	return m, nil
}

// retailMarket is Professions.php retail_market_view_list() with retail_market_crafters().
func (s *Server) retailMarket(ctx context.Context) (*marketModel, error) {
	games, aliases, namer, err := s.auctionBasics(ctx)
	if err != nil {
		return nil, err
	}
	type market struct {
		realm, game, updatedAt string
		count                  int
	}
	byRealm := map[string]*market{}
	var markets []*market
	for _, g := range games {
		if g.SourceGame != "retail" || !strings.HasPrefix(g.Game, "realm:") || !g.HasItems {
			continue
		}
		realm := retailAuctionGroupLabel(strings.TrimPrefix(canonical(aliases, g.Game), "realm:"))
		if cur := byRealm[realm]; cur != nil {
			if cur.updatedAt >= g.UpdatedAt {
				continue
			}
			cur.game, cur.updatedAt = g.Game, g.UpdatedAt
			continue
		}
		mk := &market{realm: realm, game: g.Game, updatedAt: g.UpdatedAt}
		byRealm[realm] = mk
		markets = append(markets, mk)
	}
	m := &marketModel{namer: namer, crafter: map[int64]string{}}
	names := itemNameCache("retail")
	saved, err := s.saved.get(ctx, s.store, "retail")
	if err != nil {
		return nil, err
	}
	itemsOf := map[string][]store.AuctionItem{}
	var mu sync.Mutex
	loadGame := func(game string) ([]store.AuctionItem, error) {
		mu.Lock()
		it, ok := itemsOf[game]
		mu.Unlock()
		if ok {
			return it, nil
		}
		return s.store.AuctionItems(ctx, game)
	}
	// Every market's rows: counts, crafters (in market order, the last one winning).
	// Read eight markets at a time; crafters are applied afterwards in market order.
	crafters := make([][]store.AuctionItem, len(markets))
	if err := parallelEach(len(markets), 8, func(i int) error {
		items, err := s.store.AuctionItems(ctx, markets[i].game)
		if err != nil {
			return err
		}
		markets[i].count = len(items)
		for _, it := range items {
			if it.Crafter != "" {
				crafters[i] = append(crafters[i], it)
			}
		}
		return nil
	}); err != nil {
		return nil, err
	}
	for _, list := range crafters {
		for _, it := range list {
			m.crafter[it.ID] = it.Crafter
		}
	}
	view := func(key string, from []*market) marketView {
		if len(from) > 1 {
			latest := from[0]
			for _, mk := range from[1:] {
				if mk.updatedAt > latest.updatedAt {
					latest = mk
				}
			}
			from = []*market{latest}
		}
		n := 0
		for _, mk := range from {
			n += mk.count
		}
		return marketView{realm: key, faction: "all", count: n, load: func() (*marketSnapshot, error) {
			var lists [][]store.AuctionItem
			updated := ""
			for _, mk := range from {
				items, err := loadGame(mk.game)
				if err != nil {
					return nil, err
				}
				lists = append(lists, items)
				if mk.updatedAt > updated {
					updated = mk.updatedAt
				}
			}
			items := mergeItems(lists)
			fixNames(items, names, saved)
			return &marketSnapshot{items: items, updatedAt: updated}, nil
		}}
	}
	realmSet := map[string]bool{}
	var realms []string
	for _, mk := range markets {
		if !realmSet[mk.realm] {
			realmSet[mk.realm] = true
			realms = append(realms, mk.realm)
		}
	}
	sort.Strings(realms)
	m.views = append(m.views, view("all", markets))
	m.realms = append(m.realms, dimOpt{"all", "Latest connected realm"})
	for _, r := range realms {
		var from []*market
		for _, mk := range markets {
			if reFactionTail.ReplaceAllString(mk.realm, "") == r {
				from = append(from, mk)
			}
		}
		m.views = append(m.views, view(r, from))
		m.realms = append(m.realms, dimOpt{r, r})
	}
	m.facs = []dimOpt{{"all", "Cross-faction"}}
	return m, nil
}

// ---- professions model

type profRow struct {
	Name   string
	ID     int64
	Icon   string
	Q      int64
	Unit   int64
	Value  int64
	Change any
}

func (r profRow) MarshalJSON() ([]byte, error) {
	var icon any
	if r.Icon != "" {
		icon = r.Icon
	}
	return json.Marshal([]any{r.Name, r.ID, icon, r.Q, r.Unit, r.Value, r.Change})
}

type profLists struct {
	Mats, Crafted, Recipes                []profRow
	MatsCount, CraftedCount, RecipesCount int
	Units, Value                          int64
	Items                                 int
}

func nonNilRows(r []profRow) []profRow {
	if r == nil {
		return []profRow{}
	}
	return r
}

func (p *profLists) MarshalJSON() ([]byte, error) {
	return json.Marshal(jobj{{"mats", nonNilRows(p.Mats)}, {"crafted", nonNilRows(p.Crafted)}, {"recipes", nonNilRows(p.Recipes)},
		{"matsCount", p.MatsCount}, {"craftedCount", p.CraftedCount}, {"recipesCount", p.RecipesCount},
		{"units", p.Units}, {"value", p.Value}, {"items", p.Items}})
}

type profView struct {
	Realm, Faction string
	Scanned        string
	Empty          bool
	Profs          map[string]*profLists
}

type profTrade struct {
	Name     string
	Count    int
	Pct, Avg float64
}

type profCensus struct {
	N             int
	FetchedTo     *time.Time
	Primaries     []profTrade
	Secondaries   []profTrade
	Combos        []profTrade // name, count, pct
	PrimaryCounts map[int]int
	Classes       []profClass
}

type profClass struct {
	Class string
	Count int
	Top   []profTrade // name, pct
}

type profModel struct {
	views        []profView
	realms, facs [][2]string
	census       *profCensus
}

// phpRound is PHP round($x, $places): half away from zero after PHP's pre-rounding to 15 significant digits.
func phpRound(x float64, places int) float64 {
	p := math.Pow(10, float64(places))
	v, _ := strconv.ParseFloat(strconv.FormatFloat(x*p, 'g', 15, 64), 64)
	return math.Round(v) / p
}

func (s *Server) buildProfessions(ctx context.Context, source string) (*profModel, error) {
	catalog := professionCatalog(source)
	retail := source == "retail"
	var mm *marketModel
	var err error
	if retail {
		mm, err = s.retailMarket(ctx)
	} else {
		mm, err = s.editionMarket(ctx, source)
	}
	if err != nil {
		return nil, err
	}
	snapshotOf := func(v marketView) (*marketSnapshot, error) {
		if v.snapshot != nil {
			return v.snapshot, nil
		}
		return v.load()
	}
	slugOf := map[string]string{}
	for _, p := range catalog {
		if p.Crafter != "" {
			slugOf[p.Crafter] = p.Slug
		}
	}
	var widest *marketSnapshot
	if retail {
		var top *marketView
		for i := range mm.views {
			if top == nil || mm.views[i].count > top.count {
				top = &mm.views[i]
			}
		}
		if top != nil {
			if widest, err = snapshotOf(*top); err != nil {
				return nil, err
			}
		}
	} else {
		for _, v := range mm.views {
			if widest == nil || len(v.snapshot.items) > len(widest.items) {
				widest = v.snapshot
			}
		}
	}
	if widest == nil {
		widest = &marketSnapshot{}
	}
	craftedBy := map[string]string{}
	for _, it := range widest.items {
		if c, ok := mm.crafter[it.ID]; ok {
			if slug, ok := slugOf[c]; ok {
				craftedBy[it.Name] = slug
			}
		}
	}
	joke := math.Inf(1)
	var prices []int64
	for _, it := range widest.items {
		if it.Q > 0 && it.Asp > 0 {
			prices = append(prices, it.Asp)
		}
	}
	if len(prices) > 0 {
		sort.Slice(prices, func(i, j int) bool { return prices[i] < prices[j] })
		p99 := prices[int(math.Floor(0.99*float64(len(prices)-1)))]
		joke = math.Max(float64(50*p99), 500*10000)
	}
	branch := branchFile(source)
	icons := func(id int64) string {
		k := strconv.FormatInt(id, 10)
		if v, ok := iconCache(branch)[k]; ok {
			return v
		}
		return iconCache("classic")[k]
	}
	type roleKey struct {
		id        int64
		name, cat string
	}
	roleMemo := map[roleKey][]profRole{}
	out := &profModel{}
	for _, v := range mm.views {
		snap, err := snapshotOf(v)
		if err != nil {
			return nil, err
		}
		type lists struct{ mats, crafted, recipes []profRow }
		ls := map[string]*lists{}
		for _, p := range catalog {
			ls[p.Slug] = &lists{}
		}
		for _, it := range snap.items {
			if it.Q <= 0 || float64(it.Asp) > joke || reItemPlaceID.MatchString(it.Name) {
				continue
			}
			k := roleKey{it.ID, it.Name, it.Cat}
			roles, ok := roleMemo[k]
			if !ok {
				roles = editionProfessionRoles(source, catalog, it.Name, it.Cat, mm.crafter[it.ID], craftedBy)
				roleMemo[k] = roles
			}
			if len(roles) == 0 {
				continue
			}
			var change any
			if it.hasPrevious {
				if it.Pq == 0 {
					change = "NEW"
				} else {
					change = jsRound(float64(it.Q-it.Pq) / float64(it.Pq) * 100)
				}
			}
			row := profRow{Name: it.Name, ID: it.ID, Icon: icons(it.ID), Q: it.Q, Unit: it.Asp, Value: it.Mv, Change: change}
			for _, r := range roles {
				l := ls[r.slug]
				if l == nil {
					continue
				}
				switch r.role {
				case "mats":
					l.mats = append(l.mats, row)
				case "crafted":
					l.crafted = append(l.crafted, row)
				case "recipes":
					l.recipes = append(l.recipes, row)
				}
			}
		}
		pv := profView{Realm: v.realm, Faction: v.faction, Empty: len(snap.items) == 0, Profs: map[string]*profLists{}}
		if snap.updatedAt != "" {
			pv.Scanned = snap.updatedAt
			if len(pv.Scanned) > 10 {
				pv.Scanned = pv.Scanned[:10]
			}
		}
		for _, p := range catalog {
			l := ls[p.Slug]
			pl := &profLists{}
			finish := func(rows []profRow) ([]profRow, int) {
				sort.SliceStable(rows, func(i, j int) bool {
					if rows[i].Q != rows[j].Q {
						return rows[i].Q > rows[j].Q
					}
					return rows[i].Name < rows[j].Name
				})
				for _, r := range rows {
					pl.Units += r.Q
					pl.Value += r.Value
				}
				pl.Items += len(rows)
				n := len(rows)
				if n > 60 {
					rows = rows[:60]
				}
				return rows, n
			}
			pl.Mats, pl.MatsCount = finish(l.mats)
			pl.Crafted, pl.CraftedCount = finish(l.crafted)
			pl.Recipes, pl.RecipesCount = finish(l.recipes)
			pv.Profs[p.Slug] = pl
		}
		out.views = append(out.views, pv)
	}
	// Realm and faction filters (Wow2008.php profession_filters).
	var keys []string
	for _, r := range mm.realms {
		if r.Key != "all" {
			keys = append(keys, r.Key)
		}
	}
	labels := mm.namer.labels(keys)
	for _, r := range mm.realms {
		l := r.Label
		if r.Key != "all" {
			if x, ok := labels[r.Key]; ok {
				l = x
			}
		}
		out.realms = append(out.realms, [2]string{r.Key, l})
	}
	for _, f := range mm.facs {
		l := f.Label
		if f.Key == "all" {
			l = "Both"
		}
		out.facs = append(out.facs, [2]string{f.Key, l})
	}
	if source == professionSource {
		out.census, err = s.foreverProfCensus(ctx)
	} else {
		out.census, err = s.armoryProfCensus(ctx, source)
		if err == nil && !retail && out.census != nil && out.census.N == 0 {
			out.census = nil
		}
	}
	return out, err
}

func (s *Server) foreverProfCensus(ctx context.Context) (*profCensus, error) {
	profiles, trades, err := s.store.ForeverProfessionRows(ctx)
	if err != nil || len(profiles) == 0 {
		return nil, err
	}
	meta := map[string]store.ForeverProfProfile{}
	var metaOrder []string
	classTotals := map[string]int{}
	var classOrder []string
	var to time.Time
	for _, p := range profiles {
		if _, ok := meta[p.Key]; !ok {
			metaOrder = append(metaOrder, p.Key)
		}
		meta[p.Key] = p
		if _, ok := classTotals[p.ClassName]; !ok {
			classOrder = append(classOrder, p.ClassName)
		}
		classTotals[p.ClassName]++
		if p.SnapshotAt.After(to) {
			to = p.SnapshotAt
		}
	}
	type stat struct {
		skills              []int
		recipes, maxed, top int
	}
	byChar := map[string][]string{}
	stats := map[string]map[string]*stat{"primary": {}, "secondary": {}}
	statOrder := map[string][]string{}
	classTrades := map[string]map[string]int{}
	classTradeOrder := map[string][]string{}
	for _, t := range trades {
		pm, ok := meta[t.Key]
		if !ok {
			continue
		}
		if t.Kind == "primary" {
			byChar[t.Key] = append(byChar[t.Key], t.Name)
		}
		st := stats[t.Kind][t.Name]
		if st == nil {
			st = &stat{}
			stats[t.Kind][t.Name] = st
			statOrder[t.Kind] = append(statOrder[t.Kind], t.Name)
		}
		st.skills = append(st.skills, t.Skill)
		st.recipes += t.Recipes
		if t.Skill > st.top {
			st.top = t.Skill
		}
		if t.MaxSkill > 0 && t.Skill >= t.MaxSkill {
			st.maxed++
		}
		if t.Kind == "primary" {
			c := pm.ClassName
			if classTrades[c] == nil {
				classTrades[c] = map[string]int{}
			}
			if _, ok := classTrades[c][t.Name]; !ok {
				classTradeOrder[c] = append(classTradeOrder[c], t.Name)
			}
			classTrades[c][t.Name]++
		}
	}
	n := len(profiles)
	pc := &profCensus{N: n, PrimaryCounts: map[int]int{0: 0, 1: 0, 2: 0}}
	if !to.IsZero() {
		pc.FetchedTo = &to
	}
	combos := map[string]int{}
	var comboOrder []string
	for _, key := range metaOrder {
		set := map[string]bool{}
		var p []string
		for _, x := range byChar[key] {
			if !set[x] {
				set[x] = true
				p = append(p, x)
			}
		}
		sort.Strings(p)
		k := len(p)
		if k > 2 {
			k = 2
		}
		pc.PrimaryCounts[k]++
		if len(p) > 0 {
			c := strings.Join(p, " + ")
			if _, ok := combos[c]; !ok {
				comboOrder = append(comboOrder, c)
			}
			combos[c]++
		}
	}
	sort.SliceStable(comboOrder, func(i, j int) bool { return combos[comboOrder[i]] > combos[comboOrder[j]] })
	summaries := func(kind string) []profTrade {
		var out []profTrade
		for _, name := range statOrder[kind] {
			st := stats[kind][name]
			sum := 0
			for _, x := range st.skills {
				sum += x
			}
			c := len(st.skills)
			out = append(out, profTrade{Name: name, Count: c, Pct: phpRound(100*float64(c)/float64(n), 1),
				Avg: phpRound(float64(sum)/math.Max(1, float64(c)), 1)})
		}
		sort.SliceStable(out, func(i, j int) bool {
			if out[i].Count != out[j].Count {
				return out[i].Count > out[j].Count
			}
			return out[i].Name < out[j].Name
		})
		return out
	}
	pc.Primaries, pc.Secondaries = summaries("primary"), summaries("secondary")
	for _, c := range classOrder {
		total := classTotals[c]
		var top []profTrade
		for _, name := range classTradeOrder[c] {
			top = append(top, profTrade{Name: name, Pct: phpRound(100*float64(classTrades[c][name])/float64(total), 1)})
		}
		sort.SliceStable(top, func(i, j int) bool { return top[i].Pct > top[j].Pct })
		pc.Classes = append(pc.Classes, profClass{Class: c, Count: total, Top: top})
	}
	sort.SliceStable(pc.Classes, func(i, j int) bool { return pc.Classes[i].Count > pc.Classes[j].Count })
	for i, c := range comboOrder {
		if i == 10 {
			break
		}
		pc.Combos = append(pc.Combos, profTrade{Name: c, Count: combos[c], Pct: phpRound(100*float64(combos[c])/float64(n), 1)})
	}
	return pc, nil
}

func (s *Server) armoryProfCensus(ctx context.Context, source string) (*profCensus, error) {
	a, err := s.store.ArmoryProfessionCensus(ctx, source)
	if err != nil {
		return nil, err
	}
	pct := func(c, of int) float64 {
		if of == 0 {
			return 0
		}
		return phpRound(100*float64(c)/float64(of), 1)
	}
	pc := &profCensus{N: a.N, FetchedTo: a.ToAt, PrimaryCounts: map[int]int{0: 0, 1: 0, 2: 0}}
	for k, v := range a.PrimaryCounts {
		pc.PrimaryCounts[k] = v
	}
	for _, t := range a.Trades {
		row := profTrade{Name: t.Profession, Count: t.N, Pct: pct(t.N, a.N), Avg: phpRound(t.SkillSum/math.Max(1, float64(t.N)), 1)}
		if t.Kind == "primary" {
			pc.Primaries = append(pc.Primaries, row)
		} else {
			pc.Secondaries = append(pc.Secondaries, row)
		}
	}
	for _, c := range a.Combos {
		pc.Combos = append(pc.Combos, profTrade{Name: c.Name, Count: c.N, Pct: pct(c.N, a.N)})
	}
	totals := map[string]int{}
	for _, c := range a.Classes {
		totals[c.Name] = c.N
	}
	top := map[string][]profTrade{}
	for _, t := range a.ClassTrades {
		top[t.Class] = append(top[t.Class], profTrade{Name: t.Profession, Pct: pct(t.N, totals[t.Class])})
	}
	for _, c := range a.Classes {
		pc.Classes = append(pc.Classes, profClass{Class: c.Name, Count: c.N, Top: top[c.Name]})
	}
	return pc, nil
}

// professions models are kept in memory (a cold Retail build reads every connected-realm market).
var profMemo = struct {
	mu   sync.Mutex
	sets map[string]*profMemoEntry
}{sets: map[string]*profMemoEntry{}}

type profMemoEntry struct {
	once       sync.Once
	at         time.Time
	m          *profModel
	err        error
	rebuilding bool
}

func (s *Server) professionsFor(ctx context.Context, source string) (*profModel, error) {
	profMemo.mu.Lock()
	e := profMemo.sets[source]
	if e != nil && !e.at.IsZero() && time.Since(e.at) > time.Hour && e.m != nil {
		// Past an hour the kept model is still served while one rebuild runs.
		if !e.rebuilding {
			e.rebuilding = true
			go func(old *profMemoEntry) {
				m, err := s.buildProfessions(context.WithoutCancel(ctx), source)
				profMemo.mu.Lock()
				defer profMemo.mu.Unlock()
				if err == nil {
					fresh := &profMemoEntry{at: time.Now(), m: m}
					fresh.once.Do(func() {})
					profMemo.sets[source] = fresh
				} else {
					old.rebuilding = false
				}
			}(e)
		}
		profMemo.mu.Unlock()
		return e.m, nil
	}
	if e == nil {
		e = &profMemoEntry{}
		profMemo.sets[source] = e
	}
	profMemo.mu.Unlock()
	e.once.Do(func() {
		m, err := s.buildProfessions(context.WithoutCancel(ctx), source)
		profMemo.mu.Lock()
		e.m, e.err, e.at = m, err, time.Now()
		if err != nil && profMemo.sets[source] == e {
			delete(profMemo.sets, source)
		}
		profMemo.mu.Unlock()
	})
	return e.m, e.err
}

// parallelEach runs fn(0..n-1) on at most width goroutines and returns the first error.
func parallelEach(n, width int, fn func(int) error) error {
	var wg sync.WaitGroup
	var once sync.Once
	var first error
	next := make(chan int)
	for w := 0; w < width && w < n; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := range next {
				if err := fn(i); err != nil {
					once.Do(func() { first = err })
				}
			}
		}()
	}
	for i := 0; i < n; i++ {
		next <- i
	}
	close(next)
	wg.Wait()
	return first
}
