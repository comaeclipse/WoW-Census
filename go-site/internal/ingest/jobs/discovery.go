package jobs

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"

	"wowcensus.io/go-site/internal/ingest/discovery"
	"wowcensus.io/go-site/internal/ingest/source"
	"wowcensus.io/go-site/internal/ingest/staging"
)

func (r *Runner) discoveryStore(ctx context.Context, c discovery.Capture, id string) error {
	if err := r.wait(ctx); err != nil {
		return err
	}
	b, err := json.Marshal(c)
	if err != nil {
		return err
	}
	in := staging.Submission{Source: c.Provider + "-discovery", ID: id + ":" + c.At.Format(time.RFC3339Nano), Edition: c.Source, Kind: discovery.Kind, Payload: b}
	key, err := r.Worker.Spool.Put(in)
	if err != nil {
		return err
	}
	if err := r.Worker.Process(ctx, key); err != nil {
		return err
	}
	return r.countReceipt(ctx, key)
}
func (r *Runner) object(ctx context.Context, raw string) (map[string]any, error) {
	resp, err := r.get(ctx, raw)
	if err != nil {
		return nil, err
	}
	if resp.Status != 200 {
		return nil, fmt.Errorf("discovery resource HTTP %d", resp.Status)
	}
	return source.Object(resp.Body)
}
func discovered(sourceGame, region string, ch map[string]any, catalog map[string]string, feed, evidence string) *discovery.Character {
	name := strings.TrimSpace(source.Text(ch["name"]))
	realm, slug := "", ""
	if sourceGame == "forever" {
		name = source.Text(ch["name_search"])
		if name == "" {
			name = source.Text(ch["name"]) + " " + source.Text(ch["surname"])
		}
		name = strings.Join(strings.Fields(name), " ")
		if len(strings.Fields(name)) < 2 {
			return nil
		}
	} else {
		slug = source.Text(source.Map(ch["realm"])["slug"])
		realm = catalog[slug]
		if realm == "" || name == "" {
			return nil
		}
	}
	return &discovery.Character{Region: region, Realm: realm, RealmSlug: slug, Name: name, CharacterID: source.Int(ch["id"]), Feed: feed, Evidence: evidence}
}
func (r *Runner) BlizzardDiscovery(ctx context.Context, regions []string, limit int) error {
	if limit < 1 || limit > 100 {
		return fmt.Errorf("guild discovery budget must be 1..100 per region")
	}
	for _, region := range regions {
		if !validRegion(region) {
			return fmt.Errorf("invalid discovery region")
		}
		catalog := map[string]string{}
		idx, err := r.object(ctx, dataURL(region, "dynamic-classic", "realm/index"))
		if err != nil {
			return err
		}
		for _, v := range source.Array(idx["realms"]) {
			m := source.Map(v)
			catalog[source.Text(m["slug"])] = source.Text(m["name"])
		}
		seasonIndex, err := r.object(ctx, dataURL(region, "dynamic-classic", "pvp-season/index"))
		if err != nil {
			return err
		}
		season := source.Int(source.Map(seasonIndex["current_season"])["id"])
		if season < 1 {
			return fmt.Errorf("invalid PvP season")
		}
		prefix := "pvp-season/" + strconv.FormatInt(season, 10) + "/pvp-leaderboard"
		brackets, err := r.object(ctx, dataURL(region, "dynamic-classic", prefix+"/index"))
		if err != nil {
			return err
		}
		boards := source.Array(brackets["leaderboards"])
		if len(boards) > 50 {
			return fmt.Errorf("PvP bracket budget exceeded")
		}
		for _, v := range boards {
			name := source.Text(source.Map(v)["name"])
			if !safeBracket(name) {
				return fmt.Errorf("invalid PvP bracket")
			}
			body, err := r.object(ctx, dataURL(region, "dynamic-classic", prefix+"/"+name))
			if err != nil {
				return err
			}
			c := discovery.Capture{Source: "mop-classic", Provider: "blizzard", At: r.now()}
			label := strconv.FormatInt(season, 10) + ":" + name
			for _, v := range source.Array(body["entries"]) {
				if row := discovered(c.Source, region, source.Map(source.Map(v)["character"]), catalog, "Blizzard PvP", label); row != nil {
					c.Rows = append(c.Rows, *row)
				}
			}
			if err = r.discoveryStore(ctx, c, region+":pvp:"+label); err != nil {
				return err
			}
		}
		for _, sourceGame := range []string{"mop-classic", "forever"} {
			if err := r.wait(ctx); err != nil {
				return err
			}
			rows, err := r.Worker.Pool.Query(ctx, `SELECT realm,slug FROM marketlens_import.ingest_discovery_guild_queue WHERE source=$1 AND region=$2 AND due_at<=now() ORDER BY due_at,realm,slug LIMIT $3`, sourceGame, region, limit)
			if err != nil {
				return err
			}
			type guildKey struct{ realm, slug string }
			var keys []guildKey
			for rows.Next() {
				var k guildKey
				if err = rows.Scan(&k.realm, &k.slug); err != nil {
					rows.Close()
					return err
				}
				keys = append(keys, k)
			}
			err = rows.Err()
			rows.Close()
			if err != nil {
				return err
			}
			for _, k := range keys {
				path := "guild/" + url.PathEscape(k.realm) + "/" + url.PathEscape(k.slug) + "/roster"
				ns := "profile-classic"
				if sourceGame == "forever" {
					path = "guild/" + url.PathEscape(k.slug) + "/roster"
					ns = "profile-forever"
				}
				resp, err := r.get(ctx, dataURL(region, ns, path))
				if err != nil {
					return err
				}
				g := &discovery.Guild{Region: region, Realm: k.realm, Slug: k.slug, Status: resp.Status}
				c := discovery.Capture{Source: sourceGame, Provider: "blizzard", At: r.now(), Guild: g}
				if resp.Status == 200 {
					body, err := source.Object(resp.Body)
					if err != nil {
						return err
					}
					guild := source.Map(body["guild"])
					g.Name = source.Text(guild["name"])
					g.Faction = source.Text(source.Map(guild["faction"])["name"])
					g.Ruleset = source.Text(source.Map(guild["ruleset"])["name"])
					if sourceGame == "forever" {
						if g.Ruleset == "" {
							g.Ruleset = map[int64]string{1: "Normal", 2: "PvP", 3: "Roleplay", 4: "Roleplay PvP", 5: "Hardcore"}[source.Int(source.Map(guild["ruleset"])["id"])]
						}
						if g.Ruleset == "" {
							rows, err := r.Worker.Pool.Query(ctx, `SELECT DISTINCT ruleset_name FROM marketlens_import.forever_armory_profiles WHERE region=$1 AND guild_slug=$2 AND guild_slug<>'' AND ruleset_name IS NOT NULL ORDER BY ruleset_name LIMIT 2`, region, k.slug)
							if err != nil {
								return err
							}
							var scopes []string
							for rows.Next() {
								var name string
								if err = rows.Scan(&name); err != nil {
									rows.Close()
									return err
								}
								scopes = append(scopes, name)
							}
							err = rows.Err()
							rows.Close()
							if err != nil {
								return err
							}
							if len(scopes) == 1 {
								g.Ruleset = scopes[0]
							}
						}
						if g.Ruleset == "" {
							return fmt.Errorf("guild roster lacks unambiguous ruleset provenance")
						}
					}
					if sourceGame != "forever" {
						g.Realm = source.Text(source.Map(guild["realm"])["slug"])
					}
					if source.Int(guild["id"]) < 1 || g.Name == "" || (g.Faction != "Alliance" && g.Faction != "Horde") {
						return fmt.Errorf("invalid guild roster")
					}
					members := map[int64]any{}
					for _, v := range source.Array(body["members"]) {
						ch := source.Map(source.Map(v)["character"])
						if source.Int(ch["id"]) < 1 || source.Text(ch["name"]) == "" {
							return fmt.Errorf("invalid roster member")
						}
						m := map[string]any{}
						for _, field := range []string{"id", "name", "name_search", "surname", "level", "playable_class", "playable_race", "last_login_timestamp", "last_login_at"} {
							if val, ok := ch[field]; ok {
								m[field] = val
							}
						}
						if slug := source.Text(source.Map(ch["realm"])["slug"]); slug != "" {
							var n any
							if catalog[slug] != "" {
								n = catalog[slug]
							}
							m["realm"] = map[string]any{"slug": slug, "name": n}
						}
						member := map[string]any{"character": m}
						for _, field := range []string{"last_login_timestamp", "last_login_at"} {
							if value, ok := source.Map(v)[field]; ok {
								member[field] = value
							}
						}
						members[source.Int(ch["id"])] = member
						evidence := k.slug
						if k.realm != "" {
							evidence = k.realm + ":" + k.slug
						}
						if row := discovered(sourceGame, region, ch, catalog, "Blizzard guild roster", evidence); row != nil {
							c.Rows = append(c.Rows, *row)
						}
					}
					ids := make([]int64, 0, len(members))
					for id := range members {
						ids = append(ids, id)
					}
					sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })
					list := []any{}
					for _, id := range ids {
						list = append(list, members[id])
					}
					g.Members, _ = json.Marshal(list)
				}
				if err = r.discoveryStore(ctx, c, sourceGame+":"+region+":guild:"+k.realm+":"+k.slug); err != nil {
					return err
				}
				if resp.Status != 200 && resp.Status != 403 && resp.Status != 404 {
					return fmt.Errorf("guild roster HTTP %d", resp.Status)
				}
			}
		}
	}
	return nil
}
func validRegion(s string) bool { return s == "us" || s == "eu" || s == "kr" || s == "tw" }
func safeBracket(s string) bool {
	if s == "" {
		return false
	}
	for _, c := range s {
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '-') {
			return false
		}
	}
	return true
}
func raiderURL(path string, values url.Values) string {
	return "https://raider.io/api/v1/mythic-plus/" + path + "?" + values.Encode()
}
func (r *Runner) RaiderIODiscovery(ctx context.Context, regions []string, pages, expansion int) error {
	if pages < 1 || pages > 10 || expansion < 1 {
		return fmt.Errorf("invalid Raider.IO page/expansion budget")
	}
	seasons, err := r.object(ctx, raiderURL("static-data", url.Values{"expansion_id": {strconv.Itoa(expansion)}}))
	if err != nil {
		return err
	}
	for _, region := range regions {
		if !validRegion(region) {
			return fmt.Errorf("invalid discovery region")
		}
		season := ""
		for _, v := range source.Array(seasons["seasons"]) {
			s := source.Map(v)
			if s["is_main_season"] != true {
				continue
			}
			start, e := time.Parse(time.RFC3339, source.Text(source.Map(s["starts"])[region]))
			end, f := time.Parse(time.RFC3339, source.Text(source.Map(s["ends"])[region]))
			if e == nil && f == nil && !r.now().Before(start) && r.now().Before(end) {
				season = source.Text(s["slug"])
				break
			}
		}
		if season == "" {
			return fmt.Errorf("Raider.IO has no active season for %s", region)
		}
		var page int
		if err = r.wait(ctx); err != nil {
			return err
		}
		if err = r.Worker.Pool.QueryRow(ctx, `SELECT coalesce((SELECT next_page FROM marketlens_import.raiderio_discovery_cursor WHERE region=$1 AND season=$2),0)`, region, season).Scan(&page); err != nil {
			return err
		}
		if page < 0 || page >= 50 {
			return fmt.Errorf("invalid saved Raider.IO cursor")
		}
		for i := 0; i < pages; i++ {
			body, err := r.object(ctx, raiderURL("runs", url.Values{"season": {season}, "region": {region}, "dungeon": {"all"}, "affixes": {"all"}, "page": {strconv.Itoa(page)}}))
			if err != nil {
				return err
			}
			rankings := source.Array(body["rankings"])
			next := (page + 1) % 50
			if len(rankings) == 0 {
				next = 0
			}
			c := discovery.Capture{Source: "retail", Provider: "raiderio", Season: season, Region: region, NextPage: &next, At: r.now()}
			for _, v := range rankings {
				for _, v := range source.Array(source.Map(source.Map(v)["run"])["roster"]) {
					member := source.Map(v)
					ch := source.Map(member["character"])
					realm := source.Map(ch["realm"])
					name := strings.TrimSpace(source.Text(ch["name"]))
					if member["isBanned"] == true || name == "" || source.Text(source.Map(ch["region"])["slug"]) != region || source.Text(realm["name"]) == "" || source.Text(realm["slug"]) == "" || source.Int(realm["wowRealmId"]) == 0 || source.Int(ch["id"]) == 0 {
						continue
					}
					c.Rows = append(c.Rows, discovery.Character{Region: region, Realm: source.Text(realm["name"]), RealmSlug: source.Text(realm["slug"]), Name: name, RaiderIOID: source.Int(ch["id"])})
				}
			}
			if err = r.discoveryStore(ctx, c, region+":"+season+":"+strconv.Itoa(page)); err != nil {
				return err
			}
			page = next
			if len(rankings) == 0 {
				break
			}
		}
	}
	return nil
}
