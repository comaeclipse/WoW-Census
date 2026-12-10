package web

import (
	"context"
	"math"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"wowcensus.io/go-site/internal/store"
)

// Wow2008.php auction_page(): auctionhouse_page_model() (Market.php market_view_summaries) plus
// Professions.php auction_movers() and edition_recent_sales_table().

type mvSummary struct {
	updatedAt               string
	aggregate               bool
	itemCount               int
	totalValue, totalQty    int64
	byQty, byPrice, byValue []*mergedItem
	cats                    [][2]any
	breakouts               []breakout
	joke                    []*mergedItem
	jokeThreshold           float64
	hasJoke                 bool
}

type breakout struct {
	it  *mergedItem
	pct int
}

const jokeFloor = 500 * 10000

func jokePriceThreshold(items []*mergedItem) float64 {
	var prices []int64
	for _, it := range items {
		if it.Q > 0 && it.Asp > 0 {
			prices = append(prices, it.Asp)
		}
	}
	if len(prices) == 0 {
		return math.Inf(1)
	}
	sort.Slice(prices, func(i, j int) bool { return prices[i] < prices[j] })
	p99 := prices[int(math.Floor(0.99*float64(len(prices)-1)))]
	return math.Max(50*float64(p99), jokeFloor)
}

func sortDescBy(items []*mergedItem, f func(*mergedItem) int64) []*mergedItem {
	out := append([]*mergedItem(nil), items...)
	sort.SliceStable(out, func(i, j int) bool { return f(out[i]) > f(out[j]) })
	return out
}

func firstN[T any](s []T, n int) []T {
	if len(s) > n {
		return s[:n]
	}
	return s
}

func marketViewSummary(snap *marketSnapshot, threshold float64, aggregate bool) mvSummary {
	var all []*mergedItem
	sum := mvSummary{aggregate: aggregate}
	if snap != nil {
		all, sum.updatedAt = snap.items, snap.updatedAt
	}
	asp := func(it *mergedItem) int64 { return it.Asp }
	var joke, items []*mergedItem
	if !aggregate {
		for _, it := range all {
			if float64(it.Asp) > threshold {
				joke = append(joke, it)
			}
		}
		joke = sortDescBy(joke, asp)
	}
	items = all
	if len(joke) > 0 {
		items = nil
		for _, it := range all {
			if float64(it.Asp) <= threshold {
				items = append(items, it)
			}
		}
	}
	cats := &ocount{}
	for _, it := range items {
		sum.totalValue += it.Mv
		sum.totalQty += it.Q
		k := it.Cat
		if k == "" {
			k = "Uncategorized"
		}
		if aggregate {
			cats.add(k, it.Q)
		} else {
			cats.add(k, it.Mv)
		}
	}
	var bo []breakout
	for _, it := range items {
		if it.Q >= 500 && it.Pq >= 100 && it.hasPrevious {
			p := jsRound(float64(it.Q-it.Pq) / float64(it.Pq) * 100)
			if p > 0 {
				bo = append(bo, breakout{it, p})
			}
		}
	}
	sort.SliceStable(bo, func(i, j int) bool {
		if bo[i].pct != bo[j].pct {
			return bo[i].pct > bo[j].pct
		}
		return bo[i].it.Q > bo[j].it.Q
	})
	sum.itemCount = len(items)
	sum.byQty = firstN(sortDescBy(items, func(it *mergedItem) int64 { return it.Q }), 15)
	var listed []*mergedItem
	for _, it := range items {
		if it.Q > 0 {
			listed = append(listed, it)
		}
	}
	sum.byPrice = firstN(sortDescBy(listed, asp), 15)
	sum.byValue = firstN(sortDescBy(items, func(it *mergedItem) int64 { return it.Mv }), 15)
	// sorted_entries(): values descending, ties by key.
	keys := append([]string(nil), cats.keys...)
	sort.SliceStable(keys, func(i, j int) bool {
		if cats.m[keys[i]] != cats.m[keys[j]] {
			return cats.m[keys[i]] > cats.m[keys[j]]
		}
		return keys[i] < keys[j]
	})
	for _, k := range firstN(keys, 14) {
		sum.cats = append(sum.cats, [2]any{k, cats.m[k]})
	}
	sum.breakouts = firstN(bo, 2)
	sum.joke = firstN(joke, 10)
	if len(joke) > 0 {
		sum.hasJoke, sum.jokeThreshold = true, threshold
	}
	return sum
}

