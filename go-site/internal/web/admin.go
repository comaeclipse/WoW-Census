package web

import (
	"errors"

	"context"
	"encoding/json"
	"fmt"
	"github.com/jackc/pgx/v5/pgconn"
	"log"
	"math"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"wowcensus.io/go-site/internal/store"
)

// admin.php: the password-protected portal (collection history, /who heatmap, shoutbox moderation, cache stats).

const (
	adminIdle       = 43200
	adminModelFresh = 900
	collectionDays  = 30
	adminShoutPage  = 100
)

var adminShoutTimeouts = []struct {
	key  string
	secs int64
}{{"1h", 3600}, {"24h", 86400}, {"7d", 604800}}

func csH(s string) string { return blogEsc(s) }

// ---- the activity model (collection_activity_model), kept in memory and rebuilt when stale

type adminModel struct {
	generatedAt int64
	rows        []store.ActivityRow
	peaks       []store.SweepPeak
	whoHours    []store.WhoHourRow
}

var adminModelState struct {
	sync.Mutex
	model *adminModel
	done  chan struct{} // non-nil while a build runs; closed when it ends
	err   error         // the last build's error
}

// startAdminBuild starts one background build unless one is running, and returns a channel closed when
// that build ends. Builds never use a request's context, so a closed browser tab can't cancel them.
func (s *Server) startAdminBuild() <-chan struct{} {
	adminModelState.Lock()
	defer adminModelState.Unlock()
	if adminModelState.done != nil {
		return adminModelState.done
	}
	done := make(chan struct{})
	adminModelState.done = done
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		defer cancel()
		t0 := time.Now()
		_, err := s.buildAdminModel(ctx)
		if err != nil {
			log.Printf("admin model build: %v", err)
		} else {
			log.Printf("admin model built in %d ms", time.Since(t0).Milliseconds())
		}
		adminModelState.Lock()
		adminModelState.err = err
		adminModelState.done = nil
		adminModelState.Unlock()
		close(done)
	}()
	return done
}

// keepAdminModelWarm builds the model at startup and again every 10 minutes, so it never goes past
// adminModelFresh and no admin page view waits on PostgreSQL.
func (s *Server) keepAdminModelWarm() {
	for {
		<-s.startAdminBuild()
		time.Sleep((adminModelFresh - 300) * time.Second)
	}
}

var sharedRetailRealms = sync.OnceValue(func() string {
	var raw map[string][]struct {
		Realms []struct {
			Name string `json:"name"`
		} `json:"realms"`
	}
	_ = json.Unmarshal(retailConnectedJSON, &raw)
	eu := map[string]bool{}
	for _, g := range raw["eu"] {
		for _, r := range g.Realms {
			eu[r.Name] = true
		}
	}
	seen := map[string]bool{}
	names := []string{}
	for _, g := range raw["us"] {
		for _, r := range g.Realms {
			if eu[r.Name] && !seen[r.Name] {
				seen[r.Name] = true
				names = append(names, r.Name)
			}
		}
	}
	b, _ := json.Marshal(names)
	return string(b)
})

var pensacola = func() *time.Location {
	l, err := time.LoadLocation("America/Chicago")
	if err != nil {
		return time.UTC
	}
	return l
}()

func zoneLoc(name string) *time.Location {
	l, err := time.LoadLocation(name)
	if err != nil {
		return time.UTC
	}
	return l
}

// buildAdminModel reads the model, retrying when the replica cancels a query for a recovery conflict.
func (s *Server) buildAdminModel(ctx context.Context) (*adminModel, error) {
	var err error
	for try := 0; try < 3; try++ {
		var m *adminModel
		if m, err = s.readAdminModel(ctx); err == nil || !recoveryConflict(err) {
			return m, err
		}
		log.Printf("admin model: replica recovery conflict, retrying")
	}
	return nil, err
}

func recoveryConflict(err error) bool {
	var pe *pgconn.PgError
	return errors.As(err, &pe) && pe.Code == "40001"
}

func (s *Server) readAdminModel(ctx context.Context) (*adminModel, error) {
	now := time.Now()
	today := time.Date(now.UTC().Year(), now.UTC().Month(), now.UTC().Day(), 0, 0, 0, 0, time.UTC)
	cutoff := today.Unix() - (collectionDays-1)*86400
	shared := sharedRetailRealms()
	m := &adminModel{generatedAt: now.Unix()}
	var err error
	if m.rows, err = s.store.CollectionActivity(ctx, cutoff, shared); err != nil {
		return nil, err
	}
	if m.peaks, err = s.store.SweepPeaks(ctx, cutoff, shared); err != nil {
		return nil, err
	}
	lt := now.In(pensacola)
	start := time.Date(lt.Year(), lt.Month(), lt.Day(), 0, 0, 0, 0, pensacola).AddDate(0, 0, -31)
	if m.whoHours, err = s.store.WhoHours(ctx, start.Unix(), shared); err != nil {
		return nil, err
	}
	adminModelState.Lock()
	adminModelState.model = m
	adminModelState.Unlock()
	return m, nil
}

// ---- sessions: the shared form-session table, scope "admin"; flash messages in memory

var adminFlash = struct {
	sync.Mutex
	m map[string]string
}{m: map[string]string{}}

func takeFlash(id string) string {
	adminFlash.Lock()
	defer adminFlash.Unlock()
	f := adminFlash.m[id]
	delete(adminFlash.m, id)
	return f
}

func setFlash(id, msg string) {
	adminFlash.Lock()
	adminFlash.m[id] = msg
	adminFlash.Unlock()
}

func adminLoginPage(title, body string) string {
	return `<!doctype html><html lang="en"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1">` +
		`<meta name="robots" content="noindex,nofollow"><title>` + csH(title) + `</title><style>` + adminLoginCSS + `</style></head><body>` + body + `</body></html>`
}

var reAdminReturn = regexp.MustCompile(`^/admin/\?view=shoutbox(&[^\s#]*)?$`)
var rePosterHash = regexp.MustCompile(`^[0-9a-f]{64}$`)

