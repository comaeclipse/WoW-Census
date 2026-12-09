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

// ---------------------------------------------------------------- auction house

// ahItem is one row of the Auction House script's item tables.
type ahItem struct {
	Name   string `json:"name"`
	ID     int64  `json:"id"`
	Icon   any    `json:"icon"`
	Qty    int64  `json:"qty"`
	Unit   int64  `json:"unit"`
	Value  int64  `json:"value"`
	Change any    `json:"change"`
}

type ahView struct {
	Realm        string   `json:"realm"`
	Faction      string   `json:"faction"`
	Empty        bool     `json:"empty,omitempty"`
	Scanned      string   `json:"scanned,omitempty"`
	Units        int64    `json:"units,omitempty"`
	Items        int      `json:"items,omitempty"`
	Value        int64    `json:"value,omitempty"`
	Aggregate    bool     `json:"aggregate"`
	Breakouts    [][2]any `json:"breakouts,omitempty"`
	Listed       []ahItem `json:"listed,omitempty"`
	Expensive    []ahItem `json:"expensive,omitempty"`
	Deepest      []ahItem `json:"deepest,omitempty"`
	Markets      [][2]any `json:"markets,omitempty"`
	Excluded     []ahItem `json:"excluded,omitempty"`
	ExcludeAbove *int64   `json:"excludeAbove,omitempty"`
}

// houseParts splits realm:us:forever:CAMWOW US1 Realm 2 PvP-Alliance into its realm key and faction.
func houseParts(h string) (realm, faction string) {
	for _, f := range []string{"Alliance", "Horde"} {
		if strings.HasSuffix(h, "-"+f) {
			return strings.TrimSuffix(h, "-"+f), f
		}
	}
	return h, "all"
}

func houseRealmLabel(realm string) string {
	parts := strings.Split(realm, ":")
	return parts[len(parts)-1]
}

// change is the listed-supply change since the previous scan: nil (no earlier scan), "NEW" or a percentage.
func change(it store.HouseItem) any {
	if it.PrevQty == nil {
		return nil
	}
	if *it.PrevQty == 0 {
		if it.Quantity > 0 {
			return "NEW"
		}
		return 0
	}
	return int(math.Round(float64(it.Quantity-*it.PrevQty) / float64(*it.PrevQty) * 100))
}

