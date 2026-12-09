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
	"strings"
	"time"

	"wowcensus.io/go-site/internal/cache"
	"wowcensus.io/go-site/internal/store"
)

//go:embed templates/*.html
var templateFS embed.FS

//go:embed pagejs/*.js
var pageJS embed.FS

type Options struct {
	PublicDir string // the PHP site's public/ folder (/wow2008/ assets, favicons, murloc-404.webp)
	IconDir   string // served at /assets/images/
}

type Server struct {
	store  *store.Store
	cache  *cache.Cache
	pages  map[string]*template.Template
	mux    *http.ServeMux
	public http.Handler // files of the PHP public folder, dispatched before mux
	icons  http.Handler
	pubDir string
}

func New(st *store.Store, c *cache.Cache, o Options) (*Server, error) {
	s := &Server{store: st, cache: c, pages: map[string]*template.Template{}, mux: http.NewServeMux(), pubDir: o.PublicDir}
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
	}
	eds, err := st.Editions(context.Background())
	if err != nil {
		return nil, err
	}
	s.routes(eds)
	return s, nil
}

func (s *Server) routes(eds []store.Edition) {
	s.mux.HandleFunc("GET /{$}", s.home)
	s.mux.HandleFunc("GET /healthz", s.health)
	s.mux.HandleFunc("GET /last-scans.json", s.lastScans)
	s.mux.HandleFunc("POST /admin/cache/flush", s.flush)
	s.mux.HandleFunc("GET /poll", s.poll)
	s.mux.HandleFunc("POST /poll", s.poll)
	s.mux.HandleFunc("GET /shoutbox", s.shoutbox)
	s.mux.HandleFunc("GET /shoutbox/{$}", s.shoutbox)
	s.mux.HandleFunc("GET /item/{id}", s.item)
	s.mux.HandleFunc("GET /item/{id}/{$}", s.item)
	s.mux.HandleFunc("GET /items/{$}", s.itemSearch)
	s.mux.HandleFunc("GET /realms", s.redirectFirst("realms"))
	s.mux.HandleFunc("GET /auctionhouse", s.redirectFirst("auctionhouse"))
	s.mux.HandleFunc("GET /api/editions", s.apiEditions)
	s.mux.HandleFunc("GET /api/item/{id}", s.apiItem)
	// Edition pages live under the edition's own directory (/forever/, /tbc/, ...) with production's
	// URLs (/forever/realms, /forever/auctionhouse); a trailing slash works too.
	for _, e := range eds {
		d := "/" + e.Dir
		both := func(p string, h http.HandlerFunc) {
			s.mux.HandleFunc("GET "+d+p, h)
			s.mux.HandleFunc("GET "+d+p+"/{$}", h)
		}
		s.mux.HandleFunc("GET "+d+"/{$}", s.census)
		both("/realms", s.realms)
		both("/realms/{region}/{slug}", s.realms)
		both("/guilds", s.guilds)
		both("/guild/{region}/{realm}/{guild}", s.guild)
		both("/characters", s.characterSearch)
		both("/character/{id}", s.character)
		both("/auctionhouse", s.auctionHouse)
		both("/item/{id}", s.item)
		s.mux.HandleFunc("GET /api"+d+"/census", s.apiCensus)
	}
	s.mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) { s.notFound(w, r) })
}

func (s *Server) Handler() http.Handler {
	return logRequests(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if s.icons != nil && strings.HasPrefix(r.URL.Path, "/assets/images/") {
			w.Header().Set("Cache-Control", "public, max-age=86400")
			s.icons.ServeHTTP(w, r)
			return
		}
		if s.public != nil && s.isPublicFile(r.URL.Path) {
			w.Header().Set("Cache-Control", "public, max-age=3600")
			s.public.ServeHTTP(w, r)
			return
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
	return "/realms"
}

func (p *skinPage) Elapsed() string { return fmt.Sprintf("%.4f", time.Since(p.start).Seconds()) }

// view describes one page render.
type view struct {
	tmpl, title, pageKey string
	ed                   *store.Edition
	body                 any
	script               string            // pagejs/<script>.js, with @@name@@ placeholders
	vars                 map[string]string // placeholder -> raw JS text
}

func (s *Server) render(w http.ResponseWriter, r *http.Request, v view) {
	t, ok := s.pages[v.tmpl]
	if !ok {
		http.Error(w, "no template "+v.tmpl, http.StatusInternalServerError)
		return
	}
	eds, _ := s.editions(r.Context())
	route := map[string]any{"page": v.pageKey}
	if v.ed != nil {
		route["edition"] = v.ed.Key
	}
	p := &skinPage{Title: v.title, Ed: v.ed, Eds: eds, PageKey: v.pageKey, Path: r.URL.Path, Wide: v.tmpl != "home",
		Route: template.JS(jsData(route)), Body: v.body, start: requestStart(r)}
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
	w.Write(buf.Bytes())
}

func (s *Server) notFound(w http.ResponseWriter, r *http.Request) {
	var ed *store.Edition
	if e, err := s.edition(r); err == nil {
		ed = &e
	}
	w.WriteHeader(http.StatusNotFound)
	s.render(w, r, view{tmpl: "notfound", title: "Page Not Found – WoWCensus", pageKey: "404", ed: ed})
}

func (s *Server) fail(w http.ResponseWriter, r *http.Request, err error) {
	if errors.Is(err, store.ErrNotFound) {
		s.notFound(w, r)
		return
	}
	log.Printf("%s %s: %v", r.Method, r.URL.Path, err)
	http.Error(w, "internal error", http.StatusInternalServerError)
}

// redirectFirst sends the edition-less /realms and /auctionhouse to the first edition's page.
func (s *Server) redirectFirst(page string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		eds, err := s.editions(r.Context())
		if err != nil || len(eds) == 0 {
			s.fail(w, r, err)
			return
		}
		http.Redirect(w, r, "/"+eds[0].Dir+"/"+page, http.StatusFound)
	}
}

// cached runs load through the Redis cache and marks the response HIT or MISS.
func cached[T any](s *Server, w http.ResponseWriter, r *http.Request, key string, load func(context.Context) (T, error)) (T, error) {
	var v T
	hit, err := cache.Get(r.Context(), s.cache, key, &v, load)
	if hit {
		w.Header().Add("X-Cache", "HIT "+key)
	} else {
		w.Header().Add("X-Cache", "MISS "+key)
	}
	return v, err
}

func (s *Server) editions(ctx context.Context) ([]store.Edition, error) {
	var eds []store.Edition
	_, err := cache.Get(ctx, s.cache, "editions:v2", &eds, s.store.Editions)
	return eds, err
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
