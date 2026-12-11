package discovery

import (
	"context"
	"encoding/json"
	"fmt"
	"github.com/jackc/pgx/v5"
	"strconv"
	"strings"
	"time"
	"wowcensus.io/go-site/internal/ingest"
	"wowcensus.io/go-site/internal/ingest/source"
	"wowcensus.io/go-site/internal/worker/feed"
	"wowcensus.io/go-site/internal/worker/identity"
)

type member struct {
	key, name, realm string
	id               int64
	login            *time.Time
}

func memberLogin(m map[string]any) *time.Time {
	if n := source.Int(m["last_login_timestamp"]); n > 0 {
		t := time.UnixMilli(n)
		return &t
	}
	if raw := source.Text(m["last_login_at"]); raw != "" {
		if t, e := time.Parse(time.RFC3339Nano, raw); e == nil {
			return &t
		}
	}
	if n := source.Int(m["last_login_at"]); n > 0 {
		t := time.Unix(n, 0)
		return &t
	}
	return nil
}
func prepareMembers(c Capture) ([]ingest.Apply, error) {
	g := c.Guild
	if g == nil || g.Status != 200 {
		return nil, nil
	}
	var raw []map[string]any
	if e := json.Unmarshal(g.Members, &raw); e != nil {
		return nil, e
	}
	if len(raw) > 30000 {
		return nil, fmt.Errorf("guild member budget exceeded")
	}
	rows := make([]member, 0, len(raw))
	seen := map[string]bool{}
	for _, v := range raw {
		ch := source.Map(v["character"])
		name := source.Text(ch["name"])
		realm := source.Text(source.Map(ch["realm"])["name"])
		if realm == "" {
			realm = source.Text(source.Map(ch["realm"])["slug"])
		}
		if realm == "" {
			realm = g.Realm
		}
		if c.Source == "forever" {
			name = source.Text(ch["name_search"])
			if name == "" {
				name = strings.TrimSpace(source.Text(ch["name"]) + " " + source.Text(ch["surname"]))
			}
			realm = ""
		}
		id := source.Int(ch["id"])
		key := strconv.FormatInt(id, 10)
		if id < 1 {
			key = realm + ":" + name
		}
		if name == "" || (realm == "" && c.Source != "forever") {
			return nil, fmt.Errorf("guild member lacks name/realm")
		}
		if seen[key] {
			return nil, fmt.Errorf("duplicate guild member")
		}
		seen[key] = true
		login := memberLogin(ch)
		if login == nil {
			login = memberLogin(v)
		}
		rows = append(rows, member{key, name, realm, id, login})
	}
	scope := g.Realm + ":" + g.Slug + ":" + g.Faction + ":" + g.Ruleset
	plans := []ingest.Apply{}
	for start := 0; start < len(rows); start += 100 {
		batch := rows[start:min(start+100, len(rows))]
		plans = append(plans, func(ctx context.Context, tx pgx.Tx) (int64, error) {
			inputs := make([]identity.Character, len(batch))
			for i, r := range batch {
				inputs[i] = identity.Character{Edition: c.Source, Region: g.Region, Realm: r.realm, Name: r.name, ArmoryID: r.id}
			}
			ids, e := identity.ResolveCharacters(ctx, tx, inputs)
			if e != nil {
				return 0, e
			}
			var played, listed source.Activity
			var changed int64
			keys := []string{}
			for i, r := range batch {
				n, e := source.Upsert(ctx, tx, "ingest_guild_member_observations", []string{"source_game", "region", "guild_scope", "captured_at", "member_key"}, map[string]any{"source_game": c.Source, "region": g.Region, "guild_scope": scope, "captured_at": c.At, "member_key": r.key, "identity_id": ids[i], "name": r.name, "realm": r.realm, "character_id": r.id, "last_login_at": r.login}, "")
				if e != nil {
					return 0, e
				}
				if n > 0 {
					changed += n
					listed.Add(ids[i], c.At.Unix())
					played.Time(ids[i], r.login)
					keys = append(keys, strconv.FormatInt(ids[i], 10))
				}
			}
			if e = played.Record(ctx, tx, c.Source, true); e != nil {
				return 0, e
			}
			if e = listed.Record(ctx, tx, c.Source, false); e != nil {
				return 0, e
			}
			return changed, feed.Emit(ctx, tx, "character", c.Source, keys)
		})
	}
	return plans, nil
}