// buildView summarizes the items of one or more houses the way production's Auction House page does.
func buildView(realm, faction string, houses [][]store.HouseItem) ahView {
	v := ahView{Realm: realm, Faction: faction}
	merged := map[int64]*store.HouseItem{}
	var newest time.Time
	for _, items := range houses {
		for _, it := range items {
			if m := merged[it.ItemID]; m == nil {
				c := it
				if c.PrevQty != nil {
					pq := *c.PrevQty
					c.PrevQty = &pq
				}
				merged[it.ItemID] = &c
			} else {
				m.Quantity += it.Quantity
				m.Listed += it.Listed
				if m.PrevQty != nil && it.PrevQty != nil {
					*m.PrevQty += *it.PrevQty
				} else {
					m.PrevQty = nil
				}
				if m.Quantity > 0 {
					m.UnitPrice = m.Listed / m.Quantity
				}
			}
			if it.UpdatedAt != nil && it.UpdatedAt.After(newest) {
				newest = *it.UpdatedAt
			}
		}
	}
	if len(merged) == 0 {
		v.Empty = true
		return v
	}
	all := make([]store.HouseItem, 0, len(merged))
	prices := make([]int64, 0, len(merged))
	for _, it := range merged {
		all = append(all, *it)
		prices = append(prices, it.UnitPrice)
	}
	// Joke listings: unit prices far above the rest of the market stay out of the totals.
	sort.Slice(prices, func(i, j int) bool { return prices[i] < prices[j] })
	threshold := max(prices[len(prices)*995/1000]*20, 1000*10000)
	var kept, joke []store.HouseItem
	for _, it := range all {
		if it.UnitPrice > threshold {
			joke = append(joke, it)
		} else {
			kept = append(kept, it)
		}
	}
	top := func(less func(a, b store.HouseItem) bool, from []store.HouseItem) []ahItem {
		l := append([]store.HouseItem(nil), from...)
		sort.Slice(l, func(i, j int) bool { return less(l[i], l[j]) || !less(l[j], l[i]) && l[i].ItemID < l[j].ItemID })
		out := []ahItem{}
		for i := 0; i < len(l) && i < 15; i++ {
			it := l[i]
			out = append(out, ahItem{Name: it.Name, ID: it.ItemID, Qty: it.Quantity, Unit: it.UnitPrice, Value: it.Listed / 10000, Change: change(it)})
		}
		return out
	}
	cats := map[string]int64{}
	var value int64
	for _, it := range kept {
		v.Units += it.Quantity
		value += it.Listed
		cats[strings.ToUpper(it.Category)] += it.Listed
	}
	v.Items, v.Value, v.Scanned = len(kept), value/10000, newest.UTC().Format("2006-01-02")
	v.Listed = top(func(a, b store.HouseItem) bool { return a.Quantity > b.Quantity }, kept)
	v.Expensive = top(func(a, b store.HouseItem) bool { return a.UnitPrice > b.UnitPrice }, kept)
	v.Deepest = top(func(a, b store.HouseItem) bool { return a.Listed > b.Listed }, kept)
	if len(joke) > 0 {
		g := threshold / 10000
		v.Excluded, v.ExcludeAbove = top(func(a, b store.HouseItem) bool { return a.UnitPrice > b.UnitPrice }, joke), &g
	}
	for _, c := range sortedPairs(cats) {
		v.Markets = append(v.Markets, [2]any{c.Name, c.N / 10000})
	}
	// Biggest supply jumps since the previous scan.
	type jump struct {
		name string
		pct  int
	}
	var jumps []jump
	for _, it := range kept {
		if it.PrevQty != nil && *it.PrevQty >= 20 && it.Quantity > *it.PrevQty*2 {
			jumps = append(jumps, jump{it.Name, int(math.Round(float64(it.Quantity-*it.PrevQty) / float64(*it.PrevQty) * 100))})
		}
	}
	sort.Slice(jumps, func(i, j int) bool { return jumps[i].pct > jumps[j].pct })
	v.Breakouts = [][2]any{}
	for i := 0; i < len(jumps) && i < 2; i++ {
		v.Breakouts = append(v.Breakouts, [2]any{jumps[i].name, jumps[i].pct})
	}
	return v
}

// moverScopes ranks items by how fast they sell, from players' sale logs. Rows are [id, name, icon,
// median seconds, timed sales, sales, expired]; the demo has no expiry logs.
func moverScopes(sales []store.Sale) map[string]any {
	type agg struct {
		id   int
		name string
		secs []int
		sold int
	}
	byScope := map[string]map[int]*agg{}
	for _, x := range sales {
		for _, scope := range []string{"all|all", "all|" + x.Faction} {
			m := byScope[scope]
			if m == nil {
				m = map[int]*agg{}
				byScope[scope] = m
			}
			a := m[x.ItemID]
			if a == nil {
				a = &agg{id: x.ItemID, name: x.ItemName}
				m[x.ItemID] = a
			}
			a.sold++
			if x.SecondsToSell != nil {
				a.secs = append(a.secs, *x.SecondsToSell)
			}
		}
	}
	scopes := map[string]any{}
	for scope, m := range byScope {
		rows := [][]any{}
		var nSales int
		for _, a := range m {
			nSales += a.sold
			if len(a.secs) < 3 {
				continue
			}
			sort.Ints(a.secs)
			rows = append(rows, []any{a.id, a.name, nil, a.secs[len(a.secs)/2], len(a.secs), a.sold, 0})
		}
		sort.Slice(rows, func(i, j int) bool { return rows[i][3].(int) < rows[j][3].(int) })
		slow := [][]any{}
		for i := len(rows) - 1; i >= 0 && len(slow) < 10; i-- {
			slow = append(slow, rows[i])
		}
		scopes[scope] = map[string]any{"fast": rows[:min(10, len(rows))], "slow": slow, "sales": nSales, "expired": 0}
	}
	return scopes
}