var reItemPlaceholder = regexp.MustCompile(`^item:(\d+)$`)

func itemLabelOf(name string) string {
	if m := reItemPlaceholder.FindStringSubmatch(name); m != nil {
		return "Item " + m[1]
	}
	return name
}

// moneyPlain is Market.php money(): "1,234g 5s", "5s 3c", "7c".
func moneyPlain(cop int64) string {
	g, s, c := cop/10000, cop%10000/100, cop%100
	if g > 0 {
		return commas(g) + "g " + strconv.FormatInt(s, 10) + "s"
	}
	if s > 0 {
		return strconv.FormatInt(s, 10) + "s " + strconv.FormatInt(c, 10) + "c"
	}
	return strconv.FormatInt(c, 10) + "c"
}

func (s *Server) auctionMarketKey(source, region, realm string) string {
	region = strings.ToLower(strings.TrimSpace(region))
	realm = strings.TrimSpace(realm)
	if realm == "" {
		return ""
	}
	if source == professionSource {
		return auctionMarketKeyForever(region, realm)
	}
	if region == "" {
		return ""
	}
	if source == "retail" {
		return retailAuctionGroupLabel(region + ":retail:" + realm)
	}
	return region + ":" + strings.ToLower(realm)
}

var reMarketRealmKey = regexp.MustCompile(`(?i)^([a-z]{2}):[^:]*:(.*)$`)
var reMarketRetailKey = regexp.MustCompile(`(?i)^[a-z]{2}:[^:]*:`)

func (s *Server) auctionViewMarketKey(source, key string) any {
	if key == "all" {
		return "all"
	}
	if source == "retail" {
		if reMarketRetailKey.MatchString(key) {
			return retailAuctionGroupLabel(key)
		}
		return key
	}
	m := reMarketRealmKey.FindStringSubmatch(key)
	if m == nil {
		return nil
	}
	if k := s.auctionMarketKey(source, m[1], reFactionTail.ReplaceAllString(m[2], "")); k != "" {
		return k
	}
	return nil
}

type moverItem struct {
	id                   int64
	name                 string
	secs                 []int64
	sold, expired, timed int64
	med                  *int64
}

