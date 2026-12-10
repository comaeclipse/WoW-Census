package web

// The 2008 skin: the same markup as laragon-php/src/wow2008 (components/*.php, partials/*.php),
// so production's /wow2008/ stylesheets and scripts draw it unchanged.

import (
	"encoding/json"
	"fmt"
	"html/template"
	"math/rand/v2"
	"strings"
	"time"

	"wowcensus.io/go-site/internal/store"
)

// AssetVersion matches production's ASSET_VERSION, the cache-buster on /wow2008/ files.
const AssetVersion = "87"

const discordURL = "https://discord.gg/kSUGgYDd8V"

// Home page support box: this month's donations against the monthly server bill, in US dollars.
const supportRaised, supportGoal = 0, 20

func asset(name string) string { return "/wow2008/" + name + "?v=" + AssetVersion }

// editionArt is the banner subtitle of each edition (Wow2008.php EDITION_ART).
var editionArt = map[string]string{
	"forever": "WOW FOREVER", "classic-beta": "WOW FOREVER BETA", "classic-progression": "THE BURNING CRUSADE",
	"classic": "CLASSIC ERA", "sod": "SEASON OF DISCOVERY", "hardcore": "CLASSIC HARDCORE",
	"mop-classic": "MISTS OF PANDARIA", "retail": "RETAIL",
}

var editionColors = map[string]string{
	"forever": "#007ea6", "classic-beta": "#4b8a9e", "classic-progression": "#7db642", "classic": "#f7b804",
	"sod": "#00b1e1", "hardcore": "#ff4c02", "mop-classic": "#4abe7f", "retail": "#715ce8",
}

var editionIcons = map[string]string{
	"forever": "wowforever", "classic-beta": "wowforever", "classic-progression": "tbc", "classic": "classic",
	"sod": "sod", "hardcore": "hardcore", "mop-classic": "mop", "retail": "retail",
}

var homeNames = map[string]string{"forever": "WoW: Forever", "classic-beta": "WoW: Forever (Beta)", "sod": "Season of Discovery"}

func editionSubtitle(e *store.Edition) string {
	if e == nil {
		return "WOWCENSUS"
	}
	if s, ok := editionArt[e.Key]; ok {
		return s
	}
	return strings.ToUpper(e.Label)
}

// edURL is an edition page's URL as production writes it (census ends in a slash, the rest don't).
func edURL(e *store.Edition, page string) string {
	d := "/" + e.Dir + "/"
	switch page {
	case "", "census":
		return d
	case "auction-house":
		return d + "auctionhouse"
	case "races":
		return d + "human/"
	case "classes":
		return d + "paladin/"
	}
	return d + page
}

type navLink struct {
	Label, Href, Key string
	Sub              bool
}

// editionLinks lists an edition's sidebar entries (Wow2008.php edition_links).
func editionLinks(e *store.Edition) []navLink {
	l := []navLink{{"Census", edURL(e, "census"), "census", false}, {"Race + Class", edURL(e, "combos"), "combos", true},
		{"Realms", edURL(e, "realms"), "realms", false}, {"Auction House", edURL(e, "auction-house"), "auction-house", false},
		{"Professions", edURL(e, "professions"), "professions", true}, {"Guilds", edURL(e, "guilds"), "guilds", false},
		{"Geography", edURL(e, "geography"), "geography", false}, {"Talents", edURL(e, "talents"), "talents", false},
		{"Races", edURL(e, "races"), "races", true}, {"Classes", edURL(e, "classes"), "classes", true},
		{"Gear", edURL(e, "gear"), "gear", false}}
	if e.Key == "forever" {
		l = append(l, navLink{"Dungeons", "/forever/dungeons/", "dungeons", false}, navLink{"Bestiary", "/forever/npc/", "bestiary", false},
			navLink{"Combat Logs", "/forever/combat-logs/", "combat-logs", false})
	}
	if e.Key == "retail" || e.Key == "forever" {
		l = append(l, navLink{"Skin Colors", "/" + e.Dir + "/skin-colors/", "skin-colors", false})
	}
	return l
}

func esc(s string) string { return template.HTMLEscapeString(s) }

