package web

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
)

// The site-wide files of src/Site.php: sitemap.xml, robots.txt, llms.txt, the AI catalog, _headers,
// census.css, the content-hashed style.<hash>.css and notice-discord.png.

const siteOrigin = "https://wowcensus.io"

// editionOrder is the EDITIONS order of src/Edition.php: key, directory, label.
var editionOrder = [][3]string{
	{"forever", "forever", "WoW: Forever"},
	{"classic-beta", "forever-beta", "WoW: Forever (Beta)"},
	{"classic-progression", "tbc", "TBC Anniversary"},
	{"classic", "classic", "Classic Era"},
	{"sod", "sod", "Season of Discovery"},
	{"hardcore", "hardcore", "Classic Hardcore"},
	{"mop-classic", "mop", "Mists of Pandaria Classic"},
	{"retail", "retail", "Retail"},
}

var sitePages = []string{"index", "combos", "auctionhouse", "guilds", "geography", "talents", "gear"}

var pageLabels = map[string]string{"index": "Census", "combos": "Race + Class", "auctionhouse": "Auction House", "guilds": "Guilds",
	"geography": "Geography", "talents": "Talents", "gear": "Gear"}

func pagePath(dir, page string) string {
	if page == "index" {
		return "/" + dir + "/"
	}
	return "/" + dir + "/" + page
}

func markdownPath(route string) string {
	if strings.HasSuffix(route, "/") {
		return route + "index.md"
	}
	return route + ".md"
}

// raceProfileOrder is race_profiles()'s edition order: Forever's own races were added last.
var raceProfileOrder = []string{"classic-beta", "classic-progression", "classic", "sod", "hardcore", "mop-classic", "retail", "forever"}

func editionDirOf(key string) string {
	for _, e := range editionOrder {
		if e[0] == key {
			return e[1]
		}
	}
	return ""
}

func sitemapXML() string {
	var routes []string
	for _, e := range editionOrder {
		for _, p := range append(append([]string{}, sitePages...), "realms") {
			routes = append(routes, pagePath(e[1], p))
		}
	}
	for _, key := range raceProfileOrder {
		for _, d := range raceSets[key] {
			routes = append(routes, "/"+editionDirOf(key)+"/"+d.slug()+"/")
		}
	}
	for _, e := range editionOrder {
		for _, cf := range profileClassList(e[0]) {
			routes = append(routes, "/"+e[1]+"/"+classSlug(cf)+"/")
		}
	}
	for _, e := range editionOrder {
		routes = append(routes, "/"+e[1]+"/professions")
		for _, p := range professionCatalog(e[0]) {
			routes = append(routes, "/"+e[1]+"/professions/"+p.Slug)
		}
	}
	var b strings.Builder
	b.WriteString("<?xml version=\"1.0\" encoding=\"UTF-8\"?>\n<urlset xmlns=\"http://www.sitemaps.org/schemas/sitemap/0.9\">\n")
	for i, r := range routes {
		if i > 0 {
			b.WriteString("\n")
		}
		b.WriteString("  <url><loc>" + siteOrigin + r + "</loc></url>")
	}
	b.WriteString("\n</urlset>\n")
	return b.String()
}

func robotsTXT() string {
	return "User-agent: *\nContent-Signal: ai-train=no, search=yes, ai-input=yes\nAllow: /\n\nSitemap: " + siteOrigin + "/sitemap.xml\n"
}

