package web

import (
	"context"
	"encoding/json"
	"fmt"
	"html/template"
	"math"
	"net/http"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"wowcensus.io/go-site/internal/store"
)

// Item pages at /<edition>/item/<id>: laragon-php/src/Professions.php forever_item_model_build,
// ArmoryCharacters.php armory_item_model and wow2008/pages/item.php.

type itemTip struct {
	Ilvl                  *int
	Binding, Unique, Slot string
	BOP                   bool
	Type, Armor, Requires string
	Classes               string
	Weapon                []string
	Stats                 [][2]any // [line, equip bonus]
	Spells                []string
	Sell                  int64
}

type itemScan struct {
	Realm, Faction       string
	T, Qty, Lo, Med, Avg int64
}

type wearView struct {
	Name               string
	Quality            int
	Icon               string
	Players, Inspected int
	Enchanted          float64
	Slot               string
	SlotShare          *float64
	Levels             *[3]float64 // min, max, avg
	Classes            [][3]any    // name, color, n
	Races              [][2]any
	Factions           map[string]int
}

type awClass struct {
	Name, File, Color string
	N                 int
	Of                *float64
	Pool              int
}

type awHist struct {
	W        int
	Keys     []int
	Buckets  map[int]int
	Min, Max int
	Avg      float64
	Own      *int
	Above    *int
}

type armoryWearView struct {
	Players, Chars, Pool int
	Classes              []awClass
	Top                  *awClass
	Races                [][2]any
	Factions             *store.OrderedCounts
	Regions              [][2]any
	Levels               [][2]int
	Hist                 *awHist
	Slots                [][2]any // label, n
	Pairs                []struct {
		ID, Quality, N int
		Name           string
	}
}

type saleView struct {
	Sold           int64
	Label, Faction string
	Qty, Unit      int64
	Secs, Posted   *int64
}

type salesView struct {
	Rows        []saleView
	Name        *string
	Count       int
	Median      int64
	AverageUnit *int64
	MedianSecs  *int64
	Timed       int
	Last        int64
}

type lootRow struct {
	Kind                string
	ID                  int64
	Name, NpcSlug       string
	Windows, Drops, Qty int
	Rate                float64
	Last                int64
}

type lootView struct {
	Rows           []lootRow
	Windows, Drops int
}

type vendorAH struct {
	Price int64
	Basis string
	N     int
	When  int64
}

type vendorView struct {
	Sell        int64
	SellSource  string
	Sells, Buys int
	Buy         int64
	AH          *vendorAH
	Verdict     *struct {
		Net, Gain int64
		Pick      string
	}
}

type dungeonSrc struct {
	Dungeon, Slug     string
	Boss, From, Quest string
	HasBoss           bool
	Name              string
	Quality           *int
}

type itemModel struct {
	Source                   string
	ID                       int64
	Name, Icon, Cat, Crafter string
	Roles                    []profRole
	Taught                   *struct {
		ID   int64
		Name string
	}
	Scans                 []itemScan
	Wearers               *wearView
	Quality               *int
	Dungeon               []dungeonSrc
	IconURL               string
	ArmoryOnly, LocalOnly bool
	Tip                   *itemTip
	ArmoryWearers         *armoryWearView
	Sales                 *salesView
	Loot                  *lootView
	Vendor                *vendorView
}

var (
	reGamePrefix   = regexp.MustCompile(`^realm:(?:(?:us|eu|kr|tw|cn):[a-z-]+:)?`)
	reFacTail      = regexp.MustCompile(`-(Alliance|Horde)$`)
	reItemPlace    = regexp.MustCompile(`^item:\d+$`)
	reTeachName    = regexp.MustCompile(`^(?:Pattern|Recipe|Plans|Formula|Schematic|Manual): (.+)$`)
	reForeverGroup = regexp.MustCompile(`(?i)CAMWOW\s+(US|EU|KR|TW|AU)\d*\s+(?:Realm|서버)\s+\d+\s+(RP PvP|PvP|PvE|RP)(?:-(?:Alliance|Horde))?$`)
	reRegionGame   = regexp.MustCompile(`^realm:(us|eu|kr|tw|cn):`)
)

// foreverRealmGroup is Realms.php forever_realm_group(): key "us:PvE", label "US PvE".
func foreverRealmGroup(realm string) (key, label string, ok bool) {
	m := reForeverGroup.FindStringSubmatch(realm)
	if m == nil {
		return "", "", false
	}
	t := map[string]string{"rp pvp": "RP-PvP", "pvp": "PvP", "pve": "PvE", "rp": "RP"}[strings.ToLower(m[2])]
	return strings.ToLower(m[1]) + ":" + t, strings.ToUpper(m[1]) + " " + t, true
}

var rulesetAlias = map[string]string{"normal": "PvE", "pve": "PvE", "pvp": "PvP", "rp": "RP", "roleplay": "RP",
	"rp pvp": "RP PvP", "roleplay pvp": "RP PvP", "rppvp": "RP PvP"}

// classicEraMarket is Professions.php classic_era_auction_market().
var classicClusters = func() map[string][2]string {
	clusters := map[string]map[string]string{
		"us": {
			"Whitemane":   "Anathema|Arcanite Reaper|Bigglesworth|Blaumeux|Fairbanks|Kurinnaxx|Rattlegore|Smolderweb|Thunderfury",
			"Mankrik":     "Ashkandi|Pagle|Westfall|Windseeker",
			"Atiesh":      "Azuresong|Myzrael|Old Blanchy",
			"Benediction": "Faerlina|Heartseeker|Incendius|Netherwind",
			"Earthfury":   "Herod|Kirtonos|Kromcrush|Skeram|Stalagg|Sulfuras|Thalnos",
			"Arugal":      "Felstriker|Yojamba",
		},
		"eu": {
			"Firemaw":          "Ashbringer|Bloodfang|Dragonfang|Earthshaker|Gandling|Golemagg|Mograine|Noggenfogger|Skullflame",
			"Gehennas":         "Dreadmist|Flamelash|Judgement|Razorgore|Shazzrah|Stonespine|Ten Storms",
			"Pyrewood Village": "Mirage Raceway|Nethergarde Keep",
			"Venoxis":          "Dragon's Call|Heartstriker",
			"Lucifron":         "Patchwerk|Transcendence",
			"Everlook":         "Lakeshire",
			"Sulfuron":         "Amnennar|Finkle",
		},
	}
	out := map[string][2]string{}
	for region, groups := range clusters {
		for anchor, members := range groups {
			for _, m := range strings.Split(anchor+"|"+members, "|") {
				out[strings.ToLower(m)] = [2]string{region, anchor + " Cluster"}
			}
		}
	}
	return out
}()

func classicEraMarket(realm, region string) string {
	region = strings.ToLower(region)
	g, ok := classicClusters[strings.ToLower(strings.TrimSpace(strings.ReplaceAll(realm, "’", "'")))]
	if ok && (region == "" || region == g[0]) {
		return g[1]
	}
	if region == "" {
		return realm
	}
	return realm + " (" + strings.ToUpper(region) + ")"
}

// auctionSaleMarket is Professions.php auction_sale_market().
func auctionSaleMarket(source string, x store.AddonSale) (string, string) {
	faction := x.Faction
	if faction != "Alliance" && faction != "Horde" {
		faction = "Neutral"
	}
	realm := realmNamer{}.name(x.Realm, false)
	label := ""
	if source == professionSource {
		if _, l, ok := foreverRealmGroup(realm); ok {
			label = l
		} else if rs, ok := rulesetAlias[strings.ToLower(strings.TrimSpace(realm))]; ok && (strings.EqualFold(x.Region, "us") || strings.EqualFold(x.Region, "eu") || strings.EqualFold(x.Region, "kr")) {
			_, label, _ = foreverRealmGroup("CAMWOW " + strings.ToUpper(x.Region) + "1 Realm 1 " + rs)
		}
	}
	if label == "" {
		r := realm
		if r == "" {
			r = "(realm unknown)"
		}
		label = strings.TrimSpace(strings.ToUpper(x.Region) + " " + r)
	}
	if faction != "Neutral" {
		label += " · " + faction
	}
	return label, faction
}

// auctionMarketKey is Professions.php auction_market_key() for Forever.
func auctionMarketKeyForever(region, realm string) string {
	region = strings.ToLower(strings.TrimSpace(region))
	realm = strings.TrimSpace(realm)
	if realm == "" {
		return ""
	}
	if k, _, ok := foreverRealmGroup(realm); ok {
		return k
	}
	if rs, ok := rulesetAlias[strings.ToLower(realm)]; ok && (region == "us" || region == "eu" || region == "kr") {
		k, _, _ := foreverRealmGroup("CAMWOW " + strings.ToUpper(region) + "1 Realm 1 " + rs)
		return k
	}
	return ""
}

func (s *Server) itemSales(ctx context.Context, source string, id int64) (*salesView, error) {
	rows, st, err := s.store.ItemSales(ctx, source, id)
	if err != nil || len(rows) == 0 {
		return nil, err
	}
	out := &salesView{Count: st.N, Median: int64(math.Round(st.Median)), AverageUnit: st.AvgUnit, Timed: st.Timed, Last: st.Last}
	if st.Secs != nil {
		v := int64(math.Round(*st.Secs))
		out.MedianSecs = &v
	}
	for _, r := range rows {
		if out.Name == nil {
			if n := strings.TrimSpace(r.ItemName); n != "" {
				out.Name = &n
			}
		}
		label, fac := auctionSaleMarket(source, r)
		if source == "classic" {
			label = classicEraMarket(r.Realm, r.Region) + " · " + fac
		}
		out.Rows = append(out.Rows, saleView{Sold: r.SoldAt, Label: label, Faction: fac, Qty: r.Quantity, Unit: r.UnitPrice, Secs: r.SecondsToSell, Posted: r.PostedAt})
	}
	return out, nil
}

func (s *Server) itemLoot(ctx context.Context, source string, id int64, jr *journalIndex) (*lootView, error) {
	rows, err := s.store.ItemLootSources(ctx, source, id)
	if err != nil || len(rows) == 0 {
		return nil, err
	}
	refs := map[int64][2]string{} // name, slug
	if source == dungeonSource {
		var unmatched []int64
		for _, r := range rows {
			if r.Kind != "npc" {
				continue
			}
			if slug, ok := jr.npcByID[r.SourceID]; ok {
				refs[r.SourceID] = [2]string{jr.npcs[slug].boss.Name, slug}
			} else {
				unmatched = append(unmatched, r.SourceID)
			}
		}
		if len(unmatched) > 0 {
			names, err := s.store.CombatlogNpcNames(ctx, dungeonSource, unmatched)
			if err != nil {
				return nil, err
			}
			for id, n := range names {
				slug := ""
				if n.HasPage {
					slug = npcSlug(n.Name)
				}
				refs[id] = [2]string{n.Name, slug}
			}
		}
	}
	out := &lootView{}
	for _, r := range rows {
		w := max(1, r.Windows)
		lr := lootRow{Kind: r.Kind, ID: r.SourceID, Windows: w, Drops: r.Drops, Qty: r.Qty, Rate: math.Min(1, float64(r.Drops)/float64(w)), Last: r.Last}
		ref, hasRef := refs[r.SourceID]
		if r.Kind != "npc" {
			hasRef = false
		}
		switch {
		case hasRef:
			lr.Name, lr.NpcSlug = ref[0], ref[1]
		case r.Name != nil && *r.Name != "":
			lr.Name = *r.Name
		default:
			k := map[string]string{"npc": "Mob", "world": "Object", "quest": "Quest"}[r.Kind]
			if k == "" {
				k = strings.ToUpper(r.Kind[:1]) + r.Kind[1:]
			}
			lr.Name = k + " #" + strconv.FormatInt(r.SourceID, 10)
		}
		out.Rows = append(out.Rows, lr)
	}
	sort.SliceStable(out.Rows, func(i, j int) bool {
		a, b := out.Rows[i], out.Rows[j]
		if a.Drops != b.Drops {
			return a.Drops > b.Drops
		}
		if a.Rate != b.Rate {
			return a.Rate > b.Rate
		}
		return a.Windows > b.Windows
	})
	for _, r := range out.Rows {
		out.Windows += r.Windows
		out.Drops += r.Drops
	}
	return out, nil
}