func (s *Server) admin(w http.ResponseWriter, r *http.Request) {
	h := w.Header()
	h.Set("Cache-Control", "private, no-store")
	h.Set("Cloudflare-CDN-Cache-Control", "no-store")
	h.Set("X-Accel-Expires", "0")
	h.Set("X-Robots-Tag", "noindex, nofollow")
	h.Set("X-Frame-Options", "DENY")
	h.Set("Referrer-Policy", "no-referrer")
	hash := passwordHash("ADMIN_PASSWORD_HASH")
	if hash == "" {
		h.Set("Content-Type", "text/plain; charset=utf-8")
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte("Not found\n"))
		return
	}
	if r.URL.Path == "/admin" {
		http.Redirect(w, r, "/admin/", http.StatusMovedPermanently)
		return
	}
	ctx := r.Context()
	sess := s.session(w, r, "admin", "/admin/")
	now := time.Now().Unix()
	authed := sess.Answer == "auth" && now-sess.Issued < adminIdle
	if !authed && sess.Answer != "" {
		sess.Answer, sess.Issued, sess.CSRF = "", 0, ""
	}
	if sess.CSRF == "" {
		sess.CSRF = randHex(24)
		s.saveSession(ctx, sess)
	}
	h.Set("Content-Type", "text/html; charset=utf-8")
	if r.Method == http.MethodPost {
		r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
		_ = r.ParseForm()
	}
	csrfOK := sameString(sess.CSRF, r.PostFormValue("csrf"))
	action := r.PostFormValue("action")
	errMsg, status := "", http.StatusOK
	if r.Method == http.MethodPost {
		switch {
		case !csrfOK:
			errMsg = "Your session expired. Try again."
		case action == "logout":
			old := sess.id
			_ = s.store.SaveSession(ctx, old, "admin", store.FormSession{})
			http.SetCookie(w, &http.Cookie{Name: "wcs_admin", Value: "", Path: "/admin/", MaxAge: -1})
			http.Redirect(w, r, "/admin/", http.StatusSeeOther)
			return
		case action == "login":
			ip := visitorIP(r)
			if logins.blocked(ip) {
				status, errMsg = http.StatusTooManyRequests, "Too many attempts. Try again in a few minutes."
			} else if checkPassword(hash, r.PostFormValue("password")) {
				logins.clear(ip)
				old := sess.id
				sess.id = randHex(24)
				sess.Answer, sess.Issued, sess.CSRF = "auth", now, randHex(24)
				s.saveSession(ctx, sess)
				_ = s.store.SaveSession(ctx, old, "admin", store.FormSession{})
				http.SetCookie(w, &http.Cookie{Name: "wcs_admin", Value: sess.id, Path: "/admin/", HttpOnly: true,
					Secure: r.TLS != nil || strings.Contains(r.Header.Get("CF-Visitor"), `"https"`), SameSite: http.SameSiteStrictMode})
				http.Redirect(w, r, "/admin/", http.StatusSeeOther)
				return
			} else {
				logins.fail(ip)
				time.Sleep(time.Duration(400+time.Now().UnixNano()%500) * time.Millisecond)
				status, errMsg = http.StatusUnauthorized, "Wrong password."
			}
		}
	}
	if !authed {
		body := `<form method="post" action="/admin/"><h1>WoWCensus admin</h1>`
		if errMsg != "" {
			body += `<p class="error" role="alert">` + csH(errMsg) + `</p>`
		}
		body += `<input type="hidden" name="action" value="login"><input type="hidden" name="csrf" value="` + csH(sess.CSRF) + `">` +
			`<label for="password">Password</label><input id="password" name="password" type="password" autocomplete="current-password" required autofocus>` +
			`<button type="submit">Sign in</button></form>`
		w.WriteHeader(status)
		_, _ = w.Write([]byte(adminLoginPage("Admin sign in · WoWCensus", body)))
		return
	}
	sess.Issued = now
	s.saveSession(ctx, sess)
	csrf := sess.CSRF
	chrome := `<div class="chrome"><a class="back" href="/">← WoWCensus</a>` +
		`<form method="post" action="/admin/"><input type="hidden" name="action" value="logout">` +
		`<input type="hidden" name="csrf" value="` + csH(csrf) + `"><button type="submit">Sign out</button></form></div>`
	shoutLink := `<a href="/admin/?view=shoutbox">Shoutbox</a><a href="/admin/?view=cache">Cache stats</a>`
	q := r.URL.Query()

	if r.Method == http.MethodPost && (strings.HasPrefix(action, "shout-") || strings.HasPrefix(action, "poster-")) {
		ret := r.PostFormValue("return")
		if !reAdminReturn.MatchString(ret) {
			ret = "/admin/?view=shoutbox"
		}
		msg := "Your session expired. Try again."
		if csrfOK {
			var err error
			if msg, err = s.adminShoutAction(ctx, action, r); err != nil {
				log.Printf("admin shoutbox: %v", err)
				msg = "That did not work: the shoutbox database is unavailable."
			}
		}
		setFlash(sess.id, msg)
		http.Redirect(w, r, ret, http.StatusSeeOther)
		return
	}
	if r.Method == http.MethodPost && strings.HasPrefix(action, "cache-") {
		msg := "Your session expired. Try again."
		if csrfOK {
			msg = "Unknown action."
			if action == "cache-flush" {
				n, err := s.cache.Flush(ctx)
				if err != nil {
					msg = "Flush failed: " + err.Error()
				} else {
					msg = fmt.Sprintf("Dropped %s cached entries.", commas(int64(n)))
				}
			}
		}
		setFlash(sess.id, msg)
		http.Redirect(w, r, "/admin/?view=cache", http.StatusSeeOther)
		return
	}
	switch q.Get("view") {
	case "cache":
		nav := chrome + `<nav class="view-nav" aria-label="Admin view">` +
			`<a href="/admin/">Daily history</a><a href="/admin/?view=who-hours">/who time heatmap</a>` +
			`<a href="/admin/?view=shoutbox">Shoutbox</a><a href="/admin/?view=cache" aria-current="page">Cache stats</a></nav>`
		_, _ = w.Write([]byte(s.renderAdminCache(ctx, nav, csrf, takeFlash(sess.id))))
		return
	case "shoutbox":
		nav := chrome + `<nav class="view-nav" aria-label="Admin view">` +
			`<a href="/admin/">Daily history</a><a href="/admin/?view=who-hours">/who time heatmap</a>` +
			`<a href="/admin/?view=shoutbox" aria-current="page">Shoutbox</a><a href="/admin/?view=cache">Cache stats</a></nav>`
		page, err := s.renderAdminShoutbox(ctx, r, nav, csrf, takeFlash(sess.id))
		if err != nil {
			log.Printf("admin shoutbox: %v", err)
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = w.Write([]byte("The shoutbox database is unavailable."))
			return
		}
		_, _ = w.Write([]byte(page))
		return
	}

	started := time.Now()
	_, refresh := q["refresh"]
	adminModelState.Lock()
	snap := adminModelState.model
	adminModelState.Unlock()
	source := "memory"
	if refresh || snap == nil {
		source = "PostgreSQL"
		done := s.startAdminBuild()
		if refresh && snap != nil {
			// An in-flight build may have started before the click; wait for one that starts after it.
			<-done
			done = s.startAdminBuild()
		}
		select {
		case <-done:
		case <-ctx.Done():
			return
		}
		adminModelState.Lock()
		var err error
		snap, err = adminModelState.model, adminModelState.err
		adminModelState.Unlock()
		if snap == nil || (refresh && err != nil) {
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte("Collection status could not be read from the database."))
			return
		}
	}
	if refresh {
		q.Del("refresh")
		to := "/admin/"
		if len(q) > 0 {
			to += "?" + q.Encode()
		}
		http.Redirect(w, r, to, http.StatusSeeOther)
		return
	}
	loadMs := time.Since(started).Milliseconds()
	h.Set("Server-Timing", fmt.Sprintf(`model;desc="%s";dur=%d`, source, loadMs))
	age := max(0, now-snap.generatedAt)
	note := "Read from PostgreSQL just now"
	if age >= 60 {
		note = fmt.Sprintf("Cached %d min ago", age/60)
	}
	note += " (data loaded from " + source + " in " + commas(loadMs) + " ms)"
	if age >= adminModelFresh {
		note += "; refreshing in the background, reload in a few seconds."
	} else {
		note += "."
	}
	rq := r.URL.Query()
	rq.Set("refresh", "1")
	shoutLink += `<a href="/admin/?` + csH(phpQuery(rq)) + `">Refresh data</a>`
	region := q.Get("region")
	if region == "" {
		region = "both"
	}
	if q.Get("view") == "who-hours" {
		_, _ = w.Write([]byte(renderCollectionHeatmapPage(snap, region, q.Get("time"), q.Get("sort"), "/admin/", chrome, note, shoutLink)))
	} else {
		nav := chrome + `<nav class="view-nav" aria-label="Activity view">` +
			`<a href="/admin/?region=` + phpRawURLEncode(region) + `" aria-current="page">Daily history</a>` +
			`<a href="/admin/?view=who-hours&amp;region=` + phpRawURLEncode(region) + `">/who time heatmap</a>` + shoutLink + `</nav>`
		_, _ = w.Write([]byte(renderCollectionStats(snap, region, q.Get("sort"), "/admin/", nav, note)))
	}
	if age >= adminModelFresh {
		s.startAdminBuild()
	}
}

