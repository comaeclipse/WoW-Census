package web

import (
	"net/http"
	"net/url"
	"regexp"
	"strings"
)

// compat applies production's URL rules before routing (nginx's wowcensus-site.conf and
// wowcensus-slash-redirects.conf, then public/index.php and src/Router.php): tracking-only query
// strings, slash and legacy redirects, ".html" copies and the root's WoW: Forever pages.

var (
	reTracking   = regexp.MustCompile(`(?i)^(?:(?:fbclid|gclid|msclkid|utm_[a-z_]+)=[^&]*&?)+$`)
	reEdNoSlash  = regexp.MustCompile(`^/(forever|forever-beta|tbc|classic|sod|hardcore|mop|retail)$`)
	reProfileNo  = regexp.MustCompile(`^/(forever|forever-beta|tbc|classic|sod|hardcore|mop|retail)/(blood-elf|dark-iron-dwarf|death-knight|demon-hunter|dracthyr|draenei|druid|dwarf|earthen|evoker|gnome|goblin|haranir|highmountain-tauren|horde-skyborne|human|hunter|kul-tiran|lightforged-draenei|mage|maghar-orc|mechagnome|monk|night-elf|nightborne|orc|paladin|pandaren|priest|rogue|shaman|skyborne|tauren|troll|undead|void-elf|vulpera|warlock|warrior|worgen|zandalari-troll)$`)
	reRaceTo60   = regexp.MustCompile(`^/[a-z-]+/race-to-60(?:\.html)?$`)
	reOldForever = regexp.MustCompile(`^/forever/characters/(us|eu|kr)/([^/]+)/(?:index\.html)?$`)
	reTrueFree   = regexp.MustCompile(`^/mop/guilds/476173590530/(?:index\.html)?$`)
	reIndexHTML  = regexp.MustCompile(`^(.*/)index\.html$`)
	rePageHTML   = regexp.MustCompile(`^(/(?:[a-z-]+/)?(?:combos|auctionhouse|guilds|geography|talents|gear|realms))\.html$`)
	reRootPage   = regexp.MustCompile(`^/(combos|auctionhouse|guilds|geography|talents|gear|realms|census\.json|guilds\.pane|geography\.pane)(?:/.*)?$`)
)

func (s *Server) compat(w http.ResponseWriter, r *http.Request) bool {
	p := r.URL.Path
	if r.URL.RawQuery != "" && reTracking.MatchString(r.URL.RawQuery) {
		http.Redirect(w, r, p, http.StatusMovedPermanently)
		return true
	}
	if reEdNoSlash.MatchString(p) || reProfileNo.MatchString(p) {
		to := p + "/"
		if r.URL.RawQuery != "" {
			to += "?" + r.URL.RawQuery
		}
		http.Redirect(w, r, to, http.StatusMovedPermanently)
		return true
	}
	switch {
	case p == "/skin":
		back := r.URL.Query().Get("return")
		if !strings.HasPrefix(back, "/") || strings.HasPrefix(back, "//") || strings.HasPrefix(back, `/\`) || strings.ContainsFunc(back, func(c rune) bool { return c < 0x20 }) {
			back = "/"
		}
		if _, err := r.Cookie("wowcensus_skin"); err == nil {
			http.SetCookie(w, &http.Cookie{Name: "wowcensus_skin", Value: "", Path: "/", MaxAge: -1, HttpOnly: true, SameSite: http.SameSiteLaxMode})
		}
		w.Header().Set("X-Robots-Tag", "noindex")
		w.Header().Set("Cache-Control", "private, no-store")
		w.Header().Set("Location", back)
		w.WriteHeader(http.StatusMovedPermanently)
		return true
	case reTrueFree.MatchString(p):
		http.Redirect(w, r, "/mop/guilds/"+trueFreedomID+"/", http.StatusMovedPermanently)
		return true
	case reRaceTo60.MatchString(p):
		http.Redirect(w, r, "/forever/", http.StatusMovedPermanently)
		return true
	}
	if m := reOldForever.FindStringSubmatch(p); m != nil {
		slug, _ := url.PathUnescape(m[2])
		if id, err := s.store.ForeverCharacterIDForSlug(r.Context(), m[1], slug); err == nil && id != "" {
			http.Redirect(w, r, "/forever/character/"+id+"/", http.StatusMovedPermanently)
			return true
		}
	}
	if _, err := r.Cookie("wowcensus_skin"); err == nil {
		http.SetCookie(w, &http.Cookie{Name: "wowcensus_skin", Value: "", Path: "/", MaxAge: -1, HttpOnly: true, SameSite: http.SameSiteLaxMode})
	}
	// Internal rewrites: ".html" copies are the same pages, and the root serves WoW: Forever's.
	np := p
	if m := reIndexHTML.FindStringSubmatch(np); m != nil {
		np = m[1]
		if np == "/" {
			np = "/forever/"
		}
	} else if m := rePageHTML.FindStringSubmatch(np); m != nil {
		np = m[1]
	}
	if reRootPage.MatchString(np) {
		np = "/forever" + np
	}
	if np != p {
		r.URL.Path = np
		r.URL.RawPath = ""
	}
	return false
}