func (s *Server) auctionMovers(ctx context.Context, source string) (jobj, error) {
	sales, err := s.store.MoverSales(ctx, source)
	if err != nil {
		return nil, err
	}
	expired, err := s.store.MoverExpired(ctx, source)
	if err != nil {
		return nil, err
	}
	type bucket struct {
		order          []int64
		items          map[int64]*moverItem
		sales, expired int64
	}
	var keys []string
	buckets := map[string]*bucket{}
	scopes := func(r store.MoverRow) []string {
		market := s.auctionMarketKey(source, r.Region, r.Realm)
		fac := ""
		if r.Faction == "Alliance" || r.Faction == "Horde" {
			fac = r.Faction
		}
		out := []string{"all|all"}
		if fac != "" {
			out = append(out, "all|"+fac)
		}
		if market != "" {
			out = append(out, market+"|all")
			if fac != "" {
				out = append(out, market+"|"+fac)
			}
		}
		return out
	}
	item := func(k string, r store.MoverRow) (*bucket, *moverItem) {
		b := buckets[k]
		if b == nil {
			b = &bucket{items: map[int64]*moverItem{}}
			buckets[k] = b
			keys = append(keys, k)
		}
		it := b.items[r.ItemID]
		if it == nil {
			it = &moverItem{id: r.ItemID}
			b.items[r.ItemID] = it
			b.order = append(b.order, r.ItemID)
		}
		if it.name == "" {
			it.name = strings.TrimSpace(r.ItemName)
		}
		return b, it
	}
	for _, r := range sales {
		for _, k := range scopes(r) {
			b, it := item(k, r)
			it.sold++
			if r.Secs != nil {
				it.secs = append(it.secs, *r.Secs)
			}
			b.sales++
		}
	}
	for _, r := range expired {
		for _, k := range scopes(r) {
			b, it := item(k, r)
			it.expired++
			b.expired++
		}
	}
	icons := func(id int64) any {
		if v := s.itemIcon(source, id); v != "" {
			return v
		}
		return nil
	}
	out := jobj{}
	for _, k := range keys {
		b := buckets[k]
		var rows []*moverItem
		for _, id := range b.order {
			it := b.items[id]
			if it.name == "" {
				it.name = "Item " + strconv.FormatInt(id, 10)
			}
			it.timed = int64(len(it.secs))
			if len(it.secs) > 0 {
				v := append([]int64(nil), it.secs...)
				sort.Slice(v, func(i, j int) bool { return v[i] < v[j] })
				n := len(v)
				var m float64
				if n%2 == 1 {
					m = float64(v[n/2])
				} else {
					m = float64(v[n/2-1]+v[n/2]) / 2
				}
				med := int64(phpRound(m, 0))
				it.med = &med
			}
			rows = append(rows, it)
		}
		medOr := func(it *moverItem) int64 {
			if it.med == nil {
				return 0
			}
			return *it.med
		}
		var timed, slow []*moverItem
		for _, r := range rows {
			if r.timed > 0 && r.expired < r.sold {
				timed = append(timed, r)
			}
			if r.expired > 0 || (r.timed > 0 && medOr(r) >= 86400) {
				slow = append(slow, r)
			}
		}
		b2i := func(b bool) int {
			if b {
				return 1
			}
			return 0
		}
		sort.SliceStable(timed, func(i, j int) bool {
			a, c := timed[i], timed[j]
			if x, y := b2i(a.timed >= 2), b2i(c.timed >= 2); x != y {
				return x > y
			}
			if medOr(a) != medOr(c) {
				return medOr(a) < medOr(c)
			}
			return a.timed > c.timed
		})
		sort.SliceStable(slow, func(i, j int) bool {
			a, c := slow[i], slow[j]
			if a.expired != c.expired {
				return a.expired > c.expired
			}
			if medOr(a) != medOr(c) {
				return medOr(a) > medOr(c)
			}
			return a.sold < c.sold
		})
		row := func(it *moverItem) []any {
			var med any
			if it.med != nil {
				med = *it.med
			}
			return []any{it.id, it.name, icons(it.id), med, it.timed, it.sold, it.expired}
		}
		list := func(xs []*moverItem) []any {
			out := []any{}
			for _, x := range firstN(xs, 10) {
				out = append(out, row(x))
			}
			return out
		}
		out = append(out, jkv{k, jobj{{"fast", list(timed)}, {"slow", list(slow)}, {"sales", b.sales}, {"expired", b.expired}}})
	}
	return out, nil
}

// itemIcon is auction_page()'s icon lookup: the edition branch's cache, Forever falling back to Classic's.
func (s *Server) itemIcon(source string, id int64) string {
	branch := branchFile(source)
	if branch == "forever" {
		return iconLookup(int(id), branch, "classic")
	}
	return iconLookup(int(id), branch)
}