func llmsTXT() string {
	var sec []string
	link := func(label, route string) string { return "- [" + label + "](" + siteOrigin + markdownPath(route) + ")" }
	for _, e := range editionOrder {
		sec = append(sec, "## "+e[2], "")
		for _, p := range sitePages {
			sec = append(sec, link(pageLabels[p], pagePath(e[1], p)))
		}
		sec = append(sec, "")
		if cls := profileClassList(e[0]); len(cls) > 0 {
			sec = append(sec, "### Class talents", "")
			for _, cf := range cls {
				sec = append(sec, link(className(cf), "/"+e[1]+"/"+classSlug(cf)+"/"))
			}
			sec = append(sec, "")
		}
		if races := raceSets[e[0]]; len(races) > 0 {
			sec = append(sec, "### Race talents", "")
			for _, d := range races {
				sec = append(sec, link(d.label(), "/"+e[1]+"/"+d.slug()+"/"))
			}
			sec = append(sec, "")
		}
	}
	return "# WoWCensus\n\nStatic population, auction, guild, geography, talent, and gear snapshots.\n" +
		"Data is collected in game and frozen when these files are built.\n\n" +
		"Each link is the Markdown copy of a page; drop the .md (or index.md) for the HTML page.\n\n" +
		strings.Join(sec, "\n") + "\n"
}

func aiCatalogJSON() string {
	var entries []any
	for _, e := range editionOrder {
		entries = append(entries, jobj{
			{"identifier", "urn:air:wowcensus.io:census:" + e[0]},
			{"displayName", e[2] + " census data"},
			{"type", "application/json"},
			{"url", siteOrigin + "/" + e[1] + "/census.json"},
			{"description", "Observed population from sampled in-game /who results."},
			{"tags", []any{"world-of-warcraft", "census", "population"}},
		})
	}
	v := jobj{{"specVersion", "1.0"}, {"host", jobj{{"displayName", "wowcensus"}, {"documentationUrl", siteOrigin + "/llms.txt"}}},
		{"entries", entries}}
	return jsJSON(v, "  ", "") + "\n"
}

const headersFile = "/style.*.css\n  Cache-Control: public, max-age=31536000, immutable\n\n" +
	"/:edition/style.*.css\n  Cache-Control: public, max-age=31536000, immutable\n\n" +
	"/census.css\n  Cache-Control: public, max-age=300\n\n" +
	"/fonts/*\n  Cache-Control: public, max-age=31536000, immutable\n\n" +
	"/data/*\n  Cache-Control: public, max-age=31536000, immutable\n\n" +
	"/:edition/data/*\n  Cache-Control: public, max-age=31536000, immutable\n\n" +
	"/census.json\n  Cache-Control: public, max-age=300\n\n" +
	"/:edition/census.json\n  Cache-Control: public, max-age=300\n\n" +
	"/*.md\n  Content-Type: text/markdown; charset=utf-8\n\n" +
	"/*\n  X-Content-Type-Options: nosniff\n"

// localizeContent is Site.php localize_content(): zamimg assets come from this site, its tooltip script is dropped.
var reTooltipScript = regexp.MustCompile(`<script\s+src="/assets/js/tooltips\.js"[^>]*></script>`)

func localizeContent(s string) string {
	return reTooltipScript.ReplaceAllString(strings.ReplaceAll(s, "https://wow.zamimg.com/", "/assets/"), "")
}

// resources are the renderer's own files (production's resources/public): census.css, style.css, notice-discord.png.
type siteResources struct {
	once                       sync.Once
	censusCSS, styleCSS, style string
	notice                     []byte
}

var resources siteResources

func (s *Server) res() *siteResources {
	resources.once.Do(func() {
		dir := os.Getenv("WC_RESOURCES_DIR")
		if dir == "" {
			dir = filepath.Join(filepath.Dir(s.pubDir), "resources", "public")
		}
		read := func(n string) []byte { b, _ := os.ReadFile(filepath.Join(dir, n)); return b }
		resources.censusCSS = string(read("census.css"))
		resources.styleCSS = strings.ReplaceAll(string(read("style.css")), "\r\n", "\n")
		sum := sha256.Sum256([]byte(resources.styleCSS))
		resources.style = "style." + hex.EncodeToString(sum[:])[:12] + ".css"
		resources.notice = read("notice-discord.png")
	})
	return &resources
}

func censusCSSVersion(css string) string {
	sum := sha256.Sum256([]byte(css))
	return hex.EncodeToString(sum[:])[:12]
}