type vendorLog struct {
	Sell, Buy   int64
	Sells, Buys int
}

func (s *Server) itemVendorLog(ctx context.Context, source string, id int64) (*vendorLog, error) {
	rows, err := s.store.ItemVendorLog(ctx, source, id)
	if err != nil || len(rows) == 0 {
		return nil, err
	}
	out := &vendorLog{}
	for _, r := range rows {
		switch r.Kind {
		case "purchase":
			out.Buys += r.N
			if out.Buy == 0 && r.Unit > 0 {
				out.Buy = r.Unit
			}
		case "sell":
			out.Sells += r.N
			if out.Sell == 0 && r.Unit > 0 {
				out.Sell = r.Unit
			}
		}
	}
	if out.Sells == 0 && out.Buys == 0 {
		return nil, nil
	}
	return out, nil
}

// vendorVsAH is Loot.php item_vendor_vs_ah().
func vendorVsAH(armorySell int64, log *vendorLog, scans []itemScan, sales *salesView) *vendorView {
	sell := armorySell
	if sell == 0 && log != nil {
		sell = log.Sell
	}
	var buy int64
	if log != nil {
		buy = log.Buy
	}
	if sell == 0 && buy == 0 {
		return nil
	}
	type lt struct{ t, med int64 }
	latest := map[string]lt{}
	var order []string
	for _, x := range scans {
		k := x.Realm + "|" + x.Faction
		if x.Med > 0 {
			cur, ok := latest[k]
			if !ok {
				order = append(order, k)
			}
			if !ok || x.T > cur.t {
				latest[k] = lt{x.T, x.Med}
			}
		}
	}
	var ah *vendorAH
	if sales != nil && sales.Count >= 3 && sales.Median > 0 {
		ah = &vendorAH{Price: sales.Median, Basis: "sales", N: sales.Count, When: sales.Last}
	} else if len(latest) > 0 {
		var meds []int64
		var when int64
		for _, k := range order {
			meds = append(meds, latest[k].med)
			when = max(when, latest[k].t)
		}
		sort.Slice(meds, func(i, j int) bool { return meds[i] < meds[j] })
		n := len(meds)
		mid := meds[n/2]
		if n%2 == 0 {
			mid = (meds[n/2-1] + meds[n/2]) / 2
		}
		ah = &vendorAH{Price: mid, Basis: "listings", N: n, When: when}
	}
	v := &vendorView{Sell: sell, SellSource: "log", Buy: buy, AH: ah}
	if armorySell > 0 {
		v.SellSource = "armory"
	}
	if log != nil {
		v.Sells, v.Buys = log.Sells, log.Buys
	}
	if sell > 0 && ah != nil {
		net := int64(math.Floor(float64(ah.Price) * 0.95))
		pick := "vendor"
		if net > sell {
			pick = "auction"
		}
		v.Verdict = &struct {
			Net, Gain int64
			Pick      string
		}{net, net - sell, pick}
	}
	return v
}

// itemTipFrom is armory_item_tip(); clean applies wow_text (the cross-edition Armory pages do, Forever's doesn't).
func itemTipFrom(it any, clean bool) *itemTip {
	t := &itemTip{}
	if lv := jint(it, "level", "value"); lv > 1 {
		t.Ilvl = &lv
	}
	t.Binding = jstr(it, "binding", "name")
	t.BOP = jstr(it, "binding", "type") == "ON_ACQUIRE"
	t.Unique = jstr(it, "unique_equipped")
	t.Slot = jstr(it, "inventory_type", "name")
	if sub := jstr(it, "item_subclass", "name"); sub != "" && !jtrue(it, "is_subclass_hidden") && sub != "Miscellaneous" {
		t.Type = sub
	}
	t.Armor = jstr(it, "armor", "display", "display_string")
	if d := jstr(it, "weapon", "damage", "display_string"); jget(it, "weapon", "damage", "display_string") != nil {
		t.Weapon = []string{d, jstr(it, "weapon", "attack_speed", "display_string"), jstr(it, "weapon", "dps", "display_string")}
	}
	t.Requires = jstr(it, "requirements", "level", "display_string")
	t.Classes = jstr(it, "requirements", "playable_classes", "display_string")
	if sp := jint(it, "sell_price", "value"); sp > 0 {
		t.Sell = int64(sp)
	}
	for _, st := range jarr(it, "stats") {
		if d := jstr(st, "display", "display_string"); d != "" {
			if clean {
				d = wowText(d)
			}
			t.Stats = append(t.Stats, [2]any{d, jtrue(st, "is_equip_bonus")})
		}
	}
	for _, sp := range jarr(it, "spells") {
		if d := jstr(sp, "description"); d != "" {
			if clean {
				d = wowText(d)
			}
			t.Spells = append(t.Spells, d)
		}
	}
	return t
}

func parseJSON(raw []byte) any {
	var v any
	if len(raw) > 0 {
		_ = json.Unmarshal(raw, &v)
	}
	if _, ok := v.(map[string]any); !ok {
		return map[string]any{}
	}
	return v
}

// sortedCounts is arsort(): count descending, ties in insertion order.
func sortedCounts(c *store.OrderedCounts) []string {
	keys := append([]string(nil), c.Keys...)
	sort.SliceStable(keys, func(i, j int) bool { return c.N[keys[i]] > c.N[keys[j]] })
	return keys
}

// armoryWearers is forever_armory_wearers() / armory_item_wearers() from the wear rows and the pool.
func (s *Server) armoryWearers(ctx context.Context, source string, w *store.ArmoryWear, pool store.WearPool, itemLevel *int) (*armoryWearView, error) {
	n := w.N
	factions := sortedCounts(w.Faction)
	classPool := map[int]int{}
	poolChars := 0
	for _, f := range factions {
		for cid, c := range pool.Class[f] {
			classPool[cid] += c
			poolChars += c
		}
	}
	out := &armoryWearView{Players: n, Chars: pool.Chars, Pool: poolChars}
	sf := &store.OrderedCounts{N: w.Faction.N, Keys: factions}
	out.Factions = sf
	for _, k := range sortedCounts(w.Class) {
		cid, _ := strconv.Atoi(k)
		cf, ok := classFiles[cid]
		if source == professionSource {
			if _, ok2 := foreverClassFiles[cid]; !ok2 {
				ok = false
			}
		}
		c := awClass{N: w.Class.N[k], Pool: classPool[cid], Color: "#c8b898", Name: "Class " + k}
		if ok {
			c.File = strings.ToLower(cf)
			if m, ok := classMeta[cf]; ok {
				c.Name, c.Color = m[0], "#"+m[1]
			}
		}
		if classPool[cid] > 0 {
			of := phpRound(100*float64(c.N)/float64(classPool[cid]), 0)
			c.Of = &of
		}
		out.Classes = append(out.Classes, c)
	}
	for i := range out.Classes {
		c := out.Classes[i]
		if c.Of != nil && float64(c.N) >= math.Max(5, float64(n)*.05) && (out.Top == nil || *c.Of > *out.Top.Of) {
			out.Top = &out.Classes[i]
		}
	}
	for _, k := range sortedCounts(w.Race) {
		out.Races = append(out.Races, [2]any{k, w.Race.N[k]})
	}
	regionNames := map[string]string{"eu": "Europe", "us": "Americas", "kr": "Korea", "tw": "Taiwan"}
	for _, k := range sortedCounts(w.Region) {
		name := regionNames[k]
		if name == "" {
			name = strings.ToUpper(k)
		}
		out.Regions = append(out.Regions, [2]any{name, w.Region.N[k]})
	}
	for i, k := range sortedCounts(w.Level) {
		if i >= 3 {
			break
		}
		lv, _ := strconv.Atoi(k)
		out.Levels = append(out.Levels, [2]int{lv, w.Level.N[k]})
	}
	if len(w.Ilvl.Keys) > 0 {
		lo, hi := math.MaxInt, math.MinInt
		total := 0
		for _, k := range w.Ilvl.Keys {
			lv, _ := strconv.Atoi(k)
			lo, hi = min(lo, lv), max(hi, lv)
			total += w.Ilvl.N[k]
		}
		bw := max(1, int(math.Ceil(float64(hi-lo+1)/10)))
		h := &awHist{W: bw, Buckets: map[int]int{}, Min: lo, Max: hi, Own: itemLevel}
		for b := lo; b <= hi; b += bw {
			h.Keys = append(h.Keys, b)
			h.Buckets[b] = 0
		}
		sum := 0
		above := 0
		for _, k := range w.Ilvl.Keys {
			lv, _ := strconv.Atoi(k)
			c := w.Ilvl.N[k]
			h.Buckets[lo+(lv-lo)/bw*bw] += c
			sum += lv * c
			if itemLevel != nil && lv > *itemLevel {
				above += c
			}
		}
		h.Avg = phpRound(float64(sum)/float64(total), 0)
		if itemLevel != nil {
			h.Above = &above
		}
		out.Hist = h
	}
	top := w.Slots["TRINKET_1"] + w.Slots["FINGER_1"]
	bottom := w.Slots["TRINKET_2"] + w.Slots["FINGER_2"]
	if top > 0 {
		out.Slots = append(out.Slots, [2]any{"Top", top})
	}
	if bottom > 0 {
		out.Slots = append(out.Slots, [2]any{"Bottom", bottom})
	}
	if len(out.Slots) == 0 {
		if v := w.Slots["MAIN_HAND"]; v > 0 {
			out.Slots = append(out.Slots, [2]any{"Main hand", v})
		}
		if v := w.Slots["OFF_HAND"]; v > 0 {
			out.Slots = append(out.Slots, [2]any{"Off hand", v})
		}
	}
	pairKeys := sortedCounts(w.Pairs)
	if len(pairKeys) > 8 {
		pairKeys = pairKeys[:8]
	}
	var ids []int
	for _, k := range pairKeys {
		id, _ := strconv.Atoi(k)
		ids = append(ids, id)
	}
	names, err := s.store.ArmoryItemNames(ctx, source, ids)
	if err != nil {
		return nil, err
	}
	for i, k := range pairKeys {
		p := struct {
			ID, Quality, N int
			Name           string
		}{ID: ids[i], Quality: 1, N: w.Pairs.N[k], Name: "Item " + k}
		if nm, ok := names[ids[i]]; ok {
			if nm[0] != "" {
				p.Name = nm[0]
			}
			if q, ok := foreverQuality[nm[1]]; ok {
				p.Quality = q
			}
		}
		out.Pairs = append(out.Pairs, p)
	}
	return out, nil
}

