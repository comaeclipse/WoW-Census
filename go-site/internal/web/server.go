// Package web serves the HTML pages (production's 2008 skin) and the JSON API.
package web

import (
	"bytes"
	"context"
	"embed"
	"errors"
	"fmt"
	"html/template"
	"io/fs"
	"log"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"wowcensus.io/go-site/internal/cache"
	"wowcensus.io/go-site/internal/store"
)

var reWowIcon = regexp.MustCompile(`^/assets/images/wow/icons/(small|medium|large)/([A-Za-z0-9_-]+\.jpg)$`)

//go:embed templates/*.html
var templateFS embed.FS

//go:embed pagejs/*.js
var pageJS embed.FS

type Options struct {
	PublicDir string  // the PHP site's public/ folder (/wow2008/ assets, favicons, murloc-404.webp)
	IconDir   string  // served at /assets/images/
	IPRate    float64 // tokens per second for dynamic URLs; 0 uses the default
	IPBurst   float64 // burst for that bucket; 0 uses the default
}

type Server struct {
	store  *store.Store
	cache  *cache.Cache
	pages  map[string]*template.Template
	mux    *http.ServeMux
	public http.Handler // files of the PHP public folder, dispatched before mux
	icons  http.Handler
	iconFS fs.FS
	pubDir string
	saved  savedNames
	limit  *ipLimiter
}

func New(st *store.Store, c *cache.Cache, o Options) (*Server, error) {
	s := &Server{store: st, cache: c, pages: map[string]*template.Template{}, mux: http.NewServeMux(), pubDir: o.PublicDir,
		limit: newIPLimiter(o.IPRate, o.IPBurst)}
	names, err := fs.Glob(templateFS, "templates/*.html")
	if err != nil {
		return nil, err
	}
	for _, n := range names {
		base := strings.TrimSuffix(path.Base(n), ".html")
		if base == "layout" || base == "backdrop" {
			continue
		}
		t, err := template.New("layout.html").Funcs(funcs).ParseFS(templateFS, "templates/layout.html", "templates/backdrop.html", n)
		if err != nil {
			return nil, err
		}
		s.pages[base] = t
	}
	if o.PublicDir != "" {
		if _, err := os.Stat(filepath.Join(o.PublicDir, "wow2008", "style.css")); err != nil {
			log.Printf("warning: %s has no wow2008/style.css; the skin's stylesheets will 404 (set WC_PUBLIC_DIR)", o.PublicDir)
		}
		s.public = http.FileServer(http.Dir(o.PublicDir))
	}
	if o.IconDir != "" {
		s.icons = http.StripPrefix("/assets/images/", http.FileServer(http.Dir(o.IconDir)))
		s.iconFS = os.DirFS(o.IconDir)
	}
	eds, err := st.Editions(context.Background())
	if err != nil {
		return nil, err
	}
	s.routes(eds)
	var sources []string
	for _, e := range eds {
		sources = append(sources, e.Key)
	}
	go s.saved.refresh(st, sources)
	if passwordHash("ADMIN_PASSWORD_HASH") != "" {
		go s.keepAdminModelWarm()
	}
	return s, nil
}