// phpQuery is http_build_query() of a URL's query: keys in their order, spaces as "+".
func phpQuery(v url.Values) string { return v.Encode() }

// ---- the collection history page (render_collection_stats)

var csRegionChoices = [][2]string{{"both", "All regions"}, {"us", "US"}, {"eu", "EU"}, {"other", "Other / unknown"}}
var csSortChoices = [][2]string{{"name", "Realm"}, {"population", "Observed population"}, {"commands", "/who per sweep"}}
var csEditionNames = [][2]string{{"forever", "WoW: Forever"}, {"classic-beta", "WoW: Forever (Beta)"}, {"retail", "Retail"},
	{"classic-progression", "TBC Anniversary"}, {"classic", "Classic Era"}, {"mop-classic", "MoP Classic"},
	{"sod", "Season of Discovery"}, {"hardcore", "Hardcore"}}

func choiceOK(list [][2]string, k string) bool {
	for _, c := range list {
		if c[0] == k {
			return true
		}
	}
	return false
}

func csVisibleRegions(region string) map[string]bool {
	switch region {
	case "us":
		return map[string]bool{"us": true}
	case "eu":
		return map[string]bool{"eu": true}
	case "other":
		return map[string]bool{"kr": true, "tw": true, "cn": true, "unknown": true}
	}
	return map[string]bool{"us": true, "eu": true, "kr": true, "tw": true, "cn": true, "unknown": true}
}

func csRegionLabel(region string) string {
	if region == "unknown" {
		return "Unknown"
	}
	return strings.ToUpper(region)
}

var (
	reCsPrefix  = regexp.MustCompile(`^realm:(?:(?:eu|us|kr|tw|cn):[^:]+:)?`)
	reCsFaction = regexp.MustCompile(`-(?:Alliance|Horde)$`)
	reCsForever = regexp.MustCompile(`(?i)^CAMWOW\s+(?:US|EU|KR|TW|AU)\d*\s+(?:Realm|서버)\s+\d+\s+(RP PvP|PvP|PvE|RP)$`)
	reCsCamwow  = regexp.MustCompile(`(?i)^CAMWOW\s+`)
	reCsFacTail = regexp.MustCompile(`-(Alliance|Horde)$`)
)

func csRealmName(game, edition string) string {
	name := reCsPrefix.ReplaceAllString(game, "")
	name = reCsFaction.ReplaceAllString(name, "")
	if edition == "forever" {
		if m := reCsForever.FindStringSubmatch(name); m != nil {
			switch strings.ToLower(m[1]) {
			case "rp pvp":
				return "RP-PvP"
			case "pve":
				return "PvE"
			case "pvp":
				return "PvP"
			}
			return "RP"
		}
	}
	if edition == "forever" || edition == "classic-beta" {
		return replaceFirst(reCsCamwow, name, "")
	}
	return name
}

func csRealmFaction(game string) string {
	if m := reCsFacTail.FindStringSubmatch(game); m != nil {
		return strings.ToLower(m[1])
	}
	return "unknown"
}

type csRealm struct {
	region, realm string
	days          map[string]map[string]int64
	hasPeak       bool
	peakChars     int64
	peakQueries   int64
}