// crumbHTML draws "Home » <edition> » trail..."; trail is label, url pairs (url "" for plain text).
func crumbHTML(e *store.Edition, trail ...string) template.HTML {
	parts := []string{`<a href="/">Home</a>`}
	if e != nil {
		parts = append(parts, `<a href="`+esc(edURL(e, "census"))+`">`+esc(e.Nav)+`</a>`)
	}
	for i := 0; i+1 < len(trail); i += 2 {
		if trail[i+1] != "" {
			parts = append(parts, `<a href="`+esc(trail[i+1])+`">`+esc(trail[i])+`</a>`)
		} else {
			parts = append(parts, esc(trail[i]))
		}
	}
	return template.HTML(`<div class="crumb">` + strings.Join(parts, " » ") + `</div>`)
}

// Painted banners: every one is an in-game screenshot (components/banner.php).
var paintedBanners = []string{"molten-core", "moonbrook", "lava-dragon", "uldaman-1", "uldaman-2", "orgrimmar", "theramore", "blackrock-depths-1"}
var fixedBanners = []string{"contact", "deadmines-1", "stratholme-living-1"}

// bannerSets: pages with their own set rotate within it; entries starting with / are image URLs drawn cropped.
var bannerSets = map[string][]string{
	"dungeons":          {"dungeons-1", "dungeons-2", "dungeons-3", "uldaman-1", "uldaman-2", "blackrock-depths-1"},
	"blackrock-depths":  {"blackrock-depths-1", "/wow2008/dungeons/blackrock-depths-card.webp"},
	"stratholme-living": {"stratholme-living-1", "/wow2008/dungeons/stratholme-living-card.webp"},
	"uldaman":           {"uldaman-1", "uldaman-2"},
	"ragefire-chasm":    {"dungeons-1", "dungeons-2"},
	"dire-maul":         {"dungeons-3"},
	"deadmines":         {"deadmines-1", "deadmines-2", "deadmines-3", "deadmines-4", "/wow2008/dungeons/the-deadmines-card.webp"},
}

var rotationPages = map[string]bool{"census": true, "realms": true, "auction-house": true, "guilds": true, "geography": true, "talents": true, "gear": true}