var foreverClassFiles = map[int]string{1: "WARRIOR", 2: "PALADIN", 3: "HUNTER", 4: "ROGUE", 5: "PRIEST", 7: "SHAMAN", 8: "MAGE", 9: "WARLOCK", 11: "DRUID"}

func wearFromStored(x *store.ItemWearers) *wearView {
	if x == nil {
		return nil
	}
	w := &wearView{Name: x.Name, Quality: x.Quality, Players: x.Players, Inspected: x.Inspected, Enchanted: x.Enchanted, Slot: x.Slot,
		SlotShare: x.SlotShare, Factions: map[string]int{}}
	if x.Icon != nil {
		w.Icon = *x.Icon
	}
	if x.LevelMin != nil && x.LevelMax != nil && x.LevelAvg != nil {
		w.Levels = &[3]float64{float64(*x.LevelMin), float64(*x.LevelMax), *x.LevelAvg}
	}
	for _, sp := range x.Splits {
		switch sp.Kind {
		case "class":
			c := ""
			if sp.Color != nil {
				c = *sp.Color
			}
			w.Classes = append(w.Classes, [3]any{sp.Label, c, sp.N})
		case "race":
			w.Races = append(w.Races, [2]any{sp.Label, sp.N})
		default:
			w.Factions[sp.Label] = sp.N
		}
	}
	return w
}

// scansFrom turns snapshot rows into item scans (game prefix and faction split off, one per market and capture).
func scansFrom(source string, rows []store.AuctionScan) []itemScan {
	var out []itemScan
	seen := map[string]bool{}
	for _, m := range rows {
		game := reGamePrefix.ReplaceAllString(m.Game, "")
		faction := "Neutral"
		if f := reFacTail.FindStringSubmatch(game); f != nil {
			faction = f[1]
		}
		realm := reFacTail.ReplaceAllString(game, "")
		key := game + "|" + strconv.FormatInt(m.CapturedAt, 10)
		if source == "classic" {
			region := ""
			if r := reRegionGame.FindStringSubmatch(m.Game); r != nil {
				region = r[1]
			}
			realm = classicEraMarket(strings.TrimSuffix(realm, "-Neutral"), region)
			key = realm + "|" + faction + "|" + strconv.FormatInt(m.CapturedAt, 10)
		}
		if seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, itemScan{realm, faction, m.CapturedAt, m.Quantity, m.Lowest, m.Median, m.WeightedAvg})
	}
	return out
}

func (s *Server) foreverItemModel(ctx context.Context, id int64) (*itemModel, error) {
	src := professionSource
	rows, err := s.store.ItemAuctionScans(ctx, src, id)
	if err != nil {
		return nil, err
	}
	stored, err := s.store.ItemWearersStored(ctx, src, id)
	if err != nil {
		return nil, err
	}
	wearers := wearFromStored(stored)
	raw, err := s.store.ForeverArmoryItemJSON(ctx, id)
	if err != nil {
		return nil, err
	}
	sales, err := s.itemSales(ctx, src, id)
	if err != nil {
		return nil, err
	}
	jr, err := s.journal(ctx)
	if err != nil {
		return nil, err
	}
	loot, err := s.itemLoot(ctx, src, id, jr)
	if err != nil {
		return nil, err
	}
	vlog, err := s.itemVendorLog(ctx, src, id)
	if err != nil {
		return nil, err
	}
	dungeon := jr.itemSources[int(id)]
	if len(rows) == 0 && wearers == nil && raw == nil && (sales == nil || sales.Count == 0) && loot == nil && vlog == nil && len(dungeon) == 0 {
		return nil, store.ErrNotFound
	}
	m := &itemModel{Source: src, ID: id, Wearers: wearers, Dungeon: dungeon, Sales: sales, Loot: loot}
	var armory any
	var armoryName, armoryCat, armoryIconURL string
	var armoryQuality int
	if raw != nil {
		armory = parseJSON(raw)
		armoryName = jstr(armory, "name")
		if armoryName == "" {
			armoryName = fmt.Sprintf("Item %d", id)
		}
		armoryQuality = qualityOf(jstr(armory, "quality", "type"))
		armoryCat = jstr(armory, "inventory_type", "name")
		if armoryCat == "" {
			armoryCat = jstr(armory, "item_subclass", "name")
		}
		if media := iconCache("forever-media")[strconv.FormatInt(id, 10)]; media != "" {
			armoryIconURL = "https://render.worldofwarcraft.com/forever-eu/icons/56/" + media + ".jpg"
		}
		m.Tip = itemTipFrom(armory, false)
	}
	ready, err := s.store.ItemWearersReady(ctx, src)
	if err != nil {
		return nil, err
	}
	if wearers == nil && raw != nil && !ready {
		w, err := s.store.ForeverArmoryWear(ctx, id)
		if err != nil {
			return nil, err
		}
		if w != nil {
			pool, err := s.store.ForeverArmoryWearPool(ctx)
			if err != nil {
				return nil, err
			}
			if m.ArmoryWearers, err = s.armoryWearers(ctx, src, w, pool, m.Tip.Ilvl); err != nil {
				return nil, err
			}
		}
	}
	name := armoryName
	var cat, crafter string
	for _, r := range rows {
		if r.Name != "" && !reItemPlace.MatchString(r.Name) {
			name = r.Name
		}
		if r.Category != "" {
			cat = r.Category
		}
		if r.Crafter != "" {
			crafter = r.Crafter
		}
	}
	m.Scans = scansFrom(src, rows)
	if name == "" {
		switch {
		case wearers != nil && wearers.Name != "":
			name = wearers.Name
		case itemNameCache("forever")[id] != "":
			name = itemNameCache("forever")[id]
		case itemNameCache("classic")[id] != "":
			name = itemNameCache("classic")[id]
		case len(dungeon) > 0:
			name = dungeon[0].Name
		case sales != nil && sales.Name != nil:
			name = *sales.Name
		default:
			name = fmt.Sprintf("Item %d", id)
		}
	}
	m.Name = name
	m.Icon = iconLookup(int(id), "forever", "classic")
	if m.Icon == "" && wearers != nil {
		m.Icon = wearers.Icon
	}
	if cat == "" && wearers != nil {
		cat = wearers.Slot
	}
	if cat == "" && raw != nil {
		cat = armoryCat
	}
	m.Cat, m.Crafter = cat, crafter
	craftedBy := map[string]string{}
	if cat == "Recipes" {
		if mm := reTeachName.FindStringSubmatch(name); mm != nil {
			tid, tcrafter, ok, err := s.store.RecipeTaught(ctx, src, mm[1])
			if err != nil {
				return nil, err
			}
			if ok {
				m.Taught = &struct {
					ID   int64
					Name string
				}{tid, mm[1]}
				for _, p := range professionCatalog(src) {
					if p.Crafter != "" && p.Crafter == tcrafter {
						craftedBy[mm[1]] = p.Slug
					}
				}
			}
		}
	}
	m.Roles = editionProfessionRoles(src, professionCatalog(src), name, cat, crafter, craftedBy)
	switch {
	case wearers != nil:
		q := wearers.Quality
		m.Quality = &q
	case raw != nil:
		m.Quality = &armoryQuality
	case len(dungeon) > 0:
		m.Quality = dungeon[0].Quality
	}
	if m.Icon == "" {
		m.IconURL = armoryIconURL
	}
	m.ArmoryOnly = len(rows) == 0 && wearers == nil && raw != nil
	var sell int64
	if m.Tip != nil {
		sell = m.Tip.Sell
	}
	m.Vendor = vendorVsAH(sell, vlog, m.Scans, sales)
	return m, nil
}

var armorySources = map[string]bool{"retail": true, "mop-classic": true, "classic-progression": true, "classic": true, "sod": true, "hardcore": true, "classic-beta": true}

func (s *Server) armoryItemModel(ctx context.Context, source string, id int64) (*itemModel, error) {
	if !armorySources[source] || id < 1 {
		return nil, store.ErrNotFound
	}
	sales, err := s.itemSales(ctx, source, id)
	if err != nil {
		return nil, err
	}
	raw, err := s.store.ArmoryItemJSON(ctx, source, id)
	if err != nil {
		return nil, err
	}
	market, err := s.store.ItemAuctionScans(ctx, source, id)
	if err != nil {
		return nil, err
	}
	stored, err := s.store.ItemWearersStored(ctx, source, id)
	if err != nil {
		return nil, err
	}
	wearers := wearFromStored(stored)
	if raw == nil && len(market) == 0 && wearers == nil && sales == nil {
		return nil, store.ErrNotFound
	}
	it := parseJSON(raw)
	m := &itemModel{Source: source, ID: id, Wearers: wearers, Sales: sales, LocalOnly: len(market) == 0, ArmoryOnly: len(market) == 0 && raw != nil}
	if raw != nil {
		m.Tip = itemTipFrom(it, true)
	}
	branch := editionBranch[source]
	if branch == "" {
		branch = "retail"
	}
	m.Icon = iconLookup(int(id), source, branch, "classic")
	if m.Icon == "" && wearers != nil {
		m.Icon = wearers.Icon
	}
	var latest *store.AuctionScan
	if len(market) > 0 {
		latest = &market[len(market)-1]
	}
	name := jstr(it, "name")
	if name == "" && latest != nil && latest.Name != "" && !reItemPlace.MatchString(latest.Name) {
		name = latest.Name
	}
	if name == "" && wearers != nil {
		name = wearers.Name
	}
	if name == "" && sales != nil && sales.Name != nil {
		name = *sales.Name
	}
	if name == "" {
		name = itemNameCache(branch)[id]
	}
	if name == "" {
		name = fmt.Sprintf("Item %d", id)
	}
	m.Name = name
	m.Scans = scansFrom(source, market)
	cat := jstr(it, "item_subclass", "name")
	if cat == "" {
		cat = jstr(it, "inventory_type", "name")
	}
	latestCat := ""
	if latest != nil {
		latestCat = latest.Category
		m.Crafter = latest.Crafter
	}
	if cat == "" {
		cat = latestCat
	}
	if cat == "" && wearers != nil {
		cat = wearers.Slot
	}
	if cat == "" {
		cat = "Item"
	}
	m.Cat = cat
	m.Roles = editionProfessionRoles(source, professionCatalog(source), name, latestCat, m.Crafter, nil)
	q := qualityOf(jstr(it, "quality", "type"))
	if wearers != nil {
		q = wearers.Quality
	}
	m.Quality = &q
	ready, err := s.store.ItemWearersReady(ctx, source)
	if err != nil {
		return nil, err
	}
	if raw != nil && !ready {
		w, err := s.store.ArmoryItemWear(ctx, source, id)
		if err != nil {
			return nil, err
		}
		if w != nil {
			pool, err := s.store.ArmoryWearPool(ctx, source)
			if err != nil {
				return nil, err
			}
			if m.ArmoryWearers, err = s.armoryWearers(ctx, source, w, pool, m.Tip.Ilvl); err != nil {
				return nil, err
			}
		}
	}
	if m.Loot, err = s.itemLoot(ctx, source, id, nil); err != nil {
		return nil, err
	}
	vlog, err := s.itemVendorLog(ctx, source, id)
	if err != nil {
		return nil, err
	}
	m.Vendor = vendorVsAH(m.Tip.sellOrZero(), vlog, m.Scans, sales)
	return m, nil
}