func renderCollectionStats(snap *adminModel, region, sortKey, self, chrome, note string) string {
	if !choiceOK(csRegionChoices, region) {
		region = "both"
	}
	if !choiceOK(csSortChoices, sortKey) {
		sortKey = "name"
	}
	visible := csVisibleRegions(region)
	gen := time.Unix(snap.generatedAt, 0).UTC()
	end := time.Date(gen.Year(), gen.Month(), gen.Day(), 0, 0, 0, 0, time.UTC)
	var days []string
	for i := collectionDays - 1; i >= 0; i-- {
		days = append(days, end.AddDate(0, 0, -i).Format("2006-01-02"))
	}
	names := map[string]bool{}
	for _, e := range csEditionNames {
		names[e[0]] = true
	}
	groups := map[string]map[string]*csRealm{}
	order := map[string][]string{}
	realmOf := func(ed, key, region, name string) *csRealm {
		if groups[ed] == nil {
			groups[ed] = map[string]*csRealm{}
		}
		g := groups[ed][key]
		if g == nil {
			g = &csRealm{days: map[string]map[string]int64{}}
			groups[ed][key] = g
			order[ed] = append(order[ed], key)
		}
		g.region, g.realm = region, name
		return g
	}
	for _, row := range snap.rows {
		if !names[row.SourceGame] || !visible[row.Region] {
			continue
		}
		name := csRealmName(row.Game, row.SourceGame)
		g := realmOf(row.SourceGame, row.Region+"|"+name, row.Region, name)
		if g.days[row.Day] == nil {
			g.days[row.Day] = map[string]int64{}
		}
		g.days[row.Day][row.Kind] += row.Total
	}
	type peak struct{ chars, queries int64 }
	foreverPeaks := map[string]map[string]*peak{}
	var foreverOrder []string
	for _, row := range snap.peaks {
		if !names[row.SourceGame] || !visible[row.Region] {
			continue
		}
		name := csRealmName(row.Game, row.SourceGame)
		key := row.Region + "|" + name
		g := realmOf(row.SourceGame, key, row.Region, name)
		if row.SourceGame == "forever" {
			fac := csRealmFaction(row.Game)
			if foreverPeaks[key] == nil {
				foreverPeaks[key] = map[string]*peak{}
				foreverOrder = append(foreverOrder, key)
			}
			if p := foreverPeaks[key][fac]; p == nil || row.Characters > p.chars {
				foreverPeaks[key][fac] = &peak{row.Characters, row.Queries}
			}
		} else {
			g.hasPeak = true
			g.peakChars += row.Characters
			g.peakQueries += row.Queries
		}
	}
	for _, key := range foreverOrder {
		g := groups["forever"][key]
		g.hasPeak, g.peakChars, g.peakQueries = true, 0, 0
		for _, p := range foreverPeaks[key] {
			g.peakChars += p.chars
			g.peakQueries += p.queries
		}
	}
	sortQuery := ""
	if sortKey != "name" {
		sortQuery = "&amp;sort=" + csH(sortKey)
	}
	var b strings.Builder
	b.WriteString(`<!doctype html>
<html lang="en"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1">
<meta name="robots" content="noindex,nofollow">
<title>Collection status · MarketLens</title>
<style>
` + adminStatsCSS + `
</style></head><body>
` + chrome + `
<p class="eyebrow">Collection activity</p><h1>Realm collection history</h1>
<p class="intro">A 30-day view of recorded auction house scans and /who commands by realm. Each column is one UTC day. Unknown means the saved scan did not identify its region.</p>
<div class="toolbar"><nav class="regions" aria-label="Collection region">
`)
	for _, c := range csRegionChoices {
		cur := ""
		if region == c[0] {
			cur = ` aria-current="page"`
		}
		b.WriteString(`<a href="` + csH(self) + `?region=` + csH(c[0]) + sortQuery + `"` + cur + `>` + csH(c[1]) + "</a>\n")
	}
	b.WriteString(`</nav>
<nav class="regions" aria-label="Sort realms">`)
	for _, c := range csSortChoices {
		sq := ""
		if c[0] != "name" {
			sq = "&amp;sort=" + csH(c[0])
		}
		cur := ""
		if sortKey == c[0] {
			cur = ` aria-current="page"`
		}
		b.WriteString(`<a href="` + csH(self) + `?region=` + csH(region) + sq + `"` + cur + `>` + csH(c[1]) + "</a>\n")
	}
	b.WriteString(`</nav>
<div class="legend"><span><i class="swatch"></i> AH scans</span><span><i class="swatch alliance"></i> Alliance /who</span><span><i class="swatch horde"></i> Horde /who</span></div></div>
`)
	var realmCount, ahTotal, whoTotal int64
	for _, e := range csEditionNames {
		for _, k := range order[e[0]] {
			realmCount++
			for _, c := range groups[e[0]][k].days {
				ahTotal += c["ah"]
				whoTotal += c["alliance"] + c["horde"] + c["unknown"]
			}
		}
	}
	b.WriteString(`<div class="summary-strip"><div><strong>` + commas(realmCount) + `</strong><small>realms / groups with activity</small></div><div><strong>` +
		commas(ahTotal) + `</strong><small>AH scans</small></div><div><strong>` + commas(whoTotal) + "</strong><small>/who commands</small></div></div>\n")
	regionIdx := map[string]int{"us": 0, "eu": 1, "kr": 2}
	typeIdx := map[string]int{"PvE": 0, "PvP": 1, "RP": 2, "RP-PvP": 3}
	idx := func(m map[string]int, k string) int {
		if v, ok := m[k]; ok {
			return v
		}
		return 9
	}
	for _, e := range csEditionNames {
		ed, name := e[0], e[1]
		var realms []*csRealm
		for _, k := range order[ed] {
			realms = append(realms, groups[ed][k])
		}
		byName := func(a, c *csRealm) int {
			if ed == "forever" {
				if x, y := idx(regionIdx, a.region), idx(regionIdx, c.region); x != y {
					return x - y
				}
				if x, y := idx(typeIdx, a.realm), idx(typeIdx, c.realm); x != y {
					return x - y
				}
				return strings.Compare(a.realm, c.realm)
			}
			if a.region != c.region {
				return strings.Compare(a.region, c.region)
			}
			return strings.Compare(a.realm, c.realm)
		}
		metric := func(x *csRealm) (bool, int64) {
			switch sortKey {
			case "population":
				return x.hasPeak, x.peakChars
			case "commands":
				return x.hasPeak, x.peakQueries
			}
			return false, 0
		}
		sort.SliceStable(realms, func(i, j int) bool {
			a, c := realms[i], realms[j]
			if sortKey != "name" {
				ha, va := metric(a)
				hc, vc := metric(c)
				if ha != hc {
					return ha
				}
				if va != vc {
					return va > vc
				}
			}
			return byName(a, c) < 0
		})
		active := map[string]bool{}
		for _, x := range realms {
			for d := range x.days {
				active[d] = true
			}
		}
		kind := "realms"
		if ed == "forever" {
			kind = "region/type groups"
		}
		b.WriteString(`<details class="edition"><summary><span class="chevron" aria-hidden="true">▶</span><span class="edition-name">` + csH(name) +
			`</span><span class="edition-meta">` + strconv.Itoa(len(realms)) + ` ` + kind + ` · ` + strconv.Itoa(len(active)) + " active days</span></summary>\n" +
			`<div class="history-wrap"><div class="history">` + "\n")
		if len(realms) == 0 {
			b.WriteString(`<div class="empty">No recorded scans in this 30-day window.</div>`)
		} else {
			head := "Region · realm"
			if ed == "forever" {
				head = "Region · type"
			}
			b.WriteString(`<div class="history-head"><span>` + head + `</span><span>Daily activity</span><span style="text-align:right">30-day total</span><span style="text-align:right">Peak sweep</span></div>` + "\n")
			for _, x := range realms {
				var rAh, rWho int64
				for _, c := range x.days {
					rAh += c["ah"]
					rWho += c["alliance"] + c["horde"] + c["unknown"]
				}
				b.WriteString(`<div class="realm-row"><div class="realm-name" title="` + csH(csRegionLabel(x.region)+" · "+x.realm) + `"><small>` +
					csH(csRegionLabel(x.region)) + `</small>` + csH(x.realm) + "</div>\n" +
					`<div class="track" role="group" aria-label="` + csH(x.realm) + ` daily scan activity">` + "\n")
				for _, day := range days {
					c := x.days[day]
					ah, al, ho, un := c["ah"], c["alliance"], c["horde"], c["unknown"]
					total := ah + al + ho + un
					height := 0.0
					if total > 0 {
						height = math.Min(100, 25+18*math.Log(1+float64(total)))
					}
					label := fmt.Sprintf("%s: %d AH scans, %d Alliance /who, %d Horde /who", day, ah, al, ho)
					if un > 0 {
						label += fmt.Sprintf(", %d unclassified /who", un)
					}
					cls := "day"
					if total > 0 {
						cls += " active"
					}
					b.WriteString(`<div class="` + cls + `" title="` + csH(label) + `" aria-label="` + csH(label) + `">` + "\n")
					for _, seg := range []struct {
						k string
						n int64
					}{{"unknown", un}, {"horde", ho}, {"alliance", al}, {"ah", ah}} {
						if seg.n > 0 {
							b.WriteString(`<span class="segment ` + seg.k + `" style="height:` + phpFloat(phpRound(height*float64(seg.n)/float64(total), 1)) + `%"></span>` + "\n")
						}
					}
					b.WriteString("</div>")
				}
				b.WriteString(`</div><div class="totals">` + commas(rAh) + ` AH · ` + commas(rWho) + ` who</div><div class="totals peak"`)
				if x.hasPeak {
					b.WriteString(` title="Largest sweep per faction in 30 days, Alliance + Horde"><strong>` + commas(x.peakChars) + `</strong> seen<br>` + commas(x.peakQueries) + ` /who`)
				} else {
					b.WriteString(`>—`)
				}
				b.WriteString("</div></div>\n")
			}
			day := func(i int) string {
				t, _ := time.Parse("2006-01-02", days[i])
				return t.Format("Jan 2")
			}
			b.WriteString(`<div class="history-head" style="padding-top:12px;padding-bottom:0"><span></span><div class="axis"><span>` + day(0) + `</span><span>` + day(14) +
				`</span><span>` + day(29) + "</span></div><span></span><span></span></div>\n")
		}
		b.WriteString("</div></div></details>\n")
	}
	b.WriteString(`<p class="note">Updated ` + csH(gen.Format("Jan 2, 2006 3:04 pm")) + ` UTC · ` + csH(note) + ` AH scans count distinct capture times, not item rows. /who counts recorded commands, not characters or population. Peak sweep is the largest sweep per faction in the window (Alliance + Horde): characters seen and the /who commands that sweep took. Forever groups combine command activity across random collector realm numbers and use the largest sweep per faction. Empty days mean no recorded activity; they do not indicate server outages.</p>
</body></html>
`)
	return b.String()
}