var reStyleFile = regexp.MustCompile(`^/(?:([a-z-]+)/)?(style\.[0-9a-f]{12}\.css)$`)

// sharedFile answers the site-wide files; false when p is none of them.
func (s *Server) sharedFile(w http.ResponseWriter, r *http.Request) bool {
	p := r.URL.Path
	text := func(ct, body string) bool {
		w.Header().Set("Content-Type", ct)
		w.Header().Set("Cache-Control", "public, max-age=60")
		w.Header().Set("Cloudflare-CDN-Cache-Control", "public, max-age=300")
		w.Write([]byte(body))
		return true
	}
	css := func(body string) bool {
		w.Header().Set("Content-Type", "text/css")
		w.Header().Set("Cache-Control", "public, max-age=300")
		w.Header().Set("Cloudflare-CDN-Cache-Control", "public, max-age=3600")
		w.Write([]byte(body))
		return true
	}
	switch p {
	case "/sitemap.xml":
		return text("application/xml", sitemapXML())
	case "/robots.txt":
		return text("text/plain; charset=utf-8", robotsTXT())
	case "/llms.txt":
		return text("text/plain; charset=utf-8", llmsTXT())
	case "/.well-known/ai-catalog.json":
		return text("application/json", aiCatalogJSON())
	case "/_headers":
		return text("application/octet-stream", headersFile)
	case "/census.css":
		if c := s.res().censusCSS; c != "" {
			return css(localizeContent(c))
		}
	case "/notice-discord.png":
		if n := s.res().notice; len(n) > 0 {
			w.Header().Set("Content-Type", "image/png")
			w.Header().Set("Cache-Control", "public, max-age=60")
			w.Write(n)
			return true
		}
	case "/404.html":
		s.render(w, r, view{tmpl: "notfound", title: "404 — MRGLGLGL! – WoWCensus", pageKey: "404", seo: seoNone, robots: "noindex"})
		return true
	}
	if m := reStyleFile.FindStringSubmatch(p); m != nil && (m[1] == "" || editionKeyForDir(m[1]) != "") {
		if rs := s.res(); rs.styleCSS != "" && m[2] == rs.style {
			return css(localizeContent(rs.styleCSS))
		}
	}
	return false
}

func editionKeyForDir(dir string) string {
	for _, e := range editionOrder {
		if e[1] == dir {
			return e[0]
		}
	}
	return ""
}

// jsJSON is Js.php js_json(): JSON with optional indentation, unescaped slashes and Unicode.
func jsJSON(v any, indent, pad string) string {
	inner := pad + indent
	sep, open, closing, colon := ",", "", "", ":"
	if indent != "" {
		sep, open, closing, colon = ",\n"+inner, "\n"+inner, "\n"+pad, ": "
	}
	switch x := v.(type) {
	case jobj:
		if len(x) == 0 {
			return "{}"
		}
		var ints, rest []jkv
		for _, kv := range x {
			if reJSIntKey.MatchString(kv.K) && len(kv.K) < 10 {
				ints = append(ints, kv)
			} else {
				rest = append(rest, kv)
			}
		}
		sort.SliceStable(ints, func(i, j int) bool {
			if len(ints[i].K) != len(ints[j].K) {
				return len(ints[i].K) < len(ints[j].K)
			}
			return ints[i].K < ints[j].K
		})
		parts := make([]string, 0, len(x))
		for _, kv := range append(ints, rest...) {
			parts = append(parts, jsonString(kv.K)+colon+jsJSON(kv.V, indent, inner))
		}
		return "{" + open + strings.Join(parts, sep) + closing + "}"
	case []any:
		if len(x) == 0 {
			return "[]"
		}
		parts := make([]string, len(x))
		for i, e := range x {
			parts[i] = jsJSON(e, indent, inner)
		}
		return "[" + open + strings.Join(parts, sep) + closing + "]"
	case string:
		return jsonString(x)
	}
	return jsData(v)
}

func jsonString(s string) string {
	var b strings.Builder
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(s)
	return strings.TrimSuffix(b.String(), "\n")
}