func (s *Server) routes(eds []store.Edition) {
	s.mux.HandleFunc("GET /{$}", s.home)
	s.mux.HandleFunc("GET /healthz", s.health)
	s.mux.HandleFunc("GET /api/editions", s.apiEditions)
	s.mux.HandleFunc("GET /last-scans.json", s.lastScans)
	s.mux.HandleFunc("POST /admin/cache/flush", s.flush)
	s.mux.HandleFunc("/admin", s.admin)
	s.mux.HandleFunc("/discord/interactions", s.discordInteractions)
	s.mux.HandleFunc("/admin/{$}", s.admin)
	s.mux.HandleFunc("/poll", s.poll)
	s.mux.HandleFunc("/shoutbox", s.shoutbox)
	s.mux.HandleFunc("/shoutbox/{$}", s.shoutbox)
	s.mux.HandleFunc("/shoutbox.php", s.shoutbox)
	s.mux.HandleFunc("/upload", s.upload)
	s.mux.HandleFunc("/upload/{$}", s.upload)
	s.mux.HandleFunc("GET /faq.php", s.faqPage)
	s.mux.HandleFunc("GET /donate.php", s.donatePage)
	s.mux.HandleFunc("GET /blog.php", s.blogPage)
	s.mux.HandleFunc("POST /blog.php", s.blogPage)
	s.mux.HandleFunc("GET /contact", s.contactPage)
	s.mux.HandleFunc("POST /contact", s.contactPage)
	// Edition pages live under the edition's own directory (/forever/, /tbc/, ...) with production's
	// URLs (/forever/realms, /forever/auctionhouse); a trailing slash works too.
	for _, e := range eds {
		d := "/" + e.Dir
		both := func(p string, h http.HandlerFunc) {
			s.mux.HandleFunc("GET "+d+p, h)
			s.mux.HandleFunc("GET "+d+p+"/{$}", h)
		}
		s.mux.HandleFunc("GET "+d+"/{$}", s.census)
		s.mux.HandleFunc("GET "+d+"/census.json", s.censusJSONFile)
		both("/combos", s.combos)
		both("/geography", s.geography)
		both("/realms", s.realms)
		both("/realms/{region}/{slug}", s.realms)
		both("/guilds", s.guildsIndex)
		both("/guilds/{id}", s.guildRosterPage)
		both("/character/{id}", s.character)
		both("/auctionhouse", s.auctionHouse)
		both("/professions", s.professions)
		both("/professions/{slug}", s.profession)
		if talentPages[e.Key] {
			both("/talents", s.talents)
			both("/gear", s.gear)
			for p, h := range s.profileRoutes(e) {
				both(p, h)
			}
		}
		both("/item/{id}", s.itemPage)
		if e.Key == "retail" || e.Key == "forever" {
			both("/skin-colors", s.skinColorsPage)
			both("/skin-colors/{race}", s.skinColorsPage)
			for _, f := range []string{"index.html", "detail.html"} {
				s.mux.HandleFunc("GET "+d+"/skin-colors/"+f, s.skinColorsPage)
				s.mux.HandleFunc("GET "+d+"/skin-colors/{race}/"+f, s.skinColorsPage)
			}
		}
		if d == "/forever" {
			both("/dungeons", s.dungeonsPage)
			both("/dungeons/{slug}", s.dungeonsPage)
			both("/dungeon/{slug}/{guide}", s.dungeonGuidePage)
			both("/npc", s.npcPage)
			both("/npc/{slug}", s.npcPage)
			both("/spell/{id}", s.spellPage)
			both("/combat-logs", s.combatLogsPage)
			both("/combat-logs/{class}", s.combatLogsPage)
		}
	}
	s.mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) { s.notFound(w, r) })
}

func (s *Server) Handler() http.Handler {
	return logRequests(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if s.limit != nil {
			r = r.WithContext(cache.WithPayer(r.Context(), requestPayer{s: s, r: r}))
		}
		w.Header().Set("X-Content-Type-Options", "nosniff") // index.php sends it on every response
		if s.icons != nil && strings.HasPrefix(r.URL.Path, "/assets/images/") {
			// nginx @wowicon: an icon we don't have goes to Wowhead's copy.
			if m := reWowIcon.FindStringSubmatch(r.URL.Path); m != nil {
				if _, err := fs.Stat(s.iconFS, strings.TrimPrefix(r.URL.Path, "/assets/images/")); err != nil {
					http.Redirect(w, r, "https://wow.zamimg.com/images/wow/icons/"+m[1]+"/"+m[2], http.StatusFound)
					return
				}
			}
			w.Header().Set("Cache-Control", "public, max-age=86400")
			s.icons.ServeHTTP(w, r)
			return
		}
		if s.compat(w, r) || s.sharedFile(w, r) {
			return
		}
		if s.public != nil && s.isPublicFile(r.URL.Path) {
			w.Header().Set("Cache-Control", "public, max-age=3600")
			s.public.ServeHTTP(w, r)
			return
		}
		if (r.Method == http.MethodGet || r.Method == http.MethodHead) && strings.HasSuffix(r.URL.Path, ".pane") && s.servePane(w, r) {
			return
		}
		if (r.Method == http.MethodGet || r.Method == http.MethodHead) && strings.HasSuffix(r.URL.Path, ".json") && strings.Contains(r.URL.Path, "/data/") && s.serveDataFile(w, r) {
			return
		}
		if markdownCopies && (r.Method == http.MethodGet || r.Method == http.MethodHead) {
			if strings.HasSuffix(r.URL.Path, ".md") {
				if t, ok := s.markdownTarget(r.Context(), r.URL.Path); ok {
					s.serveMarkdown(w, r, t, false)
					return
				}
			} else if negotiable(r.URL.Path) {
				w.Header().Set("Vary", "Accept")
				if prefersMarkdown(r.Header.Get("Accept")) {
					if t, ok := s.markdownTarget(r.Context(), markdownFor(r.URL.Path)); ok {
						s.serveMarkdown(w, r, t, true)
						return
					}
				}
			}
		}
		s.mux.ServeHTTP(w, r)
	}))
}

