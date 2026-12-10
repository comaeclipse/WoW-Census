package web

import (
	"context"
	"encoding/json"
	"net/http"
	"regexp"

	"wowcensus.io/go-site/internal/cache"
	"wowcensus.io/go-site/internal/store"
)

// One realm x faction pane of a guilds or geography page (Router.php's .pane route,
// Edition.php edition_pane_html()). Old-skin pages fetch them when a visitor picks a view.

var rePane = regexp.MustCompile(`^/(?:([a-z-]+)/)?(guilds|geography)\.pane$`)

func (s *Server) servePane(w http.ResponseWriter, r *http.Request) bool {
	m := rePane.FindStringSubmatch(r.URL.Path)
	if m == nil {
		return false
	}
	dir := m[1]
	if dir == "" {
		dir = "forever"
	}
	eds, err := s.editions(r.Context())
	if err != nil {
		s.fail(w, r, err)
		return true
	}
	var ed *store.Edition
	for i := range eds {
		if eds[i].Dir == dir {
			ed = &eds[i]
		}
	}
	if ed == nil {
		s.notFound(w, r)
		return true
	}
	q := r.URL.Query()
	realm, faction, view := q.Get("realm"), q.Get("faction"), q.Get("view")
	if m[2] == "guilds" || view != "aero" {
		view = ""
	}
	var html string
	// No newline in the key: the deploy's cache flush pipes key names through xargs.
	key := "pane:" + ed.Key + ":" + m[2] + ":" + view + ":" + realm + "|" + faction
	_, err = cache.Get(r.Context(), s.cache, key, &html, func(ctx context.Context) (string, error) {
		out, ok, err := s.paneHTML(ctx, ed, m[2], realm, faction, view)
		if err == nil && !ok {
			return "", store.ErrNotFound
		}
		return out, err
	})
	if err != nil && err != store.ErrNotFound {
		s.fail(w, r, err)
		return true
	}
	if err != nil {
		s.notFound(w, r)
		return true
	}
	h := w.Header()
	h.Set("Content-Type", "text/x-wowcensus-pane; charset=utf-8")
	h.Set("Cache-Control", "public, max-age=60")
	h.Set("Cloudflare-CDN-Cache-Control", "public, max-age=300")
	if r.Method != http.MethodHead {
		w.Write([]byte(html))
	}
	return true
}

func (s *Server) paneHTML(ctx context.Context, ed *store.Edition, page, realm, faction, view string) (string, bool, error) {
	c, err := s.mdLoadCensus(ctx, ed.Key)
	if err != nil {
		return "", false, err
	}
	realms, factions, namer, err := s.editionDims(ctx, ed.Key, c)
	if err != nil {
		return "", false, err
	}
	if !contains(realms, realm) || !contains(factions, faction) {
		return "", false, nil
	}
	if page == "geography" {
		var from []*mdUnit
		for _, u := range c.units {
			if (realm == "all" || u.realm == realm) && (faction == "all" || u.faction == faction) {
				from = append(from, u)
			}
		}
		g := geoPaneSnapOf(from, c.lastT)
		if view == "aero" {
			return geographyAeroView(g), true, nil
		}
		return mdGeographyView(g), true, nil
	}
	rows, err := s.store.GuildViews(ctx, ed.Key)
	if err != nil {
		return "", false, err
	}
	for _, row := range rows {
		if row.Realm != realm || row.Faction != faction {
			continue
		}
		snap, err := guildSnap(ed, row.Data)
		if err != nil {
			return "", false, err
		}
		return mdGuildView(snap, namer), true, nil
	}
	return "", false, nil
}

// guildSnap decodes a census_guild_views row; MoP folds its realm-suffixed duplicates.
func guildSnap(ed *store.Edition, raw string) (*guildViewData, error) {
	var snap guildViewData
	if err := json.Unmarshal([]byte(raw), &snap); err != nil {
		return nil, err
	}
	if ed.Key == "mop-classic" {
		before := len(snap.Guilds)
		snap.Guilds = mergeMopGuilds(snap.Guilds)
		if snap.GuildCount != nil {
			*snap.GuildCount -= before - len(snap.Guilds)
		}
	}
	return &snap, nil
}
