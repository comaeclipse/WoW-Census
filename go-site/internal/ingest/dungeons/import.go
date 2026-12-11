// Package dungeons stores private-keyed run/kill/loot observations. Serving groups runs.
package dungeons

import (
	"context"
	"fmt"
	"github.com/jackc/pgx/v5"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"wowcensus.io/go-site/internal/ingest"
	"wowcensus.io/go-site/internal/ingest/savedlua"
	"wowcensus.io/go-site/internal/ingest/staging"
	"wowcensus.io/go-site/internal/worker/feed"
)

const Kind = "dungeon_runs_v1"

var itemLink = regexp.MustCompile(`\|c(?:nIQ(\d)|ff[0-9a-fA-F]{6}).*?\|h\[(.*?)\]\|h`)

func t(v any) savedlua.Table { return savedlua.T(v) }
func s(v any) string         { return savedlua.S(v) }
func n(v any) int64          { return savedlua.N(v) }
func values(m savedlua.Table) []savedlua.Table {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool {
		a, e := strconv.Atoi(keys[i])
		b, f := strconv.Atoi(keys[j])
		if e == nil && f == nil {
			return a < b
		}
		return keys[i] < keys[j]
	})
	out := []savedlua.Table{}
	for _, k := range keys {
		out = append(out, t(m[k]))
	}
	return out
}
func nullable(v any) any {
	switch v.(type) {
	case int64, float64:
		return n(v)
	}
	return nil
}
func py(v any) string {
	if v == nil {
		return "None"
	}
	switch v := v.(type) {
	case string:
		return v
	default:
		return fmt.Sprint(v)
	}
}
func key(parts ...string) string { return staging.Hash([]byte(strings.Join(parts, "\x1f"))) }

type loot struct {
	ID, Quantity  int64
	Name, Quality any
}
type kill struct {
	Key  string
	At   int64
	Boss string
	NPC  any
	Map  any
	Loot []loot
}
type run struct {
	Key, Dungeon string
	Row          map[string]any
	Kills        []kill
}