// isPublicFile reports whether the path names a static file of the PHP public folder.
// PHP sources there are never served.
func (s *Server) isPublicFile(p string) bool {
	ext := path.Ext(p)
	if ext == "" || ext == ".php" || strings.Contains(p, "..") {
		return false
	}
	st, err := os.Stat(filepath.Join(s.pubDir, filepath.FromSlash(strings.TrimPrefix(p, "/"))))
	return err == nil && !st.IsDir()
}

// skinPage is what layout.html draws around a page body.
type skinPage struct {
	Title, Description string
	Ed                 *store.Edition
	Eds                []store.Edition
	PageKey, Path      string
	Wide               bool
	Route              template.JS
	Script             template.HTML
	Body               any
	Head               template.HTML
	HeadTags           template.HTML // title, meta, canonical, Open Graph and analytics tags, as live's head_tags()
	start              time.Time
}

func (p *skinPage) IsEd(key string) bool { return p.Ed != nil && p.Ed.Key == key }

// Listed is the editions offered in the sidebar and picker; the Forever beta archive only on its own pages.
func (p *skinPage) Listed() []store.Edition {
	var out []store.Edition
	for _, e := range p.Eds {
		if e.Key == "classic-beta" && !p.IsEd(e.Key) {
			continue
		}
		out = append(out, e)
	}
	return out
}

func (p *skinPage) RealmsURL() string {
	if p.Ed != nil {
		return edURL(p.Ed, "realms")
	}
	return "/forever/realms"
}

func (p *skinPage) Elapsed() string { return fmt.Sprintf("%.4f", time.Since(p.start).Seconds()) }

// view describes one page render.
type view struct {
	tmpl, title, pageKey string
	ed                   *store.Edition
	body                 any
	script               string            // pagejs/<script>.js, with @@name@@ placeholders
	vars                 map[string]string // placeholder -> raw JS text
	desc                 string
	route                map[string]any // window.ROUTE, when the page needs more than edition and page
	head                 string         // extra <head> markup, before </head>
	seo                  seoMode        // which search and sharing tags the page carries
	canonical            string         // canonical path (default: the request path), seoOG and seoPlain only
	robots               string         // <meta name="robots"> content
	verify               bool           // Google site verification (the census-style edition pages)
	rawTitle             bool           // title written unescaped (race pages)
	ogNoDesc             bool           // no og:description (race and class pages)
	markdown             string         // path of the page's Markdown copy, announced as an alternate
}

// markdownCopies turns on the Markdown alternates once the .md copies (Markdown.php) are served.
const markdownCopies = true

type seoMode int

const (
	seoOG    seoMode = iota // seo_head(): title, description, canonical and Open Graph tags
	seoPlain                // title, description and canonical, no Open Graph
	seoNone                 // title and description only
	seoHome                 // the front page: one line, no Open Graph
)

const (
	analyticsTag = `<script defer src="https://s.wowcensus.io/script.js" data-website-id="15776ba3-1f50-4da9-98d7-59b2fc4066f9" data-domains="wowcensus.io"></script>`
	adsenseTag   = `<script async src="https://pagead2.googlesyndication.com/pagead/js/adsbygoogle.js?client=ca-pub-4396914692724371" crossorigin="anonymous"></script>`
	verifyTag    = `<meta name="google-site-verification" content="N0-ZNJyDo16jefYUGxfcAda_mKf7S2oATfRGWETdsHs">`
)