func (t *itemTip) sellOrZero() int64 {
	if t == nil {
		return 0
	}
	return t.Sell
}

// ---------------------------------------------------------------- markets (forever_item_markets)

type itemMarkets struct {
	keys    []string
	markets map[string][2]string
	points  [][5]any
	log     [][5]any
}

func buildItemMarkets(scans []itemScan, showNeutral bool) itemMarkets {
	out := itemMarkets{markets: map[string][2]string{}}
	byMarket := map[string][]itemScan{}
	for _, x := range scans {
		gk, gl, ok := foreverRealmGroup(x.Realm)
		if !ok {
			gk, gl = x.Realm, realmNamer{}.name(x.Realm, false)
		}
		key := gk + "|" + x.Faction
		label := gl
		if !(x.Faction == "Neutral" && !showNeutral) {
			label += " · " + x.Faction
		}
		if _, ok := out.markets[key]; !ok {
			out.keys = append(out.keys, key)
		}
		out.markets[key] = [2]string{label, x.Faction}
		byMarket[key] = append(byMarket[key], x)
		out.log = append(out.log, [5]any{key, x.T, x.Qty, x.Lo, x.Med})
	}
	for _, key := range out.keys {
		rows := byMarket[key]
		daySet := map[string]bool{}
		var days []string
		for _, r := range rows {
			d := time.Unix(r.T, 0).UTC().Format("2006-01-02")
			if !daySet[d] {
				daySet[d] = true
				days = append(days, d)
			}
		}
		sort.Strings(days)
		for _, day := range days {
			t0, _ := time.Parse("2006-01-02", day)
			end := t0.Unix() + 86399
			latest := map[string]itemScan{}
			var order []string
			for _, r := range rows {
				if r.T > end {
					continue
				}
				cur, ok := latest[r.Realm]
				if !ok {
					order = append(order, r.Realm)
				}
				if !ok || r.T > cur.T {
					latest[r.Realm] = r
				}
			}
			var list []itemScan
			var qty int64
			lo := int64(math.MaxInt64)
			for _, k := range order {
				list = append(list, latest[k])
				qty += latest[k].Qty
				lo = min(lo, latest[k].Lo)
			}
			sort.SliceStable(list, func(i, j int) bool { return list[i].Med < list[j].Med })
			med := list[len(list)-1].Med
			var acc int64
			for _, r := range list {
				acc += r.Qty
				if acc*2 >= qty {
					med = r.Med
					break
				}
			}
			out.points = append(out.points, [5]any{key, t0.Unix() + 12*3600, qty, lo, med})
		}
	}
	return out
}

// ---------------------------------------------------------------- the Forever elixir market report

var foreverElixirReagents = map[int64][][2]int64{
	2454:   {{2449, 1}, {765, 1}, {3371, 1}},
	2458:   {{2449, 2}, {2447, 1}, {3371, 1}},
	3382:   {{2447, 1}, {2449, 2}, {3371, 1}},
	5997:   {{765, 1}, {2447, 1}, {3371, 1}},
	247754: {{2447, 1}, {3371, 1}},
	247755: {{765, 1}, {3371, 1}},
}

type marketReport struct {
	Market         string
	Count          int
	AverageUnit    *int64
	TypicalSecs    *int64
	Listed         *int64
	IngredientCost *int64
	HerbValue      *int64
}

func (s *Server) elixirMarketReport(ctx context.Context, id int64, reagents [][2]int64) (*marketReport, error) {
	ids := []int64{id}
	for _, r := range reagents {
		ids = append(ids, r[0])
	}
	rows, err := s.store.AddonSalesFor(ctx, professionSource, ids)
	if err != nil {
		return nil, err
	}
	type agg struct {
		count      int
		units, tot int64
		last       int64
		times      []int64
	}
	sales := map[int64]map[string]*agg{}
	scopeOrder := map[int64][]string{}
	for _, r := range rows {
		key := auctionMarketKeyForever(r.Region, r.Realm)
		if key == "" || (r.Faction != "Alliance" && r.Faction != "Horde") || r.Quantity <= 0 {
			continue
		}
		scope := key + "|" + r.Faction
		if sales[r.ItemID] == nil {
			sales[r.ItemID] = map[string]*agg{}
		}
		e := sales[r.ItemID][scope]
		if e == nil {
			e = &agg{}
			sales[r.ItemID][scope] = e
			scopeOrder[r.ItemID] = append(scopeOrder[r.ItemID], scope)
		}
		e.count++
		e.units += r.Quantity
		e.tot += r.Total
		e.last = max(e.last, r.SoldAt)
		if r.Secs != nil {
			e.times = append(e.times, *r.Secs)
		}
	}
	markets := sales[id]
	if len(markets) == 0 {
		return nil, nil
	}
	order := append([]string(nil), scopeOrder[id]...)
	sort.SliceStable(order, func(i, j int) bool {
		a, b := markets[order[i]], markets[order[j]]
		if a.count != b.count {
			return a.count > b.count
		}
		return a.last > b.last
	})
	scope := order[0]
	ms := markets[scope]
	parts := strings.SplitN(scope, "|", 2)
	key, faction := parts[0], parts[1]
	kp := strings.SplitN(key, ":", 2)
	quotes, err := s.store.LatestQuotes(ctx, professionSource, ids)
	if err != nil {
		return nil, err
	}
	best := map[int64]store.LatestQuote{}
	for _, q := range quotes {
		gk, _, ok := foreverRealmGroup(q.Game)
		if !ok || gk != key || !strings.HasSuffix(q.Game, "-"+faction) {
			continue
		}
		if cur, ok := best[q.ItemID]; !ok || cur.CapturedAt < q.CapturedAt {
			best[q.ItemID] = q
		}
	}
	var cost *int64
	var c0 int64
	cost = &c0
	herbs := new(float64)
	for _, r := range reagents {
		q, ok := best[r[0]]
		if cost != nil && ok && q.Median > 0 {
			v := *cost + r[1]*q.Median
			cost = &v
		} else {
			cost = nil
		}
		if r[0] == 3371 {
			continue
		}
		mat := sales[r[0]][scope]
		if herbs != nil && mat != nil {
			v := *herbs + float64(r[1])*float64(mat.tot)/float64(mat.units)
			herbs = &v
		} else {
			herbs = nil
		}
	}
	avg := int64(phpRound(float64(ms.tot)/float64(ms.units), 0))
	rep := &marketReport{Market: strings.ToUpper(kp[0]) + " " + kp[1] + " · " + faction, Count: ms.count, AverageUnit: &avg, IngredientCost: cost}
	if len(ms.times) >= 3 {
		t := append([]int64(nil), ms.times...)
		sort.Slice(t, func(i, j int) bool { return t[i] < t[j] })
		v := t[(len(t)-1)/2]
		rep.TypicalSecs = &v
	}
	if q, ok := best[id]; ok {
		v := q.Quantity
		rep.Listed = &v
	}
	if herbs != nil {
		v := int64(phpRound(*herbs, 0))
		rep.HerbValue = &v
	}
	return rep, nil
}

// ---------------------------------------------------------------- page

type itemBody struct {
	Title, Desc, HTML, Data, Scope, Name string
	Listed                               bool
}

func (s *Server) itemPage(w http.ResponseWriter, r *http.Request) {
	ed, err := s.edition(r)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id < 1 || (ed.Key == professionSource && id > 9999999) || id > 9999999999 {
		s.notFound(w, r)
		return
	}
	body, err := cached(s, w, r, fmt.Sprintf("skin:itempage:%s:%d", ed.Key, id), func(ctx context.Context) (itemBody, error) {
		var m *itemModel
		var err error
		if ed.Key == professionSource {
			m, err = s.foreverItemModel(ctx, id)
		} else {
			m, err = s.armoryItemModel(ctx, ed.Key, id)
		}
		if err != nil {
			return itemBody{}, err
		}
		return s.renderItem(ctx, &ed, m)
	})
	if err != nil {
		s.fail(w, r, err)
		return
	}
	v := view{tmpl: "item", title: body.Title, desc: body.Desc, pageKey: "auction-house", ed: &ed, body: body,
		script: "item", vars: map[string]string{"data": body.Data, "name": jsData(body.Name), "scope": jsData(body.Scope)}}
	s.render(w, r, v)
}

// itemDur is item.php's $dur: 4500 -> "1h 15m"; 200000 -> "2d 7h".
func itemDur(sec int64) string {
	if sec < 3600 {
		return strconv.FormatInt(max(1, sec/60), 10) + "m"
	}
	if sec < 86400 {
		out := strconv.FormatInt(sec/3600, 10) + "h"
		if m := sec % 3600 / 60; m > 0 {
			out += " " + strconv.FormatInt(m, 10) + "m"
		}
		return out
	}
	out := strconv.FormatInt(sec/86400, 10) + "d"
	if h := sec % 86400 / 3600; h > 0 {
		out += " " + strconv.FormatInt(h, 10) + "h"
	}
	return out
}

func itemAgo(t int64) string {
	sec := time.Now().Unix() - t
	if sec < 60 {
		return "just now"
	}
	return itemDur(sec) + " ago"
}

// itemSaleDuration is item_sale_duration().
func itemSaleDuration(sec int64) string {
	if sec < 60 {
		return strconv.FormatInt(sec, 10) + "s"
	}
	if sec < 3600 {
		return strconv.FormatInt(sec/60, 10) + "m"
	}
	out := strconv.FormatInt(sec/3600, 10) + "h"
	if m := sec % 3600 / 60; m > 0 {
		out += " " + strconv.FormatInt(m, 10) + "m"
	}
	return out
}

// saleDurationCell is sale_duration_cell().
func saleDurationCell(secs *int64, sold int64, posted *int64) string {
	if secs != nil {
		return esc(itemSaleDuration(*secs))
	}
	if posted != nil && sold >= *posted {
		return `<span class="dim" title="Sold some time within this: the seller&#39;s log shows when the auction was listed and when the gold was collected, not the moment it sold">&le; ` +
			esc(itemSaleDuration(sold-*posted)) + `</span>`
	}
	return `<span class="dim" title="This listing wasn&#39;t in the seller&#39;s log">—</span>`
}