// ---- the /who heatmap (render_collection_heatmap_page + render_who_heatmap)

func whoHeatmapGrid(days []string, hours map[string]map[int]int64, zoneLabel, name string) string {
	var b strings.Builder
	b.WriteString(`<div class="heat-scroll"><div class="heat-grid" role="img" aria-label="Hourly /who commands for ` + csH(name) + `, last 30 days in ` + csH(zoneLabel) + `">
  <div class="heat-corner">Hour</div>
  `)
	for _, d := range days {
		t, _ := time.Parse("2006-01-02", d)
		b.WriteString(`<div class="heat-date" title="` + csH(d) + `">` + csH(t.Format("Jan 2")) + `</div>`)
	}
	for hour := 0; hour < 24; hour++ {
		b.WriteString(fmt.Sprintf("\n    <div class=\"heat-hour\">%02d:00</div>\n    ", hour))
		for _, d := range days {
			n := hours[d][hour]
			level := 0
			switch {
			case n == 0:
			case n < 3:
				level = 1
			case n < 7:
				level = 2
			case n < 15:
				level = 3
			default:
				level = 4
			}
			plural := "s"
			if n == 1 {
				plural = ""
			}
			label := fmt.Sprintf("%s %02d:00–%02d:00 %s: %d /who command%s", d, hour, hour+1, zoneLabel, n, plural)
			b.WriteString(`<span class="heat-cell level-` + strconv.Itoa(level) + `" title="` + csH(label) + `" aria-label="` + csH(label) + `"></span>`)
		}
		b.WriteString("\n  ")
	}
	b.WriteString("</div></div>\n  ")
	return b.String()
}

type heatRealm struct {
	name, region string
	hours        map[string]map[int]int64
}

func renderWhoHeatmap(snap *adminModel, region, timeMode, self string) string {
	if !choiceOK(csRegionChoices, region) {
		region = "both"
	}
	if timeMode != "realm" {
		timeMode = "local"
	}
	visible := csVisibleRegions(region)
	groups := map[string]map[string]*heatRealm{}
	order := map[string][]string{}
	for _, row := range snap.whoHours {
		if !choiceOK(csEditionNames, row.SourceGame) || !visible[row.Region] {
			continue
		}
		name := csRealmName(row.Game, "")
		key := row.Region + "|" + name
		if groups[row.SourceGame] == nil {
			groups[row.SourceGame] = map[string]*heatRealm{}
		}
		g := groups[row.SourceGame][key]
		if g == nil {
			g = &heatRealm{hours: map[string]map[int]int64{}}
			groups[row.SourceGame][key] = g
			order[row.SourceGame] = append(order[row.SourceGame], key)
		}
		g.name, g.region = name, row.Region
		day, hour := row.LocalDay, row.LocalHour
		if timeMode == "realm" {
			day, hour = row.RealmDay, row.RealmHour
		}
		if g.hours[day] == nil {
			g.hours[day] = map[int]int64{}
		}
		g.hours[day][hour] += row.Total
	}
	cur := func(ok bool) string {
		if ok {
			return ` aria-current="page"`
		}
		return ""
	}
	var b strings.Builder
	b.WriteString(`
  <h1>/who command times</h1>
  <p class="intro">Each column is one day; each row is an hour from midnight through 11 pm. A square counts recorded /who commands during that hour. The 24:00 boundary is the next day’s 00:00 row.</p>
  <nav class="heat-time-toggle" aria-label="Heatmap time zone">
    <a href="` + csH(self) + `?view=who-hours&amp;region=` + csH(region) + `&amp;time=local"` + cur(timeMode == "local") + `>My time · Pensacola</a>
    <a href="` + csH(self) + `?view=who-hours&amp;region=` + csH(region) + `&amp;time=realm"` + cur(timeMode == "realm") + `>Realm time · US Eastern / EU Paris</a>
  </nav>
  <div class="heat-legend" aria-label="Hourly /who command frequency"><span>Commands per hour</span>
    `)
	for lvl, rng := range []string{"0", "1–2", "3–6", "7–14", "15+"} {
		b.WriteString(`
      <span class="heat-legend-item"><i class="heat-cell level-` + strconv.Itoa(lvl) + `" aria-hidden="true"></i>` + rng + `</span>
    `)
	}
	b.WriteString("\n  </div>\n  ")
	gen := time.Unix(snap.generatedAt, 0)
	for _, e := range csEditionNames {
		ed, label := e[0], e[1]
		var realms []*heatRealm
		for _, k := range order[ed] {
			realms = append(realms, groups[ed][k])
		}
		sort.SliceStable(realms, func(i, j int) bool {
			if realms[i].region != realms[j].region {
				return realms[i].region < realms[j].region
			}
			return realms[i].name < realms[j].name
		})
		open := ""
		if ed == "classic-beta" {
			open = " open"
		}
		b.WriteString("\n  " + `<details class="edition heatmap-edition"` + open + `><summary><span class="chevron" aria-hidden="true">▶</span><span class="edition-name">` + csH(label) +
			`</span><span class="edition-meta">` + strconv.Itoa(len(realms)) + " realms</span></summary>\n  ")
		if len(realms) > 0 {
			b.WriteString(`<div class="heat-controls"><label class="heat-selector">Show <select aria-label="Choose realm for ` + csH(label) + ` heatmap"><option value="all">All realms</option><option value="merged">All realms merged</option>` + "\n  ")
			for i, x := range realms {
				b.WriteString(`<option value="` + strconv.Itoa(i) + `">` + csH(strings.ToUpper(x.region)+" · "+x.name) + `</option>`)
			}
			b.WriteString("\n  " + `</select></label><div class="heat-region-pills" role="group" aria-label="Merge region for ` + csH(label) + `">` + "\n  ")
			for _, mr := range [][2]string{{"all", "All"}, {"us", "US"}, {"eu", "EU"}} {
				has := mr[0] == "all"
				for _, x := range realms {
					if x.region == mr[0] {
						has = true
					}
				}
				pressed := "false"
				if mr[0] == "all" {
					pressed = "true"
				}
				dis := " disabled"
				if has {
					dis = ""
				}
				b.WriteString(`<button type="button" data-merge-region="` + mr[0] + `" aria-pressed="` + pressed + `"` + dis + `>` + mr[1] + `</button>`)
			}
			b.WriteString("\n  </div></div>")
		}
		b.WriteString("\n  <div class=\"heat-edition\">\n  ")
		if len(realms) == 0 {
			b.WriteString(`<div class="empty">No recorded /who commands in this 30-day window.</div>`)
		}
		b.WriteString("\n  ")
		zoneOf := func(x *heatRealm) string {
			if timeMode == "local" {
				return "America/Chicago"
			}
			if x.region == "eu" {
				return "Europe/Paris"
			}
			return "America/New_York"
		}
		for _, mr := range [][2]string{{"all", "All realms"}, {"us", "US realms"}, {"eu", "EU realms"}} {
			var merge []*heatRealm
			for _, x := range realms {
				if mr[0] == "all" || x.region == mr[0] {
					merge = append(merge, x)
				}
			}
			if len(merge) == 0 {
				continue
			}
			merged := map[string]map[int]int64{}
			endDay := ""
			var zones []string
			zoneSeen := map[string]bool{}
			for _, x := range merge {
				z := zoneOf(x)
				if !zoneSeen[z] {
					zoneSeen[z] = true
					zones = append(zones, z)
				}
				if t := gen.In(zoneLoc(z)).Format("2006-01-02"); t > endDay {
					endDay = t
				}
				for d, hs := range x.hours {
					if merged[d] == nil {
						merged[d] = map[int]int64{}
					}
					for h, n := range hs {
						merged[d][h] += n
					}
				}
			}
			endT, _ := time.Parse("2006-01-02", endDay)
			var mdays []string
			var total int64
			for i := 29; i >= 0; i-- {
				d := endT.AddDate(0, 0, -i).Format("2006-01-02")
				mdays = append(mdays, d)
				for _, n := range merged[d] {
					total += n
				}
			}
			zl := strings.Join(zones, " / ")
			b.WriteString("\n  " + `<section class="heat-realm heat-merged" data-merge-region="` + mr[0] + `" hidden><h2>` + csH(mr[1]) + ` merged <small>` + csH(zl) + ` · ` +
				commas(total) + " commands</small></h2>\n    " + whoHeatmapGrid(mdays, merged, zl, label+" · "+mr[1]+" merged") + "\n  </section>\n  ")
		}
		b.WriteString("\n  ")
		for i, x := range realms {
			z := zoneOf(x)
			t := gen.In(zoneLoc(z))
			today := time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, time.UTC)
			var rdays []string
			var total int64
			for k := 29; k >= 0; k-- {
				d := today.AddDate(0, 0, -k).Format("2006-01-02")
				rdays = append(rdays, d)
				for _, n := range x.hours[d] {
					total += n
				}
			}
			b.WriteString("\n  " + `<section class="heat-realm" data-realm="` + strconv.Itoa(i) + `"><h2>` + csH(strings.ToUpper(x.region)+" · "+x.name) + ` <small>` + csH(z) + ` · ` +
				commas(total) + " commands</small></h2>\n  " + whoHeatmapGrid(rdays, x.hours, z, x.name) + "</section>\n  ")
		}
		b.WriteString("</div></details>\n  ")
	}
	b.WriteString(`
  <p class="note">Realm time uses the collection calendar’s region clocks: US Eastern and EU Paris. Other and unknown regions use America/Chicago when realm time is selected. In a merged map, the same hour row combines each region’s displayed hour. Individual realm server time zones are not stored. Daylight saving changes are applied; repeated 1 am hours on a fall clock change share one square. Counts describe recorded commands, not characters or population.</p>
  <script>document.querySelectorAll('.heatmap-edition').forEach(edition => {
    const select = edition.querySelector('.heat-selector select');
    if (!select) return;
    let mergeRegion = 'all';
    const update = () => {
      edition.open = true;
      edition.querySelectorAll('.heat-merged').forEach(map => {
        map.hidden = select.value !== 'merged' || map.dataset.mergeRegion !== mergeRegion;
      });
      edition.querySelectorAll('.heat-realm[data-realm]').forEach(realm => {
        realm.hidden = select.value !== 'all' && realm.dataset.realm !== select.value;
      });
      edition.querySelectorAll('.heat-region-pills button').forEach(button => {
        button.setAttribute('aria-pressed', String(button.dataset.mergeRegion === mergeRegion));
      });
    };
    select.addEventListener('change', update);
    edition.querySelectorAll('.heat-region-pills button').forEach(button => {
      button.addEventListener('click', () => {
        mergeRegion = button.dataset.mergeRegion;
        select.value = 'merged';
        update();
      });
    });
  });</script>
  `)
	return b.String()
}