// saleRow is one line of the Recent Sales tables.
type saleRow struct {
	Name, Href, Sold, Market, Stamp, Ago, FacClass, Each string
	Qty                                                  int64
	EachHTML, After                                      template.HTML
}

func saleMarket(x store.Sale) string {
	region := strings.ToUpper(x.Region)
	where := x.Realm
	if t := realmTypeRe.FindString(x.Realm); x.Edition == "forever" && t != "" {
		where = region + " " + t
	} else if where == "" {
		where = region
	}
	if x.Faction != "" {
		return where + " · " + x.Faction
	}
	return where
}

func saleRows(ed *store.Edition, sales []store.Sale) []saleRow {
	var out []saleRow
	for _, x := range sales {
		row := saleRow{Name: x.ItemName, Sold: x.SoldAt.UTC().Format("2006-01-02 15:04"), Market: saleMarket(x), Qty: int64(x.Quantity),
			Each: coins(x.UnitPrice), EachHTML: money(x.UnitPrice), Stamp: x.SoldAt.UTC().Format("2006-01-02 15:04"),
			Ago: dur(time.Since(x.SoldAt).Seconds()) + " ago", FacClass: strings.ToLower(x.Faction)}
		if row.Name == "" {
			row.Name = fmt.Sprintf("Item %d", x.ItemID)
		}
		if x.ItemID > 0 {
			row.Href = fmt.Sprintf("/item/%d/", x.ItemID)
			if ed != nil {
				row.Href = fmt.Sprintf("/%s/item/%d", ed.Dir, x.ItemID)
			}
		}
		if w := soldWithin(x); w != "—" {
			row.After = template.HTML(esc(w))
		} else {
			row.After = `<span class="dim" title="This listing wasn&#39;t in the seller&#39;s log">—</span>`
		}
		out = append(out, row)
	}
	return out
}

// coins is the plain-text price: 4s 97c, 12g 3s.
func coins(cu int64) string {
	g, s, c := cu/10000, cu/100%100, cu%100
	switch {
	case g > 0:
		return fmt.Sprintf("%sg %ds", commas(g), s)
	case s > 0:
		return fmt.Sprintf("%ds %dc", s, c)
	}
	return fmt.Sprintf("%dc", c)
}

// money is the coin-icon price (item.php $money).
func money(cu int64) template.HTML {
	g, s, c := cu/10000, cu/100%100, cu%100
	out := ""
	if g > 0 {
		out += `<span>` + commas(g) + `<i class="g"></i></span>`
	}
	if s > 0 || (g > 0 && c > 0) {
		out += fmt.Sprintf(`<span>%d<i class="s"></i></span>`, s)
	}
	if c > 0 && g == 0 {
		out += fmt.Sprintf(`<span>%d<i class="c"></i></span>`, c)
	}
	if out == "" {
		out = `<span>0<i class="c"></i></span>`
	}
	return template.HTML(`<span class="money">` + out + `</span>`)
}

type ahPage struct {
	Subtitle               string
	Sales                  []saleRow
	Data, Realms, Factions string
}