// bannerHTML is components/banner.php. Props: art, title, subtitle, subtitle_color, stamp, stamp_id,
// seen (template.HTML from seenHTML), icon, intro, tools, overlay.
func bannerHTML(p map[string]any) template.HTML {
	str := func(k string) string { v, _ := p[k].(string); return v }
	art := str("art")
	var b strings.Builder
	intro := str("intro")
	b.WriteString(`<div class="census-banner`)
	if intro != "" {
		b.WriteString(` has-intro`)
	}
	b.WriteString("\">\n")
	var rotation []string
	switch {
	case contains(fixedBanners, art):
		rotation = []string{art}
	case bannerSets[art] != nil:
		rotation = bannerSets[art]
	case rotationPages[art] || contains(paintedBanners, art):
		rotation = paintedBanners
	}
	pick := ""
	if len(rotation) > 0 {
		pick = rotation[rand.IntN(len(rotation))]
		if strings.HasPrefix(pick, "/") {
			art, pick = pick, ""
		}
	}
	dataBanners := ""
	if len(rotation) > 1 {
		choices := make([][2]any, len(rotation))
		for i, r := range rotation {
			if strings.HasPrefix(r, "/") {
				choices[i] = [2]any{r, 1}
			} else {
				choices[i] = [2]any{asset("banner-" + r + ".webp"), 0}
			}
		}
		js, _ := json.Marshal(choices)
		dataBanners = ` data-banners="` + phpEsc(string(js)) + `"`
	}
	switch {
	case strings.HasPrefix(art, "/"):
		fmt.Fprintf(&b, "<img class=\"banner-art banner-art-wide\" src=\"%s\" alt=\"\" width=\"880\" height=\"150\"%s>\n", esc(art), dataBanners)
	case pick != "":
		fmt.Fprintf(&b, "<img class=\"banner-art\" src=\"%s\" alt=\"\" width=\"880\" height=\"150\"%s>\n", esc(asset("banner-"+pick+".webp")), dataBanners)
	}
	if dataBanners != "" {
		b.WriteString("<script>(function(i){try{var l=JSON.parse(i.getAttribute('data-banners')),c=l[Math.floor(Math.random()*l.length)];if(i.getAttribute('src')!==c[0]){i.src=c[0];i.classList.toggle('banner-art-wide',!!c[1]);}}catch(x){}})(document.currentScript.previousElementSibling);</script>\n")
	}
	_, hasStamp := p["stamp"]
	if id := str("stamp_id"); hasStamp || id != "" {
		b.WriteString(`<div class="stamp"`)
		if id != "" {
			b.WriteString(` id="` + esc(id) + `"`)
		}
		b.WriteString(">" + esc(str("stamp")) + "</div>\n")
	}
	b.WriteString("<div class=\"t\">\n<h1>")
	if icon := str("icon"); icon != "" {
		b.WriteString(`<img src="` + esc(icon) + `" alt="" width="40" height="40" style="width:40px;height:40px;margin-right:12px;vertical-align:-7px;border:1px solid #b08a40;border-radius:4px;box-shadow:0 2px 6px #000">`)
	}
	b.WriteString(esc(str("title")) + "</h1>\n<div")
	if c := str("subtitle_color"); c != "" {
		b.WriteString(` style="color:` + esc(c) + `"`)
	}
	b.WriteString(">" + esc(str("subtitle")) + "</div>\n")
	if intro != "" {
		b.WriteString(`<p class="intro">` + esc(intro) + "</p>\n")
	}
	b.WriteString("</div>\n")
	if t, ok := p["tools"].(template.HTML); ok && t != "" {
		b.WriteString(`<div class="banner-tools">` + string(t) + "</div>\n")
	}
	if o, ok := p["overlay"].(template.HTML); ok && o != "" {
		b.WriteString(`<div class="banner-overlay">` + string(o) + "</div>\n")
	}
	if s, ok := p["seen"].(template.HTML); ok && s != "" {
		b.WriteString(string(s) + "\n")
	}
	b.WriteString("</div>")
	return template.HTML(b.String())
}

func contains(l []string, s string) bool {
	for _, x := range l {
		if x == s {
			return true
		}
	}
	return false
}

// statHTML is components/stat.php: label, value, note; valueFirst draws the value before the label.
func statHTML(label, value, note string, valueFirst bool, valueID, valueStyle string) template.HTML {
	attrs := ""
	if valueID != "" {
		attrs += ` id="` + esc(valueID) + `"`
	}
	if valueStyle != "" {
		attrs += ` style="` + esc(valueStyle) + `"`
	}
	v := "<b" + attrs + ">" + esc(value) + "</b>"
	if valueFirst {
		return template.HTML(`<div class="stat">` + v + "<span>" + esc(label) + "</span></div>")
	}
	if note != "" {
		v += "<em>" + esc(note) + "</em>"
	}
	return template.HTML(`<div class="stat"><span>` + esc(label) + "</span>" + v + "</div>")
}

// sectionOpen and sectionClose wrap a body in components/section.php's frame.
// Props: title, icon, sub, sub_html (template.HTML), sub_id, id, style, body_class.
func sectionOpen(p map[string]any) template.HTML {
	str := func(k string) string { v, _ := p[k].(string); return v }
	var b strings.Builder
	b.WriteString(`<section class="section"`)
	if id := str("id"); id != "" {
		b.WriteString(` id="` + esc(id) + `"`)
	}
	if st := str("style"); st != "" {
		b.WriteString(` style="` + esc(st) + `"`)
	}
	b.WriteString(">\n<div class=\"post-hd\">\n<span class=\"ico")
	if ic := str("icon"); ic != "" {
		b.WriteString(" " + esc(ic))
	}
	b.WriteString("\"></span>\n<h2>" + esc(str("title")) + "</h2>\n")
	subHTML, hasSubHTML := p["sub_html"].(template.HTML)
	_, hasSub := p["sub"]
	subID := str("sub_id")
	if hasSub || hasSubHTML || subID != "" {
		b.WriteString(`<div class="sub"`)
		if subID != "" {
			b.WriteString(` id="` + esc(subID) + `"`)
		}
		b.WriteString(">")
		if hasSubHTML {
			b.WriteString(string(subHTML))
		} else {
			b.WriteString(esc(str("sub")))
		}
		b.WriteString("</div>\n")
	}
	b.WriteString("</div>\n<div class=\"section-bd")
	if bc := str("body_class"); bc != "" {
		b.WriteString(" " + esc(bc))
	}
	b.WriteString("\">\n")
	return template.HTML(b.String())
}

