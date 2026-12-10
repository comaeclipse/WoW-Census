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
	RecentSales            template.HTML
	ItemBase               string
	Data, Realms, Factions string
}

func (s *Server) auctionHouse(w http.ResponseWriter, r *http.Request) {
	ed, err := s.edition(r)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	p, err := cached(s, w, r, "skin:ah2:"+ed.Key, func(ctx context.Context) (ahPage, error) {
		m, err := s.auctionHouseModel(ctx, &ed)
		if err != nil {
			return ahPage{}, err
		}
		return ahPage{Subtitle: editionSubtitle(&ed), RecentSales: template.HTML(m.RecentSales), ItemBase: m.ItemBase,
			Data: m.Data, Realms: m.Realms, Factions: m.Factions}, nil
	})
	if err != nil {
		s.fail(w, r, err)
		return
	}
	base := "null"
	if p.ItemBase != "" {
		base = jsData(p.ItemBase)
	}
	seo := seoLabel(ed.Label)
	s.render(w, r, view{tmpl: "auctionhouse", title: seo + " Auction House Prices – WoWCensus", pageKey: "auction-house", ed: &ed, body: p,
		desc:   seo + " auction house prices: item supply, asking prices, total listed value and recent market changes per realm from regular scans.",
		verify: true, canonical: "/" + ed.Dir + "/auctionhouse", markdown: "/" + ed.Dir + "/auctionhouse.md",
		script: "auction-house", vars: map[string]string{"data": p.Data, "realms": p.Realms, "factions": p.Factions,
			"itemBase": base, "itemBaseRaw": esc(p.ItemBase)}})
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

// ---------------------------------------------------------------- home

type homeEdition struct {
	Key, Name, Href, Icon, Points, Path, LastDay string
	N7, Total, LastT, Realms                     int64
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
	AllObservations        bool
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
		obs, err := s.store.HomeObservations(ctx)
		if err != nil {
			return p, err
		}
		keys := make([]string, len(eds))
		for i, e := range eds {
			keys[i] = e.Key
		}
		updates, err := s.store.HomeUpdateTimes(ctx, keys)
		if err != nil {
			return p, err
		}
		p.AllObservations = len(obs) > 0
		var lastDays []int64
		for _, e := range eds {
			o, ok := obs[e.Key]
			if !ok {
				continue
			}
			realms, lastT, err := s.censusRealms(ctx, e.Key)
			if err != nil {
				return p, err
			}
			if u, ok := updates[e.Key]; ok {
				lastT = u
			}
			lastT = max(lastT, o.LastObserved)
			he := homeEdition{Key: e.Key, Name: e.Nav, Href: "/" + e.Dir + "/", Icon: editionIcons[e.Key], Total: o.Tracked, N7: o.Seen7,
				LastT: lastT, LastDay: time.Unix(lastT, 0).UTC().Format("Jan 2"), Realms: realms}
			if n, ok := homeNames[e.Key]; ok {
				he.Name = n
			}
			pts := sparkPoints(o.Daily)
			he.Points, he.Path = strings.Join(pts, " "), strings.Join(pts, " L")
			p.Editions = append(p.Editions, he)
			lastDays = append(lastDays, o.LastObserved/86400)
		}
		order := make([]int, len(p.Editions))
		for i := range order {
			order[i] = i
		}
		sort.SliceStable(order, func(i, j int) bool { return p.Editions[order[i]].N7 > p.Editions[order[j]].N7 })
		sorted := make([]homeEdition, len(order))
		sortedDays := make([]int64, len(order))
		for i, k := range order {
			sorted[i], sortedDays[i] = p.Editions[k], lastDays[k]
		}
		p.Editions = sorted
		var latestDay int64
		for _, d := range sortedDays {
			latestDay = max(latestDay, d)
		}
		var newestEd *homeEdition
		for i := range p.Editions {
			e := &p.Editions[i]
			p.Tracked += e.Total
			p.Realms += e.Realms
			if sortedDays[i] >= latestDay-6 {
				p.Seen7 += e.N7
				p.Seen7Editions++
			}
			if newestEd == nil || e.LastT > newestEd.LastT {
				newestEd = e
			}
		}
		for _, e := range p.Editions {
			if e.Key != "classic-beta" {
				p.Listed = append(p.Listed, e)
			}
		}
		if newestEd != nil {
			p.NewestT, p.NewestDay, p.NewestName = newestEd.LastT, time.Unix(newestEd.LastT, 0).UTC().Format("Jan 2"), newestEd.Name
		}
		posts := append([]blogPost(nil), blogPosts...)
		sort.SliceStable(posts, func(i, j int) bool {
			if posts[i].Date != posts[j].Date {
				return posts[i].Date > posts[j].Date
			}
			return posts[i].ID > posts[j].ID
		})
		thumbs := []string{"banner-home-13.webp", "banner-home-11.webp", "banner-home-4.webp"}
		for i, n := range posts {
			if i == 3 {
				break
			}
			d, _ := time.Parse("2006-01-02", n.Date)
			hn := homeNews{ID: n.ID, Title: n.Title, Date: d.Format("Monday, January 2, 2006"), Excerpt: excerpt(n.Body), Thumb: thumbs[i%len(thumbs)]}
			if n.Thumb != "" {
				hn.Thumb = n.Thumb
			}
			p.News = append(p.News, hn)
		}
		if p.Poll, err = s.store.CurrentPoll(ctx); err != nil {
			return p, err
		}
		var slides []homeSlide
		if len(p.Editions) > 0 {
			top := p.Editions[0]
			seen := " characters seen this week"
			if p.AllObservations {
				seen = " characters observed this week"
			}
			slides = append(slides, homeSlide{Title: top.Name + ": " + commas(top.N7) + seen,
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
		topHref := "/realms"
		if len(p.Editions) > 0 {
			topHref = p.Editions[0].Href
		}
		fixed := []homeSlide{{Art: "home-2", Title: "Volunteers needed!", Text: "Help us scan realms and grow the census. Everyone is welcome.",
			Href: discordURL, More: "Join the Discord »", External: true}}
		if p.Tracked >= 1000000 {
			fixed = append(fixed, homeSlide{Art: "home-9", Title: "Over " + commas(p.Tracked/1000000*1000000) + " characters in our database",
				Text: commas(p.Tracked) + fmt.Sprintf(" characters tracked across %d editions, and counting.", len(p.Editions)), Href: topHref, More: "See the census »"})
		}
		p.Slides = append(fixed, slides...)
		return p, nil
	})
	if err != nil {
		s.fail(w, r, err)
		return
	}
	s.render(w, r, view{tmpl: "home", title: "WoWCensus – World of Warcraft Population Census", pageKey: "home", body: p, script: "home",
		seo: seoHome, canonical: "/", desc: "WoWCensus tracks characters seen in game across WoW Forever, TBC Anniversary, Classic Era, Season of Discovery, Hardcore, MoP Classic and Retail: population, faction balance, race and class, auction prices and more."})
}

// lastScans feeds the front page's "Updated" column: each edition's newest observation, unix seconds.
func (s *Server) lastScans(w http.ResponseWriter, r *http.Request) {
	keys := make([]string, len(editionOrder))
	for i, e := range editionOrder {
		keys[i] = e[0]
	}
	times, err := s.store.HomeUpdateTimes(r.Context(), keys)
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	if err != nil {
		w.Header().Set("Cache-Control", "no-store")
		w.WriteHeader(http.StatusServiceUnavailable)
		w.Write([]byte("{}"))
		return
	}
	w.Header().Set("Cache-Control", "public, max-age=15")
	w.Header().Set("Cloudflare-CDN-Cache-Control", "no-store")
	o := jobj{}
	for _, k := range keys {
		if t, ok := times[k]; ok {
			o = append(o, jkv{k, t})
		}
	}
	w.Write([]byte(jsJSON(o, "", "")))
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