func (s *Server) recentSalesTable(ctx context.Context, ed *store.Edition) (string, error) {
	sales, err := s.store.RecentEditionSales(ctx, ed.Key)
	if err != nil || len(sales) == 0 {
		return "", err
	}
	var b strings.Builder
	for _, x := range sales {
		market, _ := auctionSaleMarket(ed.Key, store.AddonSale{Region: x.Region, Realm: x.Realm, Faction: x.Faction})
		var id int64
		if x.ItemID != nil {
			id = *x.ItemID
		}
		name := strings.TrimSpace(x.ItemName)
		if name == "" {
			if id != 0 {
				name = "Item " + strconv.FormatInt(id, 10)
			} else {
				name = "Unknown item"
			}
		}
		cell := esc(name)
		if id != 0 {
			cell = `<a href="` + esc("/"+ed.Dir+"/item/"+strconv.FormatInt(id, 10)) + `">` + esc(name) + `</a>`
		}
		b.WriteString("<tr><td>" + cell + "</td><td>" + time.Unix(x.SoldAt, 0).UTC().Format("2006-01-02 15:04") + "</td><td>" + esc(market) +
			`</td><td class="num r">` + commas(x.Quantity) + `</td><td class="num r">` + esc(moneyPlain(x.UnitPrice)) +
			`</td><td class="num r">` + saleDurationCell(x.SecondsToSell, x.SoldAt, x.PostedAt) + "</td></tr>")
	}
	return `<div style="overflow-x:auto"><table class="ahtable mkttable"><thead><tr><th>Item</th><th>Sold (UTC)</th><th>Market</th>` +
		`<th class="num r">Qty</th><th class="num r">Price each</th><th class="num r">Sold after</th></tr></thead><tbody>` +
		b.String() + `</tbody></table></div>`, nil
}

type ahModel struct {
	Data, Realms, Factions, RecentSales, ItemBase string
}

// marketSnaps is auctionhouse_page_model()'s views: each view's snapshot and the joke-price threshold.
func (s *Server) marketSnaps(ctx context.Context, ed *store.Edition) (*marketModel, []*marketSnapshot, float64, error) {
	var m *marketModel
	var err error
	retail := ed.Key == "retail"
	if retail {
		m, err = s.retailMarket(ctx)
	} else {
		m, err = s.editionMarket(ctx, ed.Key)
	}
	if err != nil {
		return nil, nil, 0, err
	}
	snaps := make([]*marketSnapshot, len(m.views))
	if err := parallelEach(len(m.views), 8, func(i int) error {
		v := m.views[i]
		if v.snapshot != nil {
			snaps[i] = v.snapshot
			return nil
		}
		if v.load != nil {
			var err error
			snaps[i], err = v.load()
			return err
		}
		return nil
	}); err != nil {
		return nil, nil, 0, err
	}
	if retail {
		// The "all" view is the newest connected realm, region-wide commodities aside.
		var latest *marketSnapshot
		for i, v := range m.views {
			if v.realm == "all" || strings.HasSuffix(v.realm, "Region-wide commodities") {
				continue
			}
			if latest == nil || snaps[i].updatedAt > latest.updatedAt {
				latest = snaps[i]
			}
		}
		for i, v := range m.views {
			if v.realm == "all" {
				snaps[i] = latest
			}
		}
	}
	var widest []*mergedItem
	for _, sn := range snaps {
		if sn != nil && len(sn.items) > len(widest) {
			widest = sn.items
		}
	}
	threshold := math.Inf(1)
	if !retail {
		threshold = jokePriceThreshold(widest)
	}
	return m, snaps, threshold, nil
}