func (s *Server) auctionHouse(w http.ResponseWriter, r *http.Request) {
	ed, err := s.edition(r)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	p, err := cached(s, w, r, "skin:ah:"+ed.Key, func(ctx context.Context) (ahPage, error) {
		houses, err := s.store.Houses(ctx)
		if err != nil {
			return ahPage{}, err
		}
		byRealm := map[string]map[string][]store.HouseItem{}
		factionSet := map[string]bool{}
		for _, h := range houses {
			if houseEdition(h) != ed.Key {
				continue
			}
			items, err := s.store.HouseItems(ctx, h)
			if err != nil {
				return ahPage{}, err
			}
			realm, fac := houseParts(h)
			if byRealm[realm] == nil {
				byRealm[realm] = map[string][]store.HouseItem{}
			}
			byRealm[realm][fac] = items
			factionSet[fac] = true
		}
		realmKeys := make([]string, 0, len(byRealm))
		for k := range byRealm {
			realmKeys = append(realmKeys, k)
		}
		sort.Strings(realmKeys)
		realms := [][2]string{{"all", "All realms"}}
		for _, k := range realmKeys {
			realms = append(realms, [2]string{k, houseRealmLabel(k)})
		}
		factions := [][2]string{{"all", "Both"}, {"Alliance", "Alliance"}, {"Horde", "Horde"}}
		if !factionSet["Alliance"] && !factionSet["Horde"] {
			factions = [][2]string{{"all", "Cross-faction"}}
		}
		var views []ahView
		for _, rk := range realms {
			for _, fk := range factions {
				var sets [][]store.HouseItem
				for _, k := range realmKeys {
					if rk[0] != "all" && rk[0] != k {
						continue
					}
					for fac, items := range byRealm[k] {
						if fk[0] == "all" || fk[0] == fac {
							sets = append(sets, items)
						}
					}
				}
				views = append(views, buildView(rk[0], fk[0], sets))
			}
		}
		sales, err := s.store.RecentSales(ctx, ed.Key, 0, 100000)
		if err != nil {
			return ahPage{}, err
		}
		market := map[string]string{}
		for _, rk := range realms {
			market[rk[0]] = "all"
		}
		ah := map[string]any{"generated": utcStamp(time.Now()), "views": views, "movers": map[string]any{"scopes": moverScopes(sales), "market": market}}
		return ahPage{Subtitle: editionSubtitle(&ed), Sales: saleRows(&ed, sales[:min(50, len(sales))]), Data: jsData(ah),
			Realms: jsData(realms), Factions: jsData(factions)}, nil
	})
	if err != nil {
		s.fail(w, r, err)
		return
	}
	base := "/" + ed.Dir + "/item/"
	s.render(w, r, view{tmpl: "auctionhouse", title: ed.Label + " Auction House – WoWCensus", pageKey: "auction-house", ed: &ed, body: p,
		script: "auction-house", vars: map[string]string{"data": p.Data, "realms": p.Realms, "factions": p.Factions,
			"itemBase": jsData(base), "itemBaseRaw": esc(base)}})
}

// ---------------------------------------------------------------- items

type itemPage struct {
	ID                       int64
	Name, Category, Subtitle string
	AHURL                    string
	Listed                   bool
	Report                   template.HTML
	Sales                    []saleRow
	Data                     string
}