// saleMarketInterval is item_sale_market_interval().
func saleMarketInterval(sec int64) string {
	switch {
	case sec <= 5:
		return "a few seconds"
	case sec < 60:
		return strconv.FormatInt(int64(math.Round(float64(sec)/5))*5, 10) + " seconds"
	case sec < 3600:
		m := int64(math.Round(float64(sec) / 60))
		if m == 1 {
			return "a minute"
		}
		return strconv.FormatInt(m, 10) + " minutes"
	case sec < 86400:
		h := int64(math.Round(float64(sec) / 3600))
		if h == 1 {
			return "an hour"
		}
		return strconv.FormatInt(h, 10) + " hours"
	}
	d := int64(math.Round(float64(sec) / 86400))
	if d == 1 {
		return "a day"
	}
	return strconv.FormatInt(d, 10) + " days"
}

func pctInt(n, d int) int {
	if d == 0 {
		return 0
	}
	return int(phpRound(100*float64(n)/float64(d), 0))
}

func numberFormat1(f float64) string { return commasFloat(f, 1) }

// commasFloat is PHP number_format($f, $dec).
func commasFloat(f float64, dec int) string {
	s := strconv.FormatFloat(phpRound(math.Abs(f), dec), 'f', dec, 64)
	ip, fp, _ := strings.Cut(s, ".")
	n, _ := strconv.ParseInt(ip, 10, 64)
	out := commas(n)
	if fp != "" {
		out += "." + fp
	}
	if f < 0 && strings.Trim(s, "0.") != "" {
		out = "-" + out
	}
	return out
}

var qualityColor = map[int]string{0: "#9d9d9d", 1: "#ffffff", 2: "#1eff00", 3: "#0070dd", 4: "#a335ee", 5: "#ff8000", 6: "#e6cc80", 7: "#00ccff"}

func (s *Server) renderItem(ctx context.Context, ed *store.Edition, m *itemModel) (itemBody, error) {
	label := seoLabel(ed.Label)
	b := itemBody{Name: m.Name, Listed: len(m.Scans) > 0}
	if ed.Key == professionSource {
		b.Title = m.Name + " – " + label + map[bool]string{true: " Auction Price History", false: " Item"}[len(m.Scans) > 0] + " – WoWCensus"
		if len(m.Scans) > 0 {
			b.Desc = label + " auction house prices for " + m.Name + ": current listings per region and ruleset, price and supply history from in-game scans" +
				map[bool]string{true: ", and who wears it.", false: "."}[m.Wearers != nil]
		} else {
			b.Desc = label + " " + m.Name + ": which classes, races and levels wear it, from inspected characters."
		}
	} else {
		b.Title = m.Name + " – " + label + map[bool]string{true: " Auction Price History", false: " Item"}[len(m.Scans) > 0] + " – WoWCensus"
		if len(m.Scans) > 0 {
			b.Desc = label + " auction house prices and current listed supply for " + m.Name + " from in-game scans."
		} else {
			b.Desc = label + " item profile for " + m.Name + map[bool]string{true: ", including completed auction sales.", false: "."}[m.Sales != nil]
		}
	}
	mk := buildItemMarkets(m.Scans, m.Source == "classic")
	markets := jobj{}
	for _, k := range mk.keys {
		markets = append(markets, jkv{k, []string{mk.markets[k][0], mk.markets[k][1]}})
	}
	lastScan := jobj{}
	lastIdx := map[string]int{}
	for _, l := range mk.log {
		k := l[0].(string)
		t := l[1].(int64)
		if i, ok := lastIdx[k]; ok {
			if t > lastScan[i].V.(int64) {
				lastScan[i].V = t
			}
		} else {
			lastIdx[k] = len(lastScan)
			lastScan = append(lastScan, jkv{k, t})
		}
	}
	points := [][]any{}
	for _, p := range mk.points {
		points = append(points, []any{p[0], p[1], p[2], p[3], p[4]})
	}
	var marketsJS, lastJS any = markets, lastScan
	if len(markets) == 0 {
		marketsJS, lastJS = []any{}, []any{}
	}
	b.Data = jsData(jobj{{"generated", utcStamp(time.Now())}, {"markets", marketsJS}, {"points", points}, {"scans", len(mk.log)}, {"lastScan", lastJS}})
	b.Scope = "latest scans per region, ruleset and faction"
	if m.Source == "classic" {
		b.Scope = "latest scans per realm cluster and auction house"
	}

	var rep *marketReport
	if reagents, ok := foreverElixirReagents[m.ID]; ok && m.Source == professionSource && m.Sales != nil {
		var err error
		if rep, err = s.elixirMarketReport(ctx, m.ID, reagents); err != nil {
			return b, err
		}
	}
	if rep == nil {
		rep = &marketReport{}
		if m.Sales != nil {
			rep.Count, rep.AverageUnit = m.Sales.Count, m.Sales.AverageUnit
			if m.Sales.Timed >= 3 {
				rep.TypicalSecs = m.Sales.MedianSecs
			}
		}
		latestListings := map[string][2]int64{}
		for _, p := range mk.points {
			k, day, q := p[0].(string), p[1].(int64), p[2].(int64)
			if cur, ok := latestListings[k]; !ok || day > cur[0] {
				latestListings[k] = [2]int64{day, q}
			}
		}
		if len(latestListings) > 0 {
			var sum int64
			for _, v := range latestListings {
				sum += v[1]
			}
			rep.Listed = &sum
		}
	}
	html, err := s.itemHTML(ctx, ed, m, rep)
	b.HTML = html
	return b, err
}