func renderCollectionHeatmapPage(snap *adminModel, region, timeMode, sortKey, self, chrome, note, extraNav string) string {
	if !choiceOK(csRegionChoices, region) {
		region = "both"
	}
	if timeMode != "realm" {
		timeMode = "local"
	}
	nav := chrome + `<nav class="view-nav" aria-label="Activity view">` +
		`<a href="` + csH(self) + `?region=` + region + `">Daily history</a>` +
		`<a href="` + csH(self) + `?view=who-hours&amp;region=` + region + `" aria-current="page">/who time heatmap</a>` + extraNav + `</nav>`
	page := renderCollectionStats(snap, region, sortKey, self, nav, note)
	start := strings.Index(page, `<p class="eyebrow">`)
	end := strings.LastIndex(page, `</body></html>`)
	if start < 0 || end < 0 {
		return page
	}
	regions := `<div class="toolbar"><nav class="regions" aria-label="Collection region">`
	for _, c := range csRegionChoices {
		cur := ""
		if region == c[0] {
			cur = ` aria-current="page"`
		}
		regions += `<a href="` + csH(self) + `?view=who-hours&amp;region=` + c[0] + `&amp;time=` + timeMode + `"` + cur + `>` + c[1] + `</a>`
	}
	regions += `</nav></div>`
	page = page[:start] + `<p class="eyebrow">Collection activity</p>` + regions + renderWhoHeatmap(snap, region, timeMode, self) + page[end:]
	for _, css := range []string{adminHeatCSS1, adminHeatCSS2, adminHeatCSS3} {
		page = strings.ReplaceAll(page, "</style>", css+"</style>")
	}
	return page
}

// ---- shoutbox moderation (AdminShoutbox.php)

func (s *Server) adminShoutAction(ctx context.Context, action string, r *http.Request) (string, error) {
	id, _ := strconv.ParseInt(r.PostFormValue("id"), 10, 64)
	poster := r.PostFormValue("poster")
	now := time.Now().Unix()
	switch action {
	case "shout-hide":
		_, err := s.store.ShoutModerate(ctx, action, id, "", now, 0, "")
		return fmt.Sprintf("Shout #%d hidden.", id), err
	case "shout-restore":
		_, err := s.store.ShoutModerate(ctx, action, id, "", now, 0, "")
		return fmt.Sprintf("Shout #%d restored.", id), err
	}
	if !rePosterHash.MatchString(poster) {
		return "Unknown poster.", nil
	}
	short := poster[:8]
	switch action {
	case "poster-hide-all":
		n, err := s.store.ShoutModerate(ctx, action, 0, poster, now, 0, "")
		return fmt.Sprintf("Hid %d shout(s) from poster %s.", n, short), err
	case "poster-timeout":
		var secs int64
		for _, t := range adminShoutTimeouts {
			if t.key == r.PostFormValue("length") {
				secs = t.secs
			}
		}
		if secs == 0 {
			return "Pick a timeout length.", nil
		}
		_, err := s.store.ShoutModerate(ctx, action, 0, poster, now, now+secs, "")
		return "Poster " + short + " timed out for " + shoutDuration(secs) + ".", err
	case "poster-ban":
		reason := strings.TrimSpace(r.PostFormValue("reason"))
		if utf8.RuneCountInString(reason) > 200 {
			reason = string([]rune(reason)[:200])
		}
		_, err := s.store.ShoutModerate(ctx, action, 0, poster, now, 0, reason)
		return "Poster " + short + " banned.", err
	case "poster-lift":
		_, err := s.store.ShoutModerate(ctx, action, 0, poster, now, 0, "")
		return "Ban and timeout lifted for poster " + short + ".", err
	}
	return "Unknown action.", nil
}