func (s *Server) item(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		s.fail(w, r, store.ErrNotFound)
		return
	}
	var ed *store.Edition
	if e, err := s.edition(r); err == nil {
		ed = &e
	}
	key, edKey := fmt.Sprintf("skin:item:%d", id), ""
	if ed != nil {
		key, edKey = key+":"+ed.Key, ed.Key
	}
	p, err := cached(s, w, r, key, func(ctx context.Context) (itemPage, error) {
		p := itemPage{ID: id, Category: "Item", Subtitle: "WOWCENSUS", AHURL: "/items/"}
		if ed != nil {
			p.Subtitle, p.AHURL = editionSubtitle(ed), edURL(ed, "auction-house")
		}
		prices, err := s.store.Item(ctx, id)
		if err != nil {
			return p, err
		}
		sales, err := s.store.RecentSales(ctx, edKey, id, 50)
		if err != nil {
			return p, err
		}
		markets := map[string][2]string{}
		points := [][]any{}
		lastScan := map[string]int64{}
		var listedNow int64
		for _, x := range prices {
			if ed != nil && houseEdition(x.House) != ed.Key {
				continue
			}
			p.Name = x.Name
			if x.Category != "" {
				p.Category = strings.ToUpper(x.Category[:1]) + x.Category[1:]
			}
			realm, fac := houseParts(x.House)
			if fac == "all" {
				fac = "Neutral"
			}
			k := strings.TrimPrefix(realm, "realm:") + "|" + fac
			markets[k] = [2]string{houseLabel(x.House), fac}
			for _, h := range x.History {
				points = append(points, []any{k, h.Day.Unix(), h.Quantity, h.UnitPrice, h.UnitPrice})
			}
			if x.UpdatedAt != nil {
				lastScan[k] = x.UpdatedAt.Unix()
			}
			listedNow += x.Quantity
		}
		for _, x := range sales {
			if p.Name == "" {
				p.Name = x.ItemName
			}
		}
		if p.Name == "" {
			return p, store.ErrNotFound
		}
		p.Listed = len(points) > 0
		p.Sales = saleRows(ed, sales)
		// Market report: what it sells for, how fast, and how much is listed now.
		var report strings.Builder
		if len(sales) > 0 {
			var sum, qty int64
			var timed []int
			for _, x := range sales {
				sum += x.UnitPrice * int64(x.Quantity)
				qty += int64(x.Quantity)
				if x.SecondsToSell != nil {
					timed = append(timed, *x.SecondsToSell)
				}
			}
			if len(sales) >= 3 {
				report.WriteString("Usually sells for ")
			} else {
				report.WriteString("Recorded sales average ")
			}
			report.WriteString("<strong>" + esc(coins(sum/max(qty, 1))) + " each</strong>")
			if len(timed) >= 3 {
				sort.Ints(timed)
				report.WriteString(" in about <strong>" + esc(dur(float64(timed[len(timed)/2]))) + "</strong>")
			}
			report.WriteString(".\n")
		} else {
			report.WriteString("No completed sales recorded yet.\n")
		}
		if p.Listed {
			report.WriteString("            The latest scans show <strong>" + commas(listedNow) + " listed</strong>.")
		}
		p.Report = template.HTML(report.String())
		p.Data = jsData(map[string]any{"markets": markets, "points": points, "lastScan": lastScan})
		return p, nil
	})
	if err != nil {
		s.fail(w, r, err)
		return
	}
	v := view{tmpl: "item", title: p.Name + " – Auction Prices – WoWCensus", pageKey: "auction-house", ed: ed, body: p}
	if p.Listed {
		v.script, v.vars = "item", map[string]string{"data": p.Data, "itemName": jsData(p.Name),
			"marketScope": jsData("latest scans per region, ruleset and faction")}
	}
	s.render(w, r, v)
}

func (s *Server) itemSearch(w http.ResponseWriter, r *http.Request) {
	q := strings.TrimSpace(r.URL.Query().Get("q"))
	p := searchPage{Title: "Item Search", Subtitle: "AUCTION HOUSE · ITEM SEARCH", Sub: "Name contains…", Q: q, Placeholder: "Find an item…",
		Cols: [][2]any{{"Item", false}, {"Auction houses", true}, {"Unit price", true}}}
	if len([]rune(q)) >= 2 {
		hits, err := s.store.SearchItems(r.Context(), q, 50)
		if err != nil {
			s.fail(w, r, err)
			return
		}
		for _, h := range hits {
			p.Rows = append(p.Rows, []cell{{Text: h.Name, Href: fmt.Sprintf("/item/%d/", h.ID)}, {Text: strconv.Itoa(h.Houses), Num: true},
				{Text: coins(h.UnitPrice), Num: true}})
		}
	}
	s.render(w, r, view{tmpl: "search", title: "Item Search – WoWCensus", pageKey: "items", body: p})
}

// ---------------------------------------------------------------- home

type homeEdition struct {
	Key, Name, Href, Icon, Points, Path, LastDay string
	N7, Total, LastT                             int64
}

type homeSlide struct {
	Art, Title, Text, Href, More string
	External                     bool
}

type homeNews struct {
	ID                          int
	Title, Date, Excerpt, Thumb string
}

type homePage struct {
	Slides                 []homeSlide
	Editions, Listed       []homeEdition
	Tracked, Seen7, Realms int64
	Seen7Editions          int
	NewestT                int64
	NewestDay, NewestName  string
	News                   []homeNews
	Poll                   store.Poll
}

var spaceRe = regexp.MustCompile(`\s+`)