func sectionClose() template.HTML { return "\n</div>\n</section>" }

// noticeHTML is components/notice.php.
func noticeHTML(title string, html template.HTML) template.HTML {
	return template.HTML(`    <div class="w8-notice" role="note"><img class="ico" src="/wow2008/notice-info.png" alt="" width="32" height="32"><div>
      <b class="t">` + esc(title) + `</b>
      <p>` + string(html) + `</p>
    </div></div>`)
}

func discordLink(text string) string {
	return `<a href="` + discordURL + `" target="_blank" rel="noopener">` + esc(text) + `</a>`
}

// seenRange is one range of the banner's "Seen recently" box: its count and the line it draws.
type seenRange struct {
	N        int64
	FirstDay time.Time
	Vals     []int64
}

type seenData struct {
	LastDay          time.Time
	All, Month, Week seenRange
	DataFirstDay     time.Time
}

// seenActivity builds the box from per-day counts: "All" is the running total of characters by the
// day they were first seen; 30 and 7 days count characters by the day they were last seen.
func seenActivity(days []store.DayCount) *seenData {
	if len(days) == 0 {
		return nil
	}
	byDay := map[time.Time]store.DayCount{}
	first, last := days[0].Day, days[0].Day
	for _, d := range days {
		x := byDay[d.Day]
		x.Seen += d.Seen
		x.New += d.New
		byDay[d.Day] = x
		if d.Day.Before(first) {
			first = d.Day
		}
		if d.Day.After(last) && d.Seen > 0 {
			last = d.Day
		}
	}
	s := &seenData{LastDay: last, DataFirstDay: first}
	var run int64
	for d := first; !d.After(last); d = d.AddDate(0, 0, 1) {
		run += byDay[d].New
		s.All.Vals = append(s.All.Vals, run)
	}
	s.All.N, s.All.FirstDay = run, first
	window := func(n int) seenRange {
		start := last.AddDate(0, 0, -(n - 1))
		if start.Before(first) {
			start = first
		}
		r := seenRange{FirstDay: start}
		for d := start; !d.After(last); d = d.AddDate(0, 0, 1) {
			r.Vals = append(r.Vals, byDay[d].Seen)
			r.N += byDay[d].Seen
		}
		return r
	}
	s.Month, s.Week = window(30), window(7)
	return s
}

func dayLabel(t time.Time) string { return t.UTC().Format("Jan 2") }

// sparkPoints maps values into the banner's 208 x 38 box (components/seen.php).
func sparkPoints(vals []int64) []string {
	if len(vals) == 0 {
		return []string{"208.0,33.0"}
	}
	lo, hi := vals[0], vals[0]
	for _, v := range vals {
		lo, hi = min(lo, v), max(hi, v)
	}
	pts := make([]string, len(vals))
	for i, v := range vals {
		x := 208.0
		if len(vals) > 1 {
			x = float64(i) * 208 / float64(len(vals)-1)
		}
		f := 1.0
		if hi > lo {
			f = float64(v-lo) / float64(hi-lo)
		}
		pts[i] = fmt.Sprintf("%.1f,%.1f", x, 33-f*28)
	}
	return pts
}