var phpEscaper = strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;", `"`, "&quot;")

// phpEsc is Census.php esc(): quotes and angle brackets, apostrophes left as they are.
func phpEsc(s string) string { return phpEscaper.Replace(s) }

// headTags is the head live's 2008 layout keeps from a page (Wow2008.php head_tags()):
// title, named meta tags, Open Graph tags, canonical and alternate links, then the analytics tag.
func headTags(v view, path string) string {
	title := phpEsc(v.title)
	if v.rawTitle {
		title = v.title
	}
	canon := v.canonical
	if canon == "" {
		canon = path
	}
	if v.seo == seoHome {
		return "<title>" + title + "</title>" + `<meta name="description" content="` + phpEsc(v.desc) + `">` +
			`<link rel="canonical" href="` + phpEsc(siteOrigin+canon) + `">` + analyticsTag
	}
	tags := []string{"<title>" + title + "</title>"}
	if v.verify {
		tags = append(tags, verifyTag)
	}
	if v.robots != "" {
		tags = append(tags, `<meta name="robots" content="`+phpEsc(v.robots)+`">`)
	}
	if v.desc != "" || v.seo == seoOG && !v.ogNoDesc {
		tags = append(tags, `<meta name="description" content="`+phpEsc(v.desc)+`">`)
	}
	if v.seo == seoOG {
		ogTitle := title
		tags = append(tags, `<meta property="og:type" content="website">`, `<meta property="og:site_name" content="WoWCensus">`,
			`<meta property="og:title" content="`+ogTitle+`">`)
		if !v.ogNoDesc {
			tags = append(tags, `<meta property="og:description" content="`+phpEsc(v.desc)+`">`)
		}
		tags = append(tags, `<meta property="og:url" content="`+phpEsc(siteOrigin+canon)+`">`)
	}
	if v.seo == seoOG || v.seo == seoPlain {
		tags = append(tags, `<link rel="canonical" href="`+phpEsc(siteOrigin+canon)+`">`)
	}
	if v.markdown != "" {
		tags = append(tags, `<link rel="alternate" type="text/markdown" href="`+phpEsc(v.markdown)+`">`)
	}
	return strings.Join(append(tags, analyticsTag), "\n")
}

func (s *Server) render(w http.ResponseWriter, r *http.Request, v view) {
	t, ok := s.pages[v.tmpl]
	if !ok {
		http.Error(w, "no template "+v.tmpl, http.StatusInternalServerError)
		return
	}
	eds, _ := s.editions(r.Context())
	route := v.route
	if route == nil {
		route = map[string]any{"page": v.pageKey}
		if v.ed != nil {
			route["edition"] = v.ed.Key
		}
	}
	p := &skinPage{Title: v.title, Description: v.desc, Ed: v.ed, Eds: eds, PageKey: v.pageKey, Path: r.URL.Path, Wide: v.tmpl != "home",
		Route: template.JS(jsData(route)), Body: v.body, Head: template.HTML(v.head), start: requestStart(r)}
	if !markdownCopies {
		v.markdown = ""
	}
	p.HeadTags = template.HTML(headTags(v, r.URL.Path))
	if v.markdown != "" {
		w.Header().Set("Link", "<"+v.markdown+`>; rel="alternate"; type="text/markdown"`)
	}
	if v.script != "" {
		js, err := pageJS.ReadFile("pagejs/" + v.script + ".js")
		if err != nil {
			http.Error(w, "no script "+v.script, http.StatusInternalServerError)
			return
		}
		text := string(js)
		for k, val := range v.vars {
			text = strings.ReplaceAll(text, "@@"+k+"@@", val)
		}
		p.Script = template.HTML(text)
	}
	var buf bytes.Buffer
	if err := t.Execute(&buf, p); err != nil {
		log.Printf("render %s: %v", v.tmpl, err)
		http.Error(w, "render error", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	setHTMLCache(w.Header())
	w.Write(buf.Bytes())
}

// setHTMLCache is index.php's text/html branch: browsers never cache a page, Cloudflare keeps it for
// the edge TTL (WC_EDGE_HTML_TTL or ML_EDGE_HTML_TTL seconds, 900 unless set; 0 turns edge caching off).
func setHTMLCache(h http.Header) {
	ttl := 900
	for _, k := range []string{"WC_EDGE_HTML_TTL", "ML_EDGE_HTML_TTL"} {
		if v := os.Getenv(k); v != "" {
			if n, err := strconv.Atoi(v); err == nil {
				ttl = max(0, n)
			}
			break
		}
	}
	h.Set("Cache-Control", "private, no-store")
	if ttl > 0 {
		h.Set("Cloudflare-CDN-Cache-Control", "public, max-age="+strconv.Itoa(ttl))
	} else {
		h.Set("Cloudflare-CDN-Cache-Control", "no-store")
	}
}

func (s *Server) notFound(w http.ResponseWriter, r *http.Request) {
	var ed *store.Edition
	if e, err := s.edition(r); err == nil {
		ed = &e
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusNotFound)
	s.render(w, r, view{tmpl: "notfound", title: "404 — MRGLGLGL! – WoWCensus", pageKey: "404", ed: ed, seo: seoNone, robots: "noindex"})
}

func (s *Server) fail(w http.ResponseWriter, r *http.Request, err error) {
	if errors.Is(err, store.ErrNotFound) {
		s.notFound(w, r)
		return
	}
	if errors.Is(err, cache.ErrBusy) {
		w.Header().Set("Retry-After", strconv.Itoa(cache.RetryAfter))
		w.Header().Set("Cache-Control", "no-store")
		http.Error(w, "busy, retry shortly", http.StatusServiceUnavailable)
		return
	}
	var limited *rateLimitError
	if errors.As(err, &limited) {
		tooMany(w, limited.retry)
		return
	}
	log.Printf("%s %s: %v", r.Method, r.URL.Path, err)
	http.Error(w, "internal error", http.StatusInternalServerError)
}

// cached runs load through the Redis cache and marks the response HIT or MISS.
func cached[T any](s *Server, w http.ResponseWriter, r *http.Request, key string, load func(context.Context) (T, error)) (T, error) {
	var v T
	var db atomic.Int64
	hit, err := cache.Get(r.Context(), s.cache, key, &v, func(ctx context.Context) (T, error) {
		t0 := time.Now()
		v, err := load(ctx)
		db.Store(time.Since(t0).Milliseconds())
		return v, err
	})
	if hit {
		w.Header().Add("X-Cache", "HIT "+key)
	} else {
		w.Header().Add("X-Cache", "MISS "+key)
		if ms := db.Load(); ms > 0 {
			w.Header().Add("X-DB-Ms", strconv.FormatInt(ms, 10))
		}
	}
	return v, err
}

func (s *Server) editions(ctx context.Context) ([]store.Edition, error) {
	var eds []store.Edition
	_, err := cache.Get(ctx, s.cache, "editions:v2", &eds, s.store.Editions)
	return eds, err
}

// apiEditions is the edition list wowcensus-warm reads before it requests each page.
func (s *Server) apiEditions(w http.ResponseWriter, r *http.Request) {
	eds, err := s.editions(r.Context())
	if err != nil {
		s.fail(w, r, err)
		return
	}
	out := make([]map[string]string, 0, len(eds))
	for _, e := range eds {
		out = append(out, map[string]string{
			"key": e.Key, "source": e.Key, "dir": e.Dir, "label": e.Label, "name": e.Nav,
		})
	}
	writeJSON(w, http.StatusOK, out)
}

// edition resolves the request's edition directory.
func (s *Server) edition(r *http.Request) (store.Edition, error) {
	eds, err := s.editions(r.Context())
	if err != nil {
		return store.Edition{}, err
	}
	for _, e := range eds {
		if e.Dir == editionDir(r) {
			return e, nil
		}
	}
	return store.Edition{}, store.ErrNotFound
}

type ctxKey struct{}

func requestStart(r *http.Request) time.Time {
	if t, ok := r.Context().Value(ctxKey{}).(time.Time); ok {
		return t
	}
	return time.Now()
}

type statusWriter struct {
	http.ResponseWriter
	code int
}

func (w *statusWriter) WriteHeader(c int) { w.code = c; w.ResponseWriter.WriteHeader(c) }

func logRequests(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		r = r.WithContext(context.WithValue(r.Context(), ctxKey{}, start))
		sw := &statusWriter{ResponseWriter: w, code: 200}
		h.ServeHTTP(sw, r)
		log.Printf("%d %-6s %-50s %6.1fms %s", sw.code, r.Method, r.URL.RequestURI(),
			float64(time.Since(start).Microseconds())/1000, strings.Join(w.Header().Values("X-Cache"), ", "))
	})
}

// editionDir is the edition directory of the request: /<dir>/... or /api/<dir>/...
func editionDir(r *http.Request) string {
	parts := strings.Split(strings.TrimPrefix(r.URL.Path, "/"), "/")
	if parts[0] == "api" && len(parts) > 1 {
		return parts[1]
	}
	return parts[0]
}