// excerpt is home_page()'s post excerpt: whitespace folded, cut at a word near 380 characters.
func excerpt(body string) string {
	r := []rune(strings.TrimSpace(spaceRe.ReplaceAllString(body, " ")))
	if len(r) <= 380 {
		return string(r)
	}
	cut := string(r[:380])
	if i := strings.LastIndex(cut, " "); i > 0 {
		cut = cut[:i]
	}
	return strings.TrimRight(cut, " ,.;:") + "…"
}

func (s *Server) home(w http.ResponseWriter, r *http.Request) {
	p, err := cached(s, w, r, "skin:home", func(ctx context.Context) (homePage, error) {
		var p homePage
		eds, err := s.store.Editions(ctx)
		if err != nil {
			return p, err
		}
		days, err := s.store.Days(ctx, "")
		if err != nil {
			return p, err
		}
		// Characters seen per day over the last 14 days (last week, then this week).
		today := time.Now().UTC().Truncate(24 * time.Hour)
		week := map[string][]int64{}
		for _, d := range days {
			i := int(d.Day.Sub(today).Hours()/24) + 13
			if i < 0 || i > 13 {
				continue
			}
			if week[d.Edition] == nil {
				week[d.Edition] = make([]int64, 14)
			}
			week[d.Edition][i] += d.Seen
		}
		var newest time.Time
		for _, e := range eds {
			if e.Characters == 0 {
				continue
			}
			he := homeEdition{Key: e.Key, Name: e.Label, Href: "/" + e.Dir + "/", Icon: editionIcons[e.Key], Total: e.Characters}
			if n, ok := homeNames[e.Key]; ok {
				he.Name = n
			}
			wk := week[e.Key]
			if wk == nil {
				wk = make([]int64, 14)
			}
			for _, v := range wk[7:] {
				he.N7 += v
			}
			pts := sparkPoints(wk)
			he.Points, he.Path = strings.Join(pts, " "), strings.Join(pts, " L")
			if e.Newest != nil {
				he.LastT, he.LastDay = e.Newest.Unix(), e.Newest.UTC().Format("Jan 2")
				if e.Newest.After(newest) {
					newest, p.NewestName = *e.Newest, he.Name
				}
			}
			p.Tracked += e.Characters
			p.Realms += e.Realms
			if he.N7 > 0 {
				p.Seen7 += he.N7
				p.Seen7Editions++
			}
			p.Editions = append(p.Editions, he)
		}
		sort.SliceStable(p.Editions, func(i, j int) bool { return p.Editions[i].N7 > p.Editions[j].N7 })
		for _, e := range p.Editions {
			if e.Key != "classic-beta" {
				p.Listed = append(p.Listed, e)
			}
		}
		p.NewestT, p.NewestDay = newest.Unix(), newest.UTC().Format("Jan 2")
		posts, err := s.store.News(ctx, 3)
		if err != nil {
			return p, err
		}
		thumbs := []string{"banner-home-13.webp", "banner-home-11.webp", "banner-home-4.webp"}
		for i, n := range posts {
			hn := homeNews{ID: n.ID, Title: n.Title, Date: n.Posted.Format("Monday, January 2, 2006"), Excerpt: excerpt(n.Body), Thumb: thumbs[i%len(thumbs)]}
			if n.Thumb != nil {
				hn.Thumb = *n.Thumb
			}
			p.News = append(p.News, hn)
		}
		if p.Poll, err = s.store.CurrentPoll(ctx); err != nil {
			return p, err
		}
		var slides []homeSlide
		if len(p.Editions) > 0 {
			top := p.Editions[0]
			slides = append(slides, homeSlide{Title: top.Name + ": " + commas(top.N7) + " characters seen this week",
				Text: "The edition with the most characters observed over the last seven days.", Href: top.Href, More: "See the census »"})
		}
		for i, n := range p.News {
			if i == 2 {
				break
			}
			text := []rune(n.Excerpt)
			if len(text) > 150 {
				text = append(text[:149], '…')
			}
			slides = append(slides, homeSlide{Title: n.Title, Text: string(text), Href: fmt.Sprintf("/blog.php?id=%d", n.ID), More: "Read more »"})
		}
		slides = append(slides, homeSlide{Title: "Every realm, side by side", Text: "Compare population and faction balance across the realms we scan.",
			Href: "/realms", More: "Open the Realm Viewer »"})
		// Slides take turns through the homepage screenshots, a step each day; 2 and 9 belong to the fixed slides.
		var rotation []int
		for i := 1; i <= 23; i++ {
			if i != 2 && i != 9 {
				rotation = append(rotation, i)
			}
		}
		day := int(time.Now().Unix() / 86400)
		for i := range slides {
			slides[i].Art = fmt.Sprintf("home-%d", rotation[(day+i)%len(rotation)])
		}
		fixed := []homeSlide{{Art: "home-2", Title: "Volunteers needed!", Text: "Help us scan realms and grow the census. Everyone is welcome.",
			Href: discordURL, More: "Join the Discord »", External: true}}
		if p.Tracked >= 1000000 {
			fixed = append(fixed, homeSlide{Art: "home-9", Title: "Over " + commas(p.Tracked/1000000*1000000) + " characters in our database",
				Text: commas(p.Tracked) + fmt.Sprintf(" characters tracked across %d editions, and counting.", len(p.Editions)), Href: "/realms", More: "See the census »"})
		}
		p.Slides = append(fixed, slides...)
		return p, nil
	})
	if err != nil {
		s.fail(w, r, err)
		return
	}
	s.render(w, r, view{tmpl: "home", title: "WoWCensus – World of Warcraft Population Census", pageKey: "home", body: p, script: "home"})
}