func Decode(in staging.Submission) ([]run, error) {
	if in.Edition != "forever" || in.AccountID == "" {
		return nil, fmt.Errorf("dungeon runs require Forever edition and install provenance")
	}
	g, err := savedlua.Parse(in.Payload)
	if err != nil {
		return nil, err
	}
	db, ok := g["DungeonJournal"].(savedlua.Table)
	if !ok || s(db["character"]) == "" {
		return nil, fmt.Errorf("DungeonJournal character save required")
	}
	who := s(db["character"]) + "|" + s(db["realm"])
	out := map[string]run{}
	for _, r := range values(t(t(t(db["characterData"])["runLog"])["runs"])) {
		dungeon := s(r["dungeon"])
		if dungeon == "" {
			continue
		}
		start := n(r["created"])
		if start == 0 {
			start = n(r["firstKill"])
		}
		if start == 0 {
			continue
		}
		runKey := key(in.AccountID, who, py(r["created"]))
		row := map[string]any{"run_key": runKey, "source_game": "forever", "dungeon": dungeon, "map_id": nullable(r["map"]), "started_at": start, "final_kill": nullable(r["finalKill"]), "last_seen": nullable(r["lastSeen"]), "completed": r["completed"] == true, "deaths": n(r["deaths"]), "releases": int64(0), "boss_kills": int64(0), "trash_kills": int64(0), "money": nullable(r["money"]), "group_key": runKey}
		result := run{Key: runKey, Dungeon: dungeon, Row: row}
		releases, bosses, trash, final := int64(0), int64(0), int64(0), int64(0)
		for _, e := range values(t(r["exits"])) {
			if s(e["why"]) == "released" {
				releases++
			}
		}
		for _, k := range values(t(r["kills"])) {
			at := n(k["t"])
			if at == 0 {
				continue
			}
			boss, bossIsString := k["b"].(string)
			if !bossIsString {
				if _, ok := k["m"].(string); ok {
					trash++
				}
				continue
			}
			bosses++
			if at > final {
				final = at
			}
			kk := key(in.AccountID, who, py(r["created"]), strconv.FormatInt(at, 10), boss)
			var npc any
			if text, ok := k["m"].(string); ok {
				npc = text
			}
			items := map[int64]*loot{}
			for _, it := range values(t(k["loot"])) {
				id := n(it["id"])
				if id <= 0 {
					continue
				}
				v := items[id]
				if v == nil {
					v = &loot{ID: id}
					if match := itemLink.FindStringSubmatch(s(it["link"])); match != nil {
						v.Name = match[2]
						if match[1] != "" {
							quality, _ := strconv.ParseInt(match[1], 10, 64)
							v.Quality = quality
						}
					}
					items[id] = v
				}
				v.Quantity += max(int64(1), n(it["count"]))
			}
			list := []loot{}
			for _, v := range items {
				list = append(list, *v)
			}
			sort.Slice(list, func(i, j int) bool { return list[i].ID < list[j].ID })
			if len(list) > 100 {
				return nil, fmt.Errorf("kill loot budget exceeded")
			}
			result.Kills = append(result.Kills, kill{kk, at, boss, npc, nullable(r["map"]), list})
		}
		row["releases"], row["boss_kills"], row["trash_kills"] = releases, bosses, trash
		if n(r["finalKill"]) == 0 && final > 0 {
			row["final_kill"] = final
		}
		old, ok := out[runKey]
		if !ok || n(row["last_seen"]) > n(old.Row["last_seen"]) || n(row["last_seen"]) == n(old.Row["last_seen"]) && bosses+trash >= n(old.Row["boss_kills"])+n(old.Row["trash_kills"]) {
			out[runKey] = result
		}
	}
	keys := make([]string, 0, len(out))
	for k := range out {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	result := []run{}
	for _, k := range keys {
		result = append(result, out[k])
	}
	return result, nil
}
func Prepare(_ context.Context, in staging.Submission) ([]ingest.Apply, error) {
	runs, err := Decode(in)
	if err != nil {
		return nil, err
	}
	var plans []ingest.Apply
	for _, r := range runs {
		plans = append(plans, func(ctx context.Context, tx pgx.Tx) (int64, error) {
			// Insert group_key = run_key for new runs, but omit group_key from
			// ON CONFLICT DO UPDATE so dungeon_run's cross-uploader group_key is
			// preserved and duplicate uploads of a grouped run are no-ops.
			tag, err := tx.Exec(ctx, `
				INSERT INTO marketlens_import.dungeon_runs
					(run_key, source_game, dungeon, map_id, started_at, final_kill, last_seen, completed,
					 deaths, releases, boss_kills, trash_kills, money, group_key)
				VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14)
				ON CONFLICT (run_key) DO UPDATE SET
					source_game = excluded.source_game,
					dungeon = excluded.dungeon,
					map_id = excluded.map_id,
					started_at = excluded.started_at,
					final_kill = excluded.final_kill,
					last_seen = excluded.last_seen,
					completed = excluded.completed,
					deaths = excluded.deaths,
					releases = excluded.releases,
					boss_kills = excluded.boss_kills,
					trash_kills = excluded.trash_kills,
					money = excluded.money
				WHERE ROW(dungeon_runs.source_game, dungeon_runs.dungeon, dungeon_runs.map_id, dungeon_runs.started_at,
				          dungeon_runs.final_kill, dungeon_runs.last_seen, dungeon_runs.completed, dungeon_runs.deaths,
				          dungeon_runs.releases, dungeon_runs.boss_kills, dungeon_runs.trash_kills, dungeon_runs.money)
				      IS DISTINCT FROM
				      ROW(excluded.source_game, excluded.dungeon, excluded.map_id, excluded.started_at,
				          excluded.final_kill, excluded.last_seen, excluded.completed, excluded.deaths,
				          excluded.releases, excluded.boss_kills, excluded.trash_kills, excluded.money)
				  AND (COALESCE(excluded.last_seen, 0), excluded.boss_kills + excluded.trash_kills)
				      >= (COALESCE(dungeon_runs.last_seen, 0), dungeon_runs.boss_kills + dungeon_runs.trash_kills)`,
				r.Row["run_key"], r.Row["source_game"], r.Row["dungeon"], r.Row["map_id"],
				r.Row["started_at"], r.Row["final_kill"], r.Row["last_seen"], r.Row["completed"],
				r.Row["deaths"], r.Row["releases"], r.Row["boss_kills"], r.Row["trash_kills"],
				r.Row["money"], r.Row["group_key"])
			if err != nil {
				return 0, err
			}
			n := tag.RowsAffected()
			if n > 0 {
				err = feed.Emit(ctx, tx, "dungeon_run", "forever", []string{r.Key})
			}
			return n, err
		})
		// Keep each kill and its loot atomic, with an explicit per-kill budget.
		for _, k := range r.Kills {
			plans = append(plans, func(ctx context.Context, tx pgx.Tx) (int64, error) {
				tag, err := tx.Exec(ctx, `INSERT INTO marketlens_import.dungeon_run_kills(kill_key,source_game,dungeon,boss,npc_name,killed_at,map_id,run_key) VALUES($1,'forever',$2,$3,$4,$5,$6,$7) ON CONFLICT(kill_key) DO UPDATE SET run_key=excluded.run_key WHERE dungeon_run_kills.run_key IS DISTINCT FROM excluded.run_key`, k.Key, r.Dungeon, k.Boss, k.NPC, k.At, k.Map, r.Key)
				if err != nil {
					return 0, err
				}
				changed := tag.RowsAffected()
				for _, it := range k.Loot {
					tag, err = tx.Exec(ctx, `INSERT INTO marketlens_import.dungeon_run_loot(kill_key,source_game,item_id,item_name,quality,quantity) VALUES($1,'forever',$2,$3,$4,$5) ON CONFLICT(kill_key,item_id) DO UPDATE SET quantity=GREATEST(dungeon_run_loot.quantity,excluded.quantity),item_name=COALESCE(excluded.item_name,dungeon_run_loot.item_name),quality=COALESCE(excluded.quality,dungeon_run_loot.quality) WHERE (dungeon_run_loot.quantity,dungeon_run_loot.item_name,dungeon_run_loot.quality) IS DISTINCT FROM (GREATEST(dungeon_run_loot.quantity,excluded.quantity),COALESCE(excluded.item_name,dungeon_run_loot.item_name),COALESCE(excluded.quality,dungeon_run_loot.quality))`, k.Key, it.ID, it.Name, it.Quality, it.Quantity)
					if err != nil {
						return 0, err
					}
					changed += tag.RowsAffected()
				}
				if changed > 0 {
					err = feed.Emit(ctx, tx, "dungeon_run", "forever", []string{r.Key})
				}
				return changed, err
			})
		}
	}
	return plans, nil
}