func (s *Server) itemHTML(ctx context.Context, ed *store.Edition, m *itemModel, rep *marketReport) (string, error) {
	var o strings.Builder
	w := func(parts ...string) {
		for _, p := range parts {
			o.WriteString(p)
		}
	}
	icon := m.Icon
	if icon == "" {
		icon = "inv_misc_questionmark"
	}
	listed := len(m.Scans) > 0
	tip := m.Tip
	aw := m.ArmoryWearers
	onlyFaction := ""
	if aw != nil && len(aw.Factions.Keys) == 1 {
		onlyFaction = aw.Factions.Keys[0]
	}
	lvTop, lvTopN := 0, 0
	if aw != nil && len(aw.Levels) > 0 {
		lvTop, lvTopN = aw.Levels[0][0], aw.Levels[0][1]
	}
	bopNote := tip != nil && tip.BOP && !listed
	fmtI := func(n int) string { return commas(int64(n)) }
	cat := m.Cat
	if cat == "" {
		cat = "Item"
	}
	nameColor := "#ffffff"
	if m.Quality != nil {
		if c, ok := qualityColor[*m.Quality]; ok {
			nameColor = c
		}
	}
	itemBase := "/" + ed.Dir + "/item/"

	w(`  <main class="main">`, "\n    ", string(crumbHTML(ed, "Auction House", edURL(ed, "auction-house"), m.Name, "")), "\n\n")
	w(`    <div class="it-hero">`, "\n")
	img := m.IconURL
	if img == "" {
		img = "/assets/images/wow/icons/large/" + icon + ".jpg"
	}
	w(`      <div class="emb"><img src="`, esc(img), `" alt="" width="64" height="64"></div>`, "\n      <div>\n")
	w(`        <div class="kick">`, esc(cat), ` · `, esc(editionSubtitle(ed)), "</div>\n")
	w(`        <h1 style="color:`, esc(nameColor), `">`, esc(m.Name), "</h1>\n", `        <div class="meta">`, "\n")
	if m.Crafter != "" {
		w(`          <span>Crafted by `, esc(m.Crafter), "</span>")
	}
	if m.Taught != nil {
		w(`          <span>Teaches <a href="`, esc(fmt.Sprintf("/forever/item/%d", m.Taught.ID)), `">`, esc(m.Taught.Name), "</a></span>")
	}
	w(`          <span>Item ID `, strconv.FormatInt(m.ID, 10), "</span>\n")
	if tip != nil {
		if tip.Ilvl != nil {
			w(`          <span class="chip">Item Level `, strconv.Itoa(*tip.Ilvl), "</span>")
		}
		if tip.Binding != "" {
			w(`          <span class="chip`, map[bool]string{true: " red", false: ""}[tip.BOP], `">`, esc(tip.Binding), "</span>")
		}
		if tip.Unique != "" {
			w(`          <span class="chip">`, esc(tip.Unique), "</span>")
		}
	}
	if onlyFaction != "" {
		w(`          <span class="chip red">`, esc(onlyFaction), " only (as seen)</span>\n")
	}
	w("        </div>\n      </div>\n")
	if len(m.Roles) > 0 {
		catalog := professionCatalog(m.Source)
		w(`      <div class="it-side">`, "\n", `        <div class="it-used"><span>Used in</span>`, "\n")
		gathering := map[string]bool{"herbalism": true, "mining": true, "skinning": true, "fishing": true}
		roleLabel := map[string]string{"mats": "Material", "crafted": "Crafted", "recipes": "Recipe"}
		for _, r := range m.Roles {
			p := profByslug(catalog, r.slug)
			role := roleLabel[r.role]
			if r.role == "mats" && gathering[r.slug] {
				role = "Gathered"
			}
			w(`          <a href="`, esc("/"+ed.Dir+"/professions/"+r.slug), `" data-tip="`, esc(p.Name), `|`, esc(role), `" aria-label="`, esc(p.Name),
				`"><img src="/assets/images/wow/icons/large/`, esc(p.Icon), `.jpg" alt="" width="30" height="30"></a>`, "\n")
		}
		w("        </div>\n      </div>\n")
	}
	w("    </div>\n")
	if ed.Key == professionSource {
		w(string(contributeNotice()), "\n")
	}
	w("\n")

	if wv := m.Wearers; wv != nil {
		maxClass := 0
		for _, c := range wv.Classes {
			maxClass = max(maxClass, c[2].(int))
		}
		fa, fh := wv.Factions["Alliance"], wv.Factions["Horde"]
		w("    ", string(sectionOpen(map[string]any{"title": "Who Wears It", "icon": "p", "sub": "from " + fmtI(wv.Inspected) + " inspected characters"})), "\n")
		w(`        <div class="tiles">`, "\n")
		w(`          <div class="stat"><span>Worn by</span><b>`, fmtI(wv.Players), "</b><em>inspected characters</em></div>\n")
		share := "—"
		if wv.SlotShare != nil {
			share = esc(phpNum(*wv.SlotShare)) + "%"
		}
		w(`          <div class="stat"><span>`, esc(wv.Slot), ` share</span><b>`, share, "</b><em>of characters with that slot filled</em></div>\n")
		w(`          <div class="stat"><span>Enchanted</span><b>`, strconv.Itoa(int(wv.Enchanted)), "%</b><em>of the copies worn</em></div>\n")
		lvB, lvE := "—", "unknown"
		if wv.Levels != nil {
			lvB, lvE = esc(phpNum(wv.Levels[2])), fmt.Sprintf("average · %d–%d", int(wv.Levels[0]), int(wv.Levels[1]))
		}
		w(`          <div class="stat"><span>Wearer level</span><b>`, lvB, `</b><em>`, lvE, "</em></div>\n        </div>\n")
		w(`        <div class="it-wear">`, "\n", `          <div class="it-bars"><h3>By class</h3>`, "\n")
		for _, c := range wv.Classes {
			name, col, n := c[0].(string), c[1].(string), c[2].(int)
			w(`            <div class="it-bar" data-tip="`, esc(name), `|`, fmtI(n), ` wearing it|`, phpNum(phpRound(100*float64(n)/float64(wv.Players), 1)), `% of wearers"><span style="color:`, esc(col), `">`, esc(name),
				`</span><span class="tr"><i data-w="`, phpNum(phpRound(100*float64(n)/float64(maxClass), 1)), `%" style="background:`, esc(col), `"></i></span><span class="v">`,
				phpNum(phpRound(100*float64(n)/float64(wv.Players), 0)), "%</span></div>\n")
		}
		w("          </div>\n", `          <div class="it-bars"><h3>By faction</h3>`, "\n")
		w(`            <div class="it-fac" data-tip="Faction|Alliance `, fmtI(fa), `|Horde `, fmtI(fh), `"><i style="flex:`, strconv.Itoa(fa), `;background:linear-gradient(#5aa0ff,#2f6ad0)"></i><i style="flex:`, strconv.Itoa(fh), ";background:linear-gradient(#ff5a4a,#a01a10)\"></i></div>\n")
		pa, ph := 0.0, 0.0
		if wv.Players > 0 {
			pa, ph = phpRound(100*float64(fa)/float64(wv.Players), 0), phpRound(100*float64(fh)/float64(wv.Players), 0)
		}
		w(`            <div class="it-bar" style="grid-template-columns:1fr auto"><span style="color:#9cc8ff">Alliance `, phpNum(pa), `%</span><span style="color:#ffa090">Horde `, phpNum(ph), "%</span></div>\n")
		w(`            <h3 style="margin-top:8px">By race</h3>`, "\n")
		maxRace := 1
		if len(wv.Races) > 0 {
			maxRace = wv.Races[0][1].(int)
		}
		for i, rr := range wv.Races {
			if i >= 6 {
				break
			}
			race, n := rr[0].(string), rr[1].(int)
			race = strings.NewReplacer("High Order Skyborne", "Skyborne (A)", "Windshaper Skyborne", "Skyborne (H)").Replace(race)
			w(`            <div class="it-bar"><span>`, esc(race), `</span><span class="tr"><i data-w="`, phpNum(phpRound(100*float64(n)/float64(maxRace), 1)), `%" style="background:linear-gradient(#ffd75a,#b07a00)"></i></span><span class="v">`,
				phpNum(phpRound(100*float64(n)/float64(wv.Players), 0)), "%</span></div>\n")
		}
		w("          </div>\n        </div>\n")
		w(`        <p class="tfoot">Counts each inspected character once, from the same inspections as the <a href="`, esc(edURL(ed, "gear")), `">Gear</a> page. Characters aren't named here.</p>`, "\n")
		w("    ", string(sectionClose()), "\n")
	}
	w("\n")

	if tip != nil {
		w("    ", string(sectionOpen(map[string]any{"title": "The Item", "icon": "", "sub": "from a Battle.net Armory equipment snapshot"})), "\n")
		w(`        <div class="it-top`, map[bool]string{true: "", false: " solo"}[aw != nil], "\">\n          <div>\n", `            <div class="it-tt">`, "\n")
		w(`              <div class="n" style="color:`, esc(nameColor), `">`, esc(m.Name), "</div>\n")
		if tip.Ilvl != nil {
			w(`              <div class="y">Item Level `, strconv.Itoa(*tip.Ilvl), "</div>")
		}
		w("\n")
		if tip.Binding != "" {
			w(`              <div>`, esc(tip.Binding), "</div>")
		}
		w("\n")
		if tip.Unique != "" {
			w(`              <div>`, esc(tip.Unique), "</div>")
		}
		w("\n")
		if tip.Slot != "" {
			w(`              <div class="r"><span>`, esc(tip.Slot), `</span><span>`, esc(tip.Type), "</span></div>")
		}
		w("\n")
		if tip.Weapon != nil {
			w(`              <div class="r"><span>`, esc(tip.Weapon[0]), `</span><span>`, esc(tip.Weapon[1]), `</span></div><div>`, esc(tip.Weapon[2]), "</div>")
		}
		w("\n")
		if tip.Armor != "" {
			w(`              <div>`, esc(tip.Armor), "</div>")
		}
		w("\n")
		for _, st := range tip.Stats {
			w(`<div`, map[bool]string{true: ` class="g"`, false: ""}[st[1].(bool)], `>`, esc(st[0].(string)), "</div>")
		}
		w("\n")
		if tip.Classes != "" {
			w(`              <div>`, esc(tip.Classes), "</div>")
		}
		w("\n")
		if tip.Requires != "" {
			w(`              <div>`, esc(tip.Requires), "</div>")
		}
		w("\n")
		for _, sp := range tip.Spells {
			w(`<div class="g">`, esc(sp), "</div>")
		}
		w("\n")
		if tip.Sell > 0 {
			w(`              <div style="margin-top:4px">Sell Price: `, string(money(tip.Sell)), "</div>")
		}
		w("\n            </div>\n")
		if bopNote {
			w(`            <div class="it-why"><b>Not on the Auction House.</b> It binds when picked up, so it can't be traded or listed.`)
			if tip.Sell > 0 {
				w(` A vendor buys it for `, string(money(tip.Sell)), `.`)
			}
			w("</div>\n")
		}
		w("          </div>\n")
		if aw != nil {
			top3 := aw.Classes
			if len(top3) > 3 {
				top3 = top3[:3]
			}
			top3n := 0
			var names []string
			for _, c := range top3 {
				top3n += c.N
				names = append(names, "<b>"+esc(c.Name)+"s</b>")
			}
			list := ""
			if len(names) > 1 {
				list = strings.Join(names[:len(names)-1], ", ") + " and " + names[len(names)-1]
			} else if len(names) == 1 {
				list = names[0]
			}
			ofx := func() string {
				if onlyFaction != "" {
					return esc(onlyFaction) + " "
				}
				return ""
			}
			w("          <div>\n", `            <div class="tiles">`, "\n")
			w(`              <div class="stat"><span>Worn by</span><b>`, fmtI(aw.Players), `</b><em>Armory character`, map[bool]string{true: "", false: "s"}[aw.Players == 1], "</em></div>\n")
			adoption := "0"
			if aw.Pool > 0 {
				dec := 0
				if aw.Players*100 < aw.Pool {
					dec = 1
				}
				adoption = esc(phpNum(phpRound(100*float64(aw.Players)/float64(aw.Pool), dec)))
			}
			adLabel := "Adoption"
			if onlyFaction != "" {
				adLabel = esc(onlyFaction) + " adoption"
			}
			w(`              <div class="stat"><span>`, adLabel, `</span><b>`, adoption, `%</b><em>of `, fmtI(aw.Pool), ` `, ofx(), "characters on file</em></div>\n")
			if aw.Top != nil {
				w(`              <div class="stat"><span>Top class</span><b style="color:`, esc(aw.Top.Color), `">`, esc(aw.Top.Name), `</b><em>`, strconv.Itoa(int(*aw.Top.Of)), `% of `, ofx(), esc(aw.Top.Name), "s wear one</em></div>\n")
			}
			if aw.Hist != nil {
				w(`              <div class="stat"><span>Wearer gear</span><b>`, strconv.Itoa(int(aw.Hist.Avg)), `</b><em>avg equipped item level · `, strconv.Itoa(aw.Hist.Min), `–`, strconv.Itoa(aw.Hist.Max), "</em></div>\n")
			}
			w("            </div>\n", `            <div class="it-why sum">`, "\n")
			if len(aw.Classes) > 1 {
				w(`              Most worn by `, list, `, together `, strconv.Itoa(pctInt(top3n, aw.Players)), "% of wearers.\n")
			} else {
				w(`              Only `, list, " are seen wearing it.\n")
			}
			if onlyFaction != "" {
				w(` Every wearer seen is `, esc(onlyFaction), `.`)
			}
			if len(aw.Levels) > 0 {
				w(` `, strconv.Itoa(pctInt(lvTopN, aw.Players)), `% are level `, strconv.Itoa(lvTop), `.`)
			}
			w("            </div>\n          </div>\n")
		}
		w("        </div>\n    ", string(sectionClose()), "\n")
	}
	w("\n")

	if aw != nil {
		maxClass := 0
		for _, c := range aw.Classes {
			maxClass = max(maxClass, c.N)
		}
		w("    ", string(sectionOpen(map[string]any{"title": "Who Wears It", "icon": "p", "sub": fmtI(aw.Players) + " of " + fmtI(aw.Chars) + " Armory characters with gear on file"})), "\n")
		w(`        <div class="it-wear">`, "\n", `          <div class="it-bars"><h3>By class</h3>`, "\n")
		w(`            <div class="hd"><span></span><span>Class</span><span></span><span>Wearers</span><span>Of class</span></div>`, "\n")
		for _, c := range aw.Classes {
			tipTxt := esc(c.Name) + "|" + fmtI(c.N) + " wearing it|" + strconv.Itoa(pctInt(c.N, aw.Players)) + "% of wearers"
			if c.Of != nil {
				tipTxt += "|" + phpNum(*c.Of) + "% of " + fmtI(c.Pool) + " " + esc(c.Name) + "s on file"
			}
			w(`            <div class="it-bar cls" data-tip="`, tipTxt, `">`)
			if c.File != "" {
				w(`<img src="/wow2008/class-icons/`, esc(strings.ReplaceAll(c.File, "deathknight", "death-knight")), `.png" alt="">`)
			} else {
				w(`<span></span>`)
			}
			ad := "—"
			if c.Of != nil {
				ad = phpNum(*c.Of) + "%"
			}
			hl := ""
			if aw.Top != nil && aw.Top.Name == c.Name {
				hl = ` style="color:#ffd75a"`
			}
			w(`<span style="color:`, esc(c.Color), `">`, esc(c.Name), `</span><span class="tr"><i data-w="`, phpNum(phpRound(100*float64(c.N)/float64(maxClass), 1)), `%" style="background:`, esc(c.Color),
				`"></i></span><span class="v">`, strconv.Itoa(pctInt(c.N, aw.Players)), `%</span><span class="ad"`, hl, `>`, ad, "</span></div>\n")
		}
		ofx := ""
		if onlyFaction != "" {
			ofx = esc(onlyFaction) + " "
		}
		w(`            <p class="note"><b>Of class</b> = share of that class's `, ofx, "Armory characters wearing it, so big classes don't win by size alone.</p>\n          </div>\n")
		fa, fh := aw.Factions.N["Alliance"], aw.Factions.N["Horde"]
		w(`          <div class="it-bars"><h3>By faction</h3>`, "\n")
		w(`            <div class="it-fac" data-tip="Faction|Alliance `, fmtI(fa), `|Horde `, fmtI(fh), `"><i style="flex:`, strconv.Itoa(fa), `;background:linear-gradient(#5aa0ff,#2f6ad0)"></i><i style="flex:`, strconv.Itoa(fh), ";background:linear-gradient(#ff5a4a,#a01a10)\"></i></div>\n")
		w(`            <div class="it-bar" style="grid-template-columns:1fr auto"><span style="color:#9cc8ff">Alliance `, strconv.Itoa(pctInt(fa, aw.Players)), `%</span><span style="color:#ffa090">Horde `, strconv.Itoa(pctInt(fh, aw.Players)), "%</span></div>\n")
		w(`            <h3 style="margin-top:8px">By race</h3>`, "\n")
		maxRace := 1
		if len(aw.Races) > 0 {
			maxRace = aw.Races[0][1].(int)
		}
		for i, rr := range aw.Races {
			if i >= 6 {
				break
			}
			race, n := rr[0].(string), rr[1].(int)
			race = strings.NewReplacer("High Order Skyborne", "Skyborne (A)", "Windshaper Skyborne", "Skyborne (H)").Replace(race)
			w(`            <div class="it-bar"><span>`, esc(race), `</span><span class="tr"><i data-w="`, phpNum(phpRound(100*float64(n)/float64(maxRace), 1)), `%" style="background:linear-gradient(#ffd75a,#b07a00)"></i></span><span class="v">`,
				strconv.Itoa(pctInt(n, aw.Players)), "%</span></div>\n")
		}
		w(`            <h3 style="margin-top:8px">By region</h3>`, "\n")
		maxReg := 1
		if len(aw.Regions) > 0 {
			maxReg = aw.Regions[0][1].(int)
		}
		for _, rr := range aw.Regions {
			reg, n := rr[0].(string), rr[1].(int)
			w(`            <div class="it-bar"><span>`, esc(reg), `</span><span class="tr"><i data-w="`, phpNum(phpRound(100*float64(n)/float64(maxReg), 1)), `%" style="background:linear-gradient(#9cc8ff,#2f6ad0)"></i></span><span class="v">`,
				strconv.Itoa(pctInt(n, aw.Players)), "%</span></div>\n")
		}
		w("          </div>\n        </div>\n\n", `        <div class="it-three">`, "\n")
		if h := aw.Hist; h != nil {
			hmax := 0
			for _, v := range h.Buckets {
				hmax = max(hmax, v)
			}
			if hmax == 0 {
				hmax = 1
			}
			w(`          <div class="it-bars"><h3>Wearers' equipped item level</h3>`, "\n", `            <div class="it-hist">`, "\n")
			isMe := func(b int) bool { return h.Own != nil && *h.Own >= b && *h.Own < b+h.W }
			for _, bk := range h.Keys {
				n := h.Buckets[bk]
				rng := strconv.Itoa(bk)
				if h.W > 1 {
					rng = strconv.Itoa(bk) + "–" + strconv.Itoa(bk+h.W-1)
				}
				me := isMe(bk)
				w(`              <div`, map[bool]string{true: ` class="me"`, false: ""}[me], ` data-tip="Item level `, rng, `|`, fmtI(n), ` wearer`, map[bool]string{true: "", false: "s"}[n == 1])
				if me {
					w(`|This item is `, strconv.Itoa(*h.Own))
				}
				w(`"><i style="height:`, phpNum(phpRound(100*float64(n)/float64(hmax), 1)), "%\"></i></div>\n")
			}
			w("            </div>\n", `            <div class="it-hx">`)
			for _, bk := range h.Keys {
				w(`<span`, map[bool]string{true: ` class="me"`, false: ""}[isMe(bk)], `>`, strconv.Itoa(bk), `</span>`)
			}
			w("</div>\n")
			if h.Own != nil && h.Above != nil {
				w(`            <p class="note"><b>`, strconv.Itoa(pctInt(*h.Above, aw.Players)), `%</b> of wearers have an equipped item level above this item's own `, strconv.Itoa(*h.Own), ".</p>\n")
			}
			w("          </div>\n")
		}
		if len(aw.Levels) > 0 {
			w(`          <div class="it-bars"><h3>Character level</h3>`, "\n")
			w(`            <div class="it-big">`, strconv.Itoa(pctInt(lvTopN, aw.Players)), `%<small>at level `, strconv.Itoa(lvTop), "</small></div>\n")
			for _, l := range aw.Levels {
				w(`            <div class="it-bar" style="grid-template-columns:1fr auto"><span>Level `, strconv.Itoa(l[0]), `</span><span class="v">`, fmtI(l[1]), "</span></div>\n")
			}
			w("          </div>\n")
		}
		if len(aw.Slots) == 2 {
			s1, n1 := aw.Slots[0][0].(string), aw.Slots[0][1].(int)
			s2, n2 := aw.Slots[1][0].(string), aw.Slots[1][1].(int)
			st := n1 + n2
			w(`          <div class="it-bars"><h3>Slot</h3>`, "\n")
			w(`            <div class="it-split"><span style="flex:`, strconv.Itoa(n1), `;background:linear-gradient(#ffd75a,#b07a00)">`, esc(s1), ` `, strconv.Itoa(pctInt(n1, st)), `%</span><span style="flex:`, strconv.Itoa(n2),
				`;background:linear-gradient(#c8a050,#7a5a20)">`, esc(s2), ` `, strconv.Itoa(pctInt(n2, st)), "%</span></div>\n")
			w(`            <p class="note">Worn in the `, esc(strings.ToLower(s1)), ` slot `, fmtI(n1), ` times and the `, esc(strings.ToLower(s2)), ` slot `, fmtI(n2), " times.</p>\n          </div>\n")
		}
		w("        </div>\n    ", string(sectionClose()), "\n\n")
		if len(aw.Pairs) > 0 {
			maxPair := aw.Pairs[0].N
			slotWord := "other"
			if tip != nil && strings.Contains(strings.ToLower(tip.Slot), "finger") {
				slotWord = "ring"
			}
			w("    ", string(sectionOpen(map[string]any{"title": "Often Worn With", "icon": "", "sub": "the item in the matching " + slotWord + " slot on the same characters"})), "\n")
			w(`        <div class="it-pairs">`, "\n")
			for _, p := range aw.Pairs {
				w(`          <div class="it-pair" data-tip="`, esc(p.Name), `|`, fmtI(p.N), ` of `, fmtI(aw.Players), ` wearers"><a class="q`, strconv.Itoa(p.Quality), `" href="`, esc(itemBase+strconv.Itoa(p.ID)), `">`, esc(p.Name),
					`</a><span class="tr"><i data-w="`, phpNum(phpRound(100*float64(p.N)/float64(maxPair), 1)), `%"></i></span><span class="v">`, strconv.Itoa(pctInt(p.N, aw.Players)), "%</span></div>\n")
			}
			w("        </div>\n", `        <p class="tfoot">From each character's latest Armory snapshot. Characters aren't named here.</p>`, "\n    ", string(sectionClose()), "\n")
		}
	}
	w("\n")

	sales := m.Sales
	if !listed && !bopNote && sales == nil {
		w("    ", string(sectionOpen(map[string]any{"title": "Auction House", "icon": "g"})), "\n", `        <div class="it-nomkt">`)
		switch {
		case m.ArmoryOnly:
			w(`Seen equipped on characters from the Battle.net Armory. No auction scan has seen <b>`, esc(m.Name), `</b> listed yet.`)
		case m.LocalOnly:
			w(`This item page was created from equipment observed on inspected characters. No auction scan has seen <b>`, esc(m.Name), `</b> listed yet.`)
		default:
			w(`No auction scan has seen <b>`, esc(m.Name), `</b> listed yet. It may bind when picked up, or nobody has put one up for sale. Price history appears here once it's listed.`)
		}
		w("</div>\n    ", string(sectionClose()), "\n")
	} else if listed || sales != nil {
		sub := rep.Market
		if sub == "" {
			sub = "All observed markets"
		}
		w(`    <section class="section">`, "\n", `      <div class="post-hd"><span class="ico g"></span><h2>Market Report</h2><div class="sub">`, esc(sub), "</div></div>\n")
		w(`      <div class="section-bd">`, "\n", `        <div class="report it-market-report">`, "\n", `          <img class="rpt-ico" src="/wow2008/report-help.png" alt="" width="32" height="32">`, "\n          <p>\n")
		if rep.AverageUnit != nil {
			lead := "Recorded sales average"
			if rep.Count >= 3 {
				lead = "Usually sells for"
			}
			w("            ", lead, ` <strong>`, esc(coins(*rep.AverageUnit)), ` each</strong>`)
			if rep.TypicalSecs != nil {
				w(` in about <strong>`, esc(saleMarketInterval(*rep.TypicalSecs)), `</strong>`)
			}
			w(".\n")
		} else {
			w("            No completed sales recorded yet.\n")
		}
		if rep.Listed != nil {
			lead := "The latest scans show"
			if *rep.Listed >= 1000 && rep.IngredientCost != nil && rep.AverageUnit != nil && *rep.IngredientCost > *rep.AverageUnit {
				lead = "The market is crowded, with"
			}
			w("            ", lead, ` <strong>`, commas(*rep.Listed), " listed</strong>.\n")
		}
		if rep.IngredientCost != nil {
			w(`            Ingredients cost about <strong>`, esc(coins(*rep.IngredientCost)), `</strong> per elixir at median asking prices`)
			if rep.HerbValue != nil {
				w(`, and the herbs alone sell for about <strong>`, esc(coins(*rep.HerbValue)), `</strong>`)
			}
			w(".\n            ")
			avg := int64(0)
			if rep.AverageUnit != nil {
				avg = *rep.AverageUnit
			}
			if rep.HerbValue != nil && *rep.HerbValue > avg {
				w(`<strong>Sell the herbs separately if you’re crafting for profit.</strong>`)
			} else if *rep.IngredientCost > avg {
				w(`<strong>It sells below ingredient cost.</strong>`)
			}
			w("\n")
		}
		w("          </p>\n        </div>\n      </div>\n    </section>\n\n")
		if listed {
			w(`    <section class="section">`, "\n", `      <div class="post-hd"><span class="ico"></span><h2>Price &amp; Supply History</h2><label class="sub it-pick">Market <select id="itPick"><option value="">All markets</option></select></label></div>`, "\n")
			w(`      <div class="section-bd">`, "\n", `        <div class="it-charts">`, "\n", `          <div class="it-chart" id="itPrice"></div>`, "\n", `          <div class="it-chart" id="itQty"></div>`, "\n        </div>\n      </div>\n    </section>\n\n")
			w(`    <div class="ahgrid">`, "\n", `      <div class="wide" id="itNow"></div>`, "\n    </div>\n")
		}
	}
	w("\n")

	if sales != nil {
		w("    ", string(sectionOpen(map[string]any{"title": "Recent Sales", "icon": "g", "sub": "completed auctions from players' Journalator and TSM logs", "style": "margin-top:16px"})), "\n")
		w(`        <table class="ahtable it-sales">`, "\n", `          <thead><tr><th>Sold</th><th>Market</th><th class="num">Qty</th><th class="num">Price each</th><th class="num">Sold within</th></tr></thead>`, "\n          <tbody>\n")
		for _, r := range sales.Rows {
			w(`            <tr><td title="`, esc(time.Unix(r.Sold, 0).UTC().Format("2006-01-02 15:04")), ` UTC">`, esc(itemAgo(r.Sold)), `</td><td class="fac-`, esc(strings.ToLower(r.Faction)), `">`, esc(r.Label),
				`</td><td class="num">`, commas(r.Qty), `</td><td class="num">`, string(money(r.Unit)), `</td><td class="num">`, saleDurationCell(r.Secs, r.Sold, r.Posted), "</td></tr>\n")
		}
		w("          </tbody>\n        </table>\n")
		more := ""
		if sales.Count > len(sales.Rows) {
			more = " Showing the latest " + strconv.Itoa(len(sales.Rows)) + "."
		}
		w(`        <p class="tfoot">Real sales, not asking prices: each row is an auction a player's Journalator or TradeSkillMaster recorded as sold. "Sold within" is how long the listing took to sell; a "&le;" time is an upper bound, from the listing to when the seller collected the gold, because most sales are only known from the auction mail. Sellers and buyers aren't named.`, more, "</p>\n")
		w("    ", string(sectionClose()), "\n")
	}
	w("\n")

	if v := m.Vendor; v != nil {
		vv, ahp := v.Verdict, v.AH
		sub := "vendor prices players were paid and charged"
		if vv != nil {
			sub = "what each would pay you for one"
		}
		w("    ", string(sectionOpen(map[string]any{"title": "Vendor or Auction?", "icon": "g", "sub": sub, "style": "margin-top:16px"})), "\n")
		if vv != nil {
			head := "Vendor it"
			if vv.Pick == "auction" {
				head = "Auction it"
			}
			w(`        <div class="it-verdict `, vv.Pick, `"><b>`, head, "</b>\n          <span>")
			switch {
			case vv.Pick == "auction":
				w(`The auction house pays about `, string(money(vv.Gain)), ` more per item after its 5% cut.`)
			case vv.Gain == 0:
				w(`Both pay about the same; the vendor is instant and costs no deposit.`)
			default:
				w(`The vendor pays `, string(money(-vv.Gain)), ` more than the auction house would after its 5% cut, and costs no deposit.`)
			}
			w("</span></div>\n")
		}
		w(`        <div class="tiles">`, "\n")
		if v.Sell > 0 {
			em := "sell price, Battle.net item data"
			if v.SellSource != "armory" {
				em = "from " + fmtI(v.Sells) + " logged vendor sale" + map[bool]string{true: "", false: "s"}[v.Sells == 1]
			}
			w(`          <div class="stat"><span>Vendor pays</span><b>`, string(money(v.Sell)), `</b><em>`, em, "</em></div>\n")
		}
		if ahp != nil {
			em := "typical completed sale, " + fmtI(ahp.N) + " sales"
			if ahp.Basis != "sales" {
				em = "median asking price, " + fmtI(ahp.N) + " market" + map[bool]string{true: "", false: "s"}[ahp.N == 1] + " · " + esc(itemAgo(ahp.When))
			}
			w(`          <div class="stat"><span>Auction house</span><b>`, string(money(ahp.Price)), `</b><em>`, em, "</em></div>\n")
		}
		if vv != nil {
			w(`          <div class="stat"><span>You'd get</span><b>`, string(money(vv.Net)), "</b><em>after the 5% auction cut</em></div>\n")
		}
		if v.Buy > 0 {
			w(`          <div class="stat"><span>Vendors sell it for</span><b>`, string(money(v.Buy)), `</b><em>from `, fmtI(v.Buys), ` logged purchase`, map[bool]string{true: "", false: "s"}[v.Buys == 1], "</em></div>\n")
		}
		w("        </div>\n", `        <p class="tfoot">`)
		if vv != nil {
			w("Per item, before the auction deposit. ")
		}
		if ahp == nil && v.Sell > 0 {
			w("No auction price yet to compare against; this is the floor any listing should beat. ")
		}
		w("Vendor prices come from players' Journalator logs")
		if v.SellSource == "armory" {
			w(" and Battle.net item data")
		}
		w(".</p>\n    ", string(sectionClose()), "\n")
	}
	w("\n")

	rateFor := func(r lootRow) string {
		small := r.Windows < lootSmallSample
		title := ""
		if small {
			what := "loots"
			if r.Kind == "quest" {
				what = "turn-ins"
			}
			title = "Early estimate: fewer than " + strconv.Itoa(lootSmallSample) + " " + what + " logged"
		}
		pct := strconv.Itoa(int(phpRound(100*r.Rate, 0)))
		if r.Rate < 0.1 {
			pct = strings.TrimSuffix(commasFloat(100*r.Rate, 1), ".0")
		}
		return `<span class="it-rate` + map[bool]string{true: " early", false: ""}[small] + `" title="` + title + `">` +
			`<i style="width:` + strconv.Itoa(max(2, int(phpRound(100*r.Rate, 0)))) + `%"></i><b>` + pct + `%</b></span>`
	}
	loot := m.Loot
	bossLoot := map[string]lootRow{}
	if len(m.Dungeon) > 0 && loot != nil {
		jr, err := s.journal(ctx)
		if err != nil {
			return "", err
		}
		bossIDs := map[int64]string{}
		for _, src := range m.Dungeon {
			if src.HasBoss {
				if n, ok := jr.npcs[npcSlug(src.Boss)]; ok && n.boss.NpcID != nil && *n.boss.NpcID != 0 {
					bossIDs[int64(*n.boss.NpcID)] = src.Boss
				}
			}
		}
		var rest []lootRow
		for _, r := range loot.Rows {
			if b, ok := bossIDs[r.ID]; ok && r.Kind == "npc" {
				bossLoot[b] = r
			} else {
				rest = append(rest, r)
			}
		}
		if len(rest) > 0 {
			nl := &lootView{Rows: rest}
			for _, r := range rest {
				nl.Windows += r.Windows
				nl.Drops += r.Drops
			}
			loot = nl
		} else {
			loot = nil
		}
	}
	if len(m.Dungeon) > 0 {
		onlyQuest := true
		for _, d := range m.Dungeon {
			if d.Quest == "" {
				onlyQuest = false
			}
		}
		title, lists := "Dungeon Drop", "boss loot lists"
		if onlyQuest {
			title, lists = "Dungeon Quest Reward", "quest lists"
		}
		sub := "from the Dungeon Journal add-on's " + lists
		if len(bossLoot) > 0 {
			sub += ", drop rates from players' Journalator logs"
		}
		w("    ", string(sectionOpen(map[string]any{"title": title, "icon": "p", "sub": sub, "style": "margin-top:16px"})), "\n")
		w(`        <table class="ahtable it-loot">`, "\n", `          <thead><tr><th>Dropped by</th><th>Dungeon</th><th class="num">Drop rate</th><th class="num">Dropped</th><th class="num">Looted</th></tr></thead>`, "\n          <tbody>\n")
		for _, src := range m.Dungeon {
			var r *lootRow
			if src.HasBoss {
				if x, ok := bossLoot[src.Boss]; ok {
					r = &x
				}
			}
			w(`            <tr><td>`)
			switch {
			case src.HasBoss:
				w(`<a href="`, esc(npcPath(npcSlug(src.Boss))), `">`, esc(src.Boss), `</a>`)
			case src.Quest != "":
				w(`Quest reward <span class="kind">(`, esc(src.Quest), `)</span>`)
			default:
				w(`Trash`)
				if src.From != "" {
					w(` <span class="kind">(`, esc(src.From), `)</span>`)
				}
			}
			w("</td>\n", `              <td><a href="`, esc(dungeonPath(src.Slug)), `">`, esc(src.Dungeon), "</a></td>\n")
			if r != nil {
				w(`              <td class="num">`, rateFor(*r), `</td><td class="num">`, fmtI(r.Drops), `</td><td class="num">`, fmtI(r.Windows), "</td></tr>\n")
			} else {
				w(`              <td class="num"><span class="dim" title="No player has logged looting this yet">—</span></td><td class="num">—</td><td class="num">—</td></tr>`, "\n")
			}
		}
		w("          </tbody>\n        </table>\n")
		if len(bossLoot) > 0 {
			w(`        <p class="tfoot">Drop rate is how often looting that boss gave this item, out of every time a player's Journalator logged looting it. Faded rates come from fewer than `, strconv.Itoa(lootSmallSample), " loots and will settle as more players upload.</p>\n")
		}
		w("    ", string(sectionClose()), "\n")
	}
	w("\n")

	if loot != nil {
		hasLoot, hasQuest := false, false
		for _, r := range loot.Rows {
			if r.Kind == "quest" {
				hasQuest = true
			} else {
				hasLoot = true
			}
		}
		what := "loots"
		if hasLoot && hasQuest {
			what = "loots and quest rewards"
		} else if hasQuest {
			what = "quest rewards"
		}
		w("    ", string(sectionOpen(map[string]any{"title": "Where It Drops", "icon": "p", "sub": "from " + fmtI(loot.Drops) + " " + what + " in players' Journalator logs", "style": "margin-top:16px"})), "\n")
		w(`        <table class="ahtable it-loot">`, "\n", `          <thead><tr><th>Source</th><th>Type</th><th class="num">Drop rate</th><th class="num">Dropped</th><th class="num">Looted</th><th class="num">Avg qty</th></tr></thead>`, "\n          <tbody>\n")
		for _, r := range loot.Rows {
			kl := map[string]string{"npc": "Mob", "world": "Object", "quest": "Quest reward"}[r.Kind]
			if kl == "" {
				kl = r.Kind
			}
			w(`            <tr><td>`)
			if r.NpcSlug != "" {
				w(`<a href="`, esc(npcPath(r.NpcSlug)), `">`, esc(r.Name), `</a>`)
			} else {
				w(esc(r.Name))
			}
			avg := "—"
			if r.Drops > 0 {
				avg = strings.TrimSuffix(commasFloat(float64(r.Qty)/float64(r.Drops), 1), ".0")
			}
			w("</td>\n", `              <td class="kind">`, esc(kl), "</td>\n", `              <td class="num">`, rateFor(r), "</td>\n", `              <td class="num">`, fmtI(r.Drops), "</td>\n",
				`              <td class="num">`, fmtI(r.Windows), "</td>\n", `              <td class="num">`, avg, "</td></tr>\n")
		}
		w("          </tbody>\n        </table>\n")
		w(`        <p class="tfoot">Drop rate is how often looting that mob or object gave this item, out of every time a player's Journalator logged looting it. For a quest, it's how often the turn-in rewarded it; with a choice of rewards, that's how often players picked it. Faded rates come from fewer than `, strconv.Itoa(lootSmallSample), " loots and will settle as more players upload. Mobs that left nothing to loot aren't logged, so rates run slightly high.</p>\n")
		w("    ", string(sectionClose()), "\n")
	}
	w("\n")
	src := `Auction data from in-game scans · asking prices on listed auctions, not completed sales · "lowest" is the cheapest listing, "median" the middle unit price`
	if sales != nil {
		src += ` · Recent Sales are completed auctions from players' add-on logs`
	}
	if m.LocalOnly || m.ArmoryOnly {
		src = "Item details from a Battle.net Armory equipment snapshot"
	}
	w(`    <div class="source">`, esc(src), "</div>\n  </main>\n")
	return o.String(), nil
}

const lootSmallSample = 10

// contributeNotice is Wow2008.php contribute_notice().
func contributeNotice() template.HTML {
	return noticeHTML("This data may be incomplete", template.HTML("This page is built from what players have uploaded so far, so parts of it may be missing or out of date. "+
		discordLink("Join our Discord")+" to learn how you can contribute and make it more accurate!"))
}