func adminShoutTime(at int64) string {
	t := time.Unix(at, 0).UTC()
	return `<time datetime="` + csH(t.Format("2006-01-02T15:04:05+00:00")) + `" title="` + csH(t.Format("Mon Jan 2, 2006 15:04:05")) + ` UTC">` + csH(t.Format("Jan 2 15:04")) + `</time>`
}

func adminShoutForm(csrf, ret, action string, fields [][2]string, label, class, extra, confirm string) string {
	h := `<form method="post" action="/admin/?view=shoutbox"`
	if confirm != "" {
		h += ` data-confirm="` + csH(confirm) + `"`
	}
	h += `>` + `<input type="hidden" name="csrf" value="` + csH(csrf) + `"><input type="hidden" name="action" value="` + csH(action) + `">` +
		`<input type="hidden" name="return" value="` + csH(ret) + `">`
	for _, f := range fields {
		h += `<input type="hidden" name="` + csH(f[0]) + `" value="` + csH(f[1]) + `">`
	}
	cls := ""
	if class != "" {
		cls = ` class="` + csH(class) + `"`
	}
	return h + extra + `<button type="submit"` + cls + `>` + csH(label) + `</button></form>`
}

func adminShoutPosterTools(csrf, ret, poster string, banned, timedOut bool) string {
	f := [][2]string{{"poster", poster}}
	lengths := ""
	for _, t := range adminShoutTimeouts {
		lengths += `<option value="` + csH(t.key) + `">` + csH(shoutDuration(t.secs)) + `</option>`
	}
	h := `<div class="tools">` + adminShoutForm(csrf, ret, "poster-timeout", f, "Time out", "", `<select name="length" aria-label="Timeout length">`+lengths+`</select>`, "")
	if !banned {
		h += adminShoutForm(csrf, ret, "poster-ban", f, "Ban", "danger", `<input name="reason" maxlength="200" placeholder="Reason (optional)" aria-label="Ban reason">`, "Ban this poster from the shoutbox?")
	}
	if banned || timedOut {
		h += adminShoutForm(csrf, ret, "poster-lift", f, "Lift ban/timeout", "", "", "")
	}
	h += adminShoutForm(csrf, ret, "poster-hide-all", f, "Hide all their shouts", "danger", "", "Hide every shout from this poster?")
	return h + `</div>`
}