func (s *Server) auctionHouseModel(ctx context.Context, ed *store.Edition) (ahModel, error) {
	retail := ed.Key == "retail"
	m, snaps, threshold, err := s.marketSnaps(ctx, ed)
	if err != nil {
		return ahModel{}, err
	}
	var realmKeys []string
	for _, r := range m.realms {
		if r.Key != "all" {
			realmKeys = append(realmKeys, r.Key)
		}
	}
	labels := m.namer.labels(realmKeys)
	reRegionTail := regexp.MustCompile(`^(.*)\s+\((EU|US|KR|TW|CN)\)$`)
	item := func(it *mergedItem) jobj {
		var change any
		if it.hasPrevious {
			if it.Pq == 0 {
				if it.Q > 0 {
					change = "NEW"
				} else {
					change = 0
				}
			} else {
				change = jsRound(float64(it.Q-it.Pq) / float64(it.Pq) * 100)
			}
		}
		var icon any
		if v := s.itemIcon(ed.Key, it.ID); v != "" {
			icon = v
		}
		return jobj{{"name", itemLabelOf(it.Name)}, {"id", it.ID}, {"icon", icon}, {"qty", it.Q}, {"unit", it.Asp},
			{"value", int64(math.Floor(float64(it.Mv) / 10000))}, {"change", change}}
	}
	items := func(xs []*mergedItem) []any {
		out := []any{}
		for _, x := range xs {
			out = append(out, item(x))
		}
		return out
	}
	views := []any{}
	for i, v := range m.views {
		sum := marketViewSummary(snaps[i], threshold, retail)
		if sum.itemCount == 0 {
			views = append(views, jobj{{"realm", v.realm}, {"faction", v.faction}, {"empty", true}})
			continue
		}
		scanned := "—"
		if sum.updatedAt != "" {
			scanned = string(firstN([]byte(sum.updatedAt), 10))
		}
		bos := []any{}
		for _, b := range sum.breakouts {
			bos = append(bos, []any{itemLabelOf(b.it.Name), b.pct})
		}
		markets := []any{}
		for _, c := range sum.cats {
			n := c[1].(int64)
			if !retail {
				n = int64(math.Floor(float64(n) / 10000))
			}
			markets = append(markets, []any{strings.ToUpper(c[0].(string)), n})
		}
		var exclude any
		if sum.hasJoke {
			exclude = int64(math.Floor(sum.jokeThreshold / 10000))
		}
		views = append(views, jobj{{"realm", v.realm}, {"faction", v.faction}, {"scanned", scanned}, {"units", sum.totalQty},
			{"items", sum.itemCount}, {"value", int64(math.Floor(float64(sum.totalValue) / 10000))}, {"aggregate", sum.aggregate},
			{"breakouts", bos}, {"listed", items(sum.byQty)}, {"expensive", items(sum.byPrice)}, {"deepest", items(sum.byValue)},
			{"markets", markets}, {"excluded", items(sum.joke)}, {"excludeAbove", exclude}})
	}
	realms := []any{}
	for _, r := range m.realms {
		label := r.Label
		if r.Key != "all" {
			if l, ok := labels[r.Key]; ok {
				label = reRegionTail.ReplaceAllString(l, "$1 ($2)")
			}
		}
		realms = append(realms, []any{r.Key, label})
	}
	factions := []any{}
	for _, f := range m.facs {
		label := f.Label
		if f.Key == "all" {
			label = "Both"
			if f.Label == "Cross-faction" {
				label = "Cross-faction"
			}
		}
		factions = append(factions, []any{f.Key, label})
	}
	scopes, err := s.auctionMovers(ctx, ed.Key)
	if err != nil {
		return ahModel{}, err
	}
	market := jobj{}
	for _, r := range m.realms {
		market = append(market, jkv{r.Key, s.auctionViewMarketKey(ed.Key, r.Key)})
	}
	data := jobj{{"generated", utcStamp(time.Now())}, {"views", views}, {"movers", jobj{{"scopes", scopes}, {"market", market}}}}
	sales, err := s.recentSalesTable(ctx, ed)
	if err != nil {
		return ahModel{}, err
	}
	base := ""
	if ed.Key == professionSource {
		base = "/forever/item/"
	} else if armorySources[ed.Key] {
		base = "/" + ed.Dir + "/item/"
	}
	return ahModel{Data: jsData(data), Realms: jsData(realms), Factions: jsData(factions), RecentSales: sales, ItemBase: base}, nil
}