// lastScans feeds the front page's "Updated" column: each edition's newest observation, unix seconds.
func (s *Server) lastScans(w http.ResponseWriter, r *http.Request) {
	eds, err := s.editions(r.Context())
	if err != nil {
		s.fail(w, r, err)
		return
	}
	out := map[string]int64{}
	for _, e := range eds {
		if e.Newest != nil {
			out[e.Key] = e.Newest.Unix()
		}
	}
	writeJSON(w, http.StatusOK, out)
}

// ---------------------------------------------------------------- service + API

func (s *Server) health(w http.ResponseWriter, r *http.Request) {
	out := map[string]any{"postgres": "ok", "redis": s.cache.Ping(r.Context()),
		"cacheHits": s.cache.Hits.Load(), "cacheMisses": s.cache.Misses.Load()}
	code := http.StatusOK
	if err := s.store.Ping(r.Context()); err != nil {
		out["postgres"], code = "down: "+err.Error(), http.StatusServiceUnavailable
	}
	writeJSON(w, code, out)
}

func (s *Server) flush(w http.ResponseWriter, r *http.Request) {
	if !isLoopback(r) {
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}
	n, err := s.cache.Flush(r.Context())
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]int{"deleted": n})
}

func (s *Server) apiEditions(w http.ResponseWriter, r *http.Request) {
	eds, err := s.editions(r.Context())
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, eds)
}

func (s *Server) apiCensus(w http.ResponseWriter, r *http.Request) {
	ed, err := s.edition(r)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	c, err := cached(s, w, r, "census:"+ed.Key, func(ctx context.Context) (store.Census, error) {
		return s.store.Census(ctx, ed)
	})
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, c)
}

func (s *Server) apiItem(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		s.fail(w, r, store.ErrNotFound)
		return
	}
	prices, err := s.store.Item(r.Context(), id)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	sales, err := s.store.RecentSales(r.Context(), "", id, 50)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"id": id, "prices": prices, "sales": sales})
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	enc := json.NewEncoder(w)
	enc.SetIndent("", " ")
	enc.Encode(v)
}

func isLoopback(r *http.Request) bool {
	host := r.RemoteAddr
	if i := strings.LastIndex(host, ":"); i > 0 {
		host = host[:i]
	}
	return host == "127.0.0.1" || host == "[::1]"
}

// houseEdition maps an auction house bucket (realm:us:forever:...-Horde, realm:Stormrage) to its edition key.
func houseEdition(game string) string {
	parts := strings.Split(game, ":")
	if len(parts) >= 4 {
		return parts[2]
	}
	if len(parts) == 2 && parts[0] == "realm" {
		return "retail"
	}
	return game
}