func (s *Server) renderAdminShoutbox(ctx context.Context, r *http.Request, chrome, csrf, flash string) (string, error) {
	q := r.URL.Query()
	filters := [][2]string{{"all", "All shouts"}, {"visible", "Visible"}, {"hidden", "Hidden"}, {"filtered", "Caught by filter"}}
	filter := q.Get("filter")
	if !choiceOK(filters, filter) {
		filter = "all"
	}
	poster := q.Get("poster")
	if !rePosterHash.MatchString(poster) {
		poster = ""
	}
	before, _ := strconv.ParseInt(q.Get("before"), 10, 64)
	before = max(0, before)
	now := time.Now().Unix()
	rows, err := s.store.AdminShouts(ctx, filter, poster, before, adminShoutPage+1)
	if err != nil {
		return "", err
	}
	more := len(rows) > adminShoutPage
	if more {
		rows = rows[:adminShoutPage]
	}
	st, err := s.store.AdminShoutStats(ctx, now)
	if err != nil {
		return "", err
	}
	restricted, err := s.store.RestrictedPosters(ctx, now)
	if err != nil {
		return "", err
	}
	// This view's URL with some parameters changed; "" drops one.
	query := func(over ...[2]string) string {
		keys := []string{"view", "filter", "poster"}
		vals := map[string]string{"view": "shoutbox", "poster": poster}
		if filter != "all" {
			vals["filter"] = filter
		}
		for _, o := range over {
			if _, ok := vals[o[0]]; !ok && !choiceOK([][2]string{{"view", ""}, {"filter", ""}, {"poster", ""}}, o[0]) {
				keys = append(keys, o[0])
			}
			vals[o[0]] = o[1]
		}
		var parts []string
		for _, k := range keys {
			if v := vals[k]; v != "" {
				parts = append(parts, url.QueryEscape(k)+"="+url.QueryEscape(v))
			}
		}
		return "/admin/?" + strings.Join(parts, "&")
	}
	self := r.URL.RequestURI()
	var b strings.Builder
	b.WriteString(`<!doctype html>
<html lang="en"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1">
<meta name="robots" content="noindex,nofollow"><title>Shoutbox moderation · WoWCensus</title>
<style>
` + adminShoutCSS + `
</style></head><body>
` + chrome + `
<p class="eyebrow">Moderation</p><h1>Shoutbox</h1>
<p class="intro">Hidden shouts leave the public log but stay here and can be restored. Posters are identified by a keyed hash of their address, so the same person on another network shows as a new poster. Bans and timeouts block new shouts only.</p>
`)
	if flash != "" {
		b.WriteString(`<p class="flash" role="status">` + csH(flash) + "</p>")
	}
	b.WriteString(`
<div class="summary-strip">
  <div><strong>` + commas(st.Total) + `</strong><small>shouts</small></div>
  <div><strong>` + commas(st.Day) + `</strong><small>in the last 24 hours</small></div>
  <div><strong>` + commas(st.Posters) + `</strong><small>posters</small></div>
  <div><strong>` + commas(st.Hidden) + `</strong><small>hidden</small></div>
  <div><strong>` + commas(st.Filtered) + `</strong><small>caught by filter</small></div>
  <div><strong>` + commas(int64(len(restricted))) + `</strong><small>banned or timed out</small></div>
</div>

`)
	if poster != "" {
		names, err := s.store.PosterNames(ctx, poster)
		if err != nil {
			return "", err
		}
		banned, reason, bannedAt, until, err := s.store.PosterBan(ctx, poster)
		if err != nil {
			return "", err
		}
		used := "none"
		if len(names) > 0 {
			var ps []string
			for _, n := range names {
				ps = append(ps, `<span class="name">`+csH(n.Name)+`</span> (`+strconv.FormatInt(n.N, 10)+`)`)
			}
			used = strings.Join(ps, ", ")
		}
		b.WriteString(`<div class="poster-card">
  <p><strong>Poster <span class="poster">` + csH(poster[:12]) + `</span></strong>
    · names used: ` + used + "\n    ")
		if banned {
			b.WriteString(` · <span class="badge banned">Banned</span> ` + adminShoutTime(bannedAt))
			if reason != "" {
				b.WriteString(": " + csH(reason))
			}
		}
		b.WriteString("\n    ")
		if until > now {
			b.WriteString(` · <span class="badge timeout">Timed out</span> ` + csH(shoutDuration(until-now)) + ` left`)
		}
		b.WriteString("\n    · <a href=\"" + csH(query([2]string{"poster", ""})) + "\">Show everyone</a></p>\n  " +
			adminShoutPosterTools(csrf, self, poster, banned, until > now) + "\n</div>\n")
	}
	b.WriteString(`
<div class="toolbar"><nav class="regions" aria-label="Filter shouts">
`)
	for _, f := range filters {
		v := f[0]
		if v == "all" {
			v = ""
		}
		cur := ""
		if filter == f[0] {
			cur = ` aria-current="page"`
		}
		b.WriteString(`<a href="` + csH(query([2]string{"filter", v})) + `"` + cur + `>` + csH(f[1]) + "</a>\n")
	}
	b.WriteString(`</nav></div>

<table>
<thead><tr><th>#</th><th>When (UTC)</th><th>Name</th><th>Message</th><th>Poster</th><th>Actions</th></tr></thead>
<tbody>
`)
	if len(rows) == 0 {
		b.WriteString(`<tr><td colspan="6" class="empty">No shouts match.</td></tr>`)
	}
	for _, row := range rows {
		hidden := row.HiddenAt != nil
		timedOut := row.TimeoutUntil > now
		shown, _ := shoutCensor(row.Message)
		cls := ""
		if hidden {
			cls = ` class="hidden"`
		}
		b.WriteString("\n<tr" + cls + ">\n  <td>" + strconv.FormatInt(row.ID, 10) + "</td>\n  <td class=\"when\">" + adminShoutTime(row.CreatedAt) +
			"</td>\n  <td class=\"name\">" + csH(row.Name) + "</td>\n  <td class=\"msg\">\n    ")
		if hidden {
			b.WriteString(`<span class="badge hidden">Hidden ` + csH(time.Unix(*row.HiddenAt, 0).UTC().Format("Jan 2 15:04")) + `</span>`)
		}
		b.WriteString("\n    ")
		if row.Censored {
			b.WriteString(`<span class="badge filtered">Filtered</span>`)
		}
		b.WriteString("\n    " + csH(row.Message) + "\n    ")
		if shown != row.Message {
			b.WriteString(`<span class="censored">Public sees: ` + csH(shown) + `</span>`)
		}
		b.WriteString("\n  </td>\n  <td><a class=\"poster\" href=\"" + csH(query([2]string{"poster", row.Poster})) + "\" title=\"Show this poster's shouts\">" + csH(row.Poster[:min(8, len(row.Poster))]) + "</a>\n    ")
		if row.Banned {
			b.WriteString(`<span class="badge banned">Banned</span>`)
		} else if timedOut {
			b.WriteString(`<span class="badge timeout">Timed out</span>`)
		}
		b.WriteString("</td>\n  <td class=\"actions\">")
		id := [][2]string{{"id", strconv.FormatInt(row.ID, 10)}}
		if hidden {
			b.WriteString(adminShoutForm(csrf, self, "shout-restore", id, "Restore", "", "", ""))
		} else {
			b.WriteString(adminShoutForm(csrf, self, "shout-hide", id, "Hide", "danger", "", ""))
		}
		b.WriteString("</td>\n</tr>\n")
	}
	b.WriteString("</tbody></table>\n")
	if more {
		b.WriteString(`<p class="pager"><a href="` + csH(query([2]string{"before", strconv.FormatInt(rows[len(rows)-1].ID, 10)})) + "\">Older shouts →</a></p>")
	}
	b.WriteString("\n")
	if before > 0 {
		b.WriteString(`<p class="pager"><a href="` + csH(query()) + "\">← Back to newest</a></p>")
	}
	b.WriteString("\n\n<h2>Banned and timed-out posters</h2>\n")
	if len(restricted) == 0 {
		b.WriteString(`<p class="intro">Nobody is banned or timed out.</p>`)
	} else {
		b.WriteString(`
<table>
<thead><tr><th>Poster</th><th>Last name</th><th>Status</th><th>Actions</th></tr></thead>
<tbody>
`)
		for _, p := range restricted {
			b.WriteString("<tr>\n  <td><a class=\"poster\" href=\"" + csH(query([2]string{"poster", p.Poster}, [2]string{"filter", ""})) + "\">" + csH(p.Poster[:min(8, len(p.Poster))]) +
				"</a></td>\n  <td class=\"name\">" + csH(p.LastName) + "</td>\n  <td>")
			if p.BannedAt != nil {
				b.WriteString(`<span class="badge banned">Banned</span> since ` + adminShoutTime(*p.BannedAt))
				if p.Reason != "" {
					b.WriteString(" — " + csH(p.Reason))
				}
				b.WriteString("\n    ")
			} else {
				b.WriteString(`<span class="badge timeout">Timed out</span> ` + csH(shoutDuration(p.Until-now)) + ` left`)
			}
			b.WriteString("</td>\n  <td class=\"actions\">" + adminShoutForm(csrf, self, "poster-lift", [][2]string{{"poster", p.Poster}}, "Lift", "", "", "") + "</td>\n</tr>\n")
		}
		b.WriteString("</tbody></table>\n")
	}
	b.WriteString(`<script>
document.addEventListener('submit', function (ev) {
  var msg = ev.target.getAttribute('data-confirm');
  if (msg && !confirm(msg)) ev.preventDefault();
});
</script>
</body></html>
`)
	return b.String(), nil
}

// ---- cache stats: the Go site's cache is Redis (live's page was PHP/APCu/nginx-specific)

func (s *Server) renderAdminCache(ctx context.Context, chrome, csrf, flash string) string {
	info := s.cache.Ping(ctx)
	var b strings.Builder
	b.WriteString(`<!doctype html>
<html lang="en"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1">
<meta name="robots" content="noindex,nofollow"><title>Cache stats · WoWCensus</title>
<style>
` + adminShoutCSS + `
</style></head><body>
` + chrome + `
<p class="eyebrow">Caches</p><h1>Cache stats</h1>
<p class="intro">Page models are kept in memory and served stale while one refresh rebuilds them. Redis is optional and off unless WC_REDIS_URL is set.</p>
`)
	if flash != "" {
		b.WriteString(`<p class="flash" role="status">` + csH(flash) + "</p>")
	}
	b.WriteString(`<div class="summary-strip"><div><strong>` + csH(info) + `</strong><small>Redis</small></div></div>
` + `<form method="post" action="/admin/?view=cache" data-confirm="Drop every cached page and model?"><input type="hidden" name="csrf" value="` + csH(csrf) +
		`"><input type="hidden" name="action" value="cache-flush"><button type="submit" class="danger">Flush the page cache</button></form>
<script>
document.addEventListener('submit', function (ev) {
  var msg = ev.target.getAttribute('data-confirm');
  if (msg && !confirm(msg)) ev.preventDefault();
});
</script>
</body></html>
`)
	return b.String()
}