func seenHTML(s *seenData) template.HTML {
	if s == nil {
		return ""
	}
	type rng struct {
		key, label string
		r          seenRange
	}
	ranges := []rng{{"all", "All", s.All}, {"30", "30", s.Month}, {"7", "7 days", s.Week}}
	var b strings.Builder
	b.WriteString("<div class=\"seen\" data-seen>\n<div class=\"hd\"><span>Seen recently</span><span class=\"rng\">")
	for _, r := range ranges {
		fmt.Fprintf(&b, `<button type="button" data-r="%s" aria-pressed="%t">%s</button>`, r.key, r.key == "30", esc(r.label))
	}
	b.WriteString("</span></div>\n")
	for _, r := range ranges {
		pts := sparkPoints(r.r.Vals)
		line := strings.Join(pts, " ")
		var endX, endY float64
		fmt.Sscanf(pts[len(pts)-1], "%f,%f", &endX, &endY)
		hidden := " hidden"
		if r.key == "30" {
			hidden = ""
		}
		fmt.Fprintf(&b, "<div class=\"seen-v\" data-r=\"%s\"%s>\n<div class=\"row\"><span class=\"n\">%s</span><span class=\"lbl\">characters</span>", r.key, hidden, commas(r.r.N))
		if r.key == "all" {
			b.WriteString(`<span class="d since">since ` + dayLabel(r.r.FirstDay) + `</span>`)
		}
		b.WriteString("</div>\n<svg viewBox=\"0 0 208 38\" preserveAspectRatio=\"none\" aria-hidden=\"true\">\n")
		fmt.Fprintf(&b, "<defs><linearGradient id=\"seen-g-%[1]s\" x1=\"0\" y1=\"0\" x2=\"0\" y2=\"1\"><stop offset=\"0\" stop-color=\"#ffd75a\" stop-opacity=\".35\"/><stop offset=\"1\" stop-color=\"#ffd75a\" stop-opacity=\"0\"/></linearGradient></defs>\n", r.key)
		b.WriteString("<line x1=\"0\" y1=\"12.5\" x2=\"208\" y2=\"12.5\" stroke=\"#3a2a10\" stroke-dasharray=\"2 3\"/>\n<line x1=\"0\" y1=\"25.5\" x2=\"208\" y2=\"25.5\" stroke=\"#3a2a10\" stroke-dasharray=\"2 3\"/>\n")
		fmt.Fprintf(&b, "<path d=\"M%s L208,38 L0,38 Z\" fill=\"url(#seen-g-%s)\"/>\n", strings.ReplaceAll(line, " ", " L"), r.key)
		fmt.Fprintf(&b, "<polyline points=\"%s\" fill=\"none\" stroke=\"#ffd75a\" stroke-width=\"1.5\" stroke-linejoin=\"round\" vector-effect=\"non-scaling-stroke\"/>\n", line)
		fmt.Fprintf(&b, "<circle cx=\"%s\" cy=\"%.1f\" r=\"2.2\" fill=\"#fff3c0\" stroke=\"#ffd75a\"/>\n</svg>\n", trimFloat(endX-2), endY)
		mid := r.r.FirstDay.Add(s.LastDay.Sub(r.r.FirstDay) / 2).Truncate(24 * time.Hour)
		fmt.Fprintf(&b, "<div class=\"ax\"><span>%s</span><span>%s</span><span>%s</span></div>\n</div>\n", dayLabel(r.r.FirstDay), dayLabel(mid), dayLabel(s.LastDay))
	}
	b.WriteString("</div>\n<script>document.querySelectorAll('[data-seen]').forEach(function(box){box.querySelectorAll('.rng button').forEach(function(b){b.onclick=function(){box.querySelectorAll('.rng button').forEach(function(o){o.setAttribute('aria-pressed',String(o===b))});box.querySelectorAll('.seen-v').forEach(function(v){v.hidden=v.dataset.r!==b.dataset.r})}})})</script>")
	return template.HTML(b.String())
}

// trimFloat prints like PHP's float-to-string: 206.0 -> "206", 205.5 -> "205.5".
func trimFloat(f float64) string {
	s := fmt.Sprintf("%.1f", f)
	return strings.TrimSuffix(s, ".0")
}

// utcStamp is production's utc_timestamp(): "2026-12-09 16:20Z".
func utcStamp(t time.Time) string { return t.UTC().Format("2006-01-02 15:04") + "Z" }

// jsData marshals a page script's data; html/template would escape it inside <script>, so pages
// build the script text themselves.
func jsData(v any) string {
	b, err := json.Marshal(v)
	if err != nil {
		return "null"
	}
	return string(b)
}
