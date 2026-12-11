// Package inspects stores observed builds. It never classifies a build or fills a catalog.
package inspects

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"wowcensus.io/go-site/internal/ingest"
	"wowcensus.io/go-site/internal/ingest/savedlua"
	"wowcensus.io/go-site/internal/ingest/source"
	"wowcensus.io/go-site/internal/ingest/staging"
	"wowcensus.io/go-site/internal/worker/feed"
	"wowcensus.io/go-site/internal/worker/identity"
)

const Kind = "nameplate_inspects_v1"

var guidRE = regexp.MustCompile(`^Player-[0-9]+-[A-Fa-f0-9]+$`)
var importRE = regexp.MustCompile(`^[A-Za-z0-9+/=]+$`)
var itemRE = regexp.MustCompile(`\|Hitem:([0-9]+):([^|]*)\|h\[([^\]]*)\]\|h`)
var qualityRE = regexp.MustCompile(`\|cnIQ([0-9]):`)
var hexRE = regexp.MustCompile(`(?i)\|cff([0-9a-f]{6})`)

func text(v any, max int) string {
	r := []rune(source.Text(v))
	if len(r) > max {
		r = r[:max]
	}
	return string(r)
}
func object(v any) map[string]any {
	if m, ok := v.(savedlua.Table); ok {
		return map[string]any(m)
	}
	return source.Map(v)
}
func list(v any) []any {
	if a, ok := v.([]any); ok {
		return a
	}
	m := object(v)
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
	a := []any{}
	for _, k := range keys {
		a = append(a, m[k])
	}
	return a
}
func nilText(v any) any {
	if source.Text(v) == "" {
		return nil
	}
	return v
}
func nullable(v any) any {
	if v == nil {
		return nil
	}
	return source.Int(v)
}
func gear(v any) []any {
	out := []any{}
	seen := map[int64]bool{}
	for _, v := range list(v) {
		g := object(v)
		slot := source.Int(g["slot"])
		link := source.Text(g["itemLink"])
		m := itemRE.FindStringSubmatch(link)
		if slot < 1 || slot > 19 || seen[slot] || m == nil {
			continue
		}
		id, _ := strconv.ParseInt(m[1], 10, 64)
		if id == 0 {
			continue
		}
		seen[slot] = true
		var quality any
		if q := qualityRE.FindStringSubmatch(link); q != nil {
			n, _ := strconv.Atoi(q[1])
			quality = n
		} else if q := hexRE.FindStringSubmatch(link); q != nil {
			if n, ok := map[string]int{"9d9d9d": 0, "ffffff": 1, "1eff00": 2, "0070dd": 3, "a335ee": 4, "ff8000": 5, "e6cc80": 6, "00ccff": 7}[strings.ToLower(q[1])]; ok {
				quality = n
			}
		}
		enchant, _ := strconv.ParseInt(strings.Split(m[2], ":")[0], 10, 64)
		var en any
		if enchant != 0 {
			en = enchant
		}
		row := map[string]any{"slot": slot, "id": id, "name": text(m[3], 120), "quality": quality, "enchant": en, "link": text(link, 600)}
		green := []string{}
		for _, line := range list(g["green"]) {
			if s := text(line, 120); s != "" && len(green) < 6 {
				green = append(green, s)
			}
		}
		if len(green) > 0 {
			row["green"] = green
		}
		out = append(out, row)
	}
	sort.Slice(out, func(i, j int) bool { return source.Int(object(out[i])["slot"]) < source.Int(object(out[j])["slot"]) })
	return out
}

type record struct {
	raw    map[string]any
	row    map[string]any
	nodes  []any
	region string
}

func normalize(raw map[string]any, edition, region string) (record, error) {
	r := record{raw: raw, region: source.Text(raw["observerRegion"])}
	if r.region == "" {
		r.region = region
	}
	ts := source.Int(raw["time"])
	level := source.Int(raw["level"])
	class := source.Text(raw["class"])
	schema := source.Int(raw["schemaVersion"])
	if schema < 2 {
		schema = 1
	}
	if !guidRE.MatchString(source.Text(raw["guid"])) || ts <= 0 || ts > time.Now().Unix()+300 || level < 1 || level > 100 || !strings.Contains(" WARRIOR PALADIN HUNTER ROGUE PRIEST SHAMAN MAGE WARLOCK DRUID MONK DEATHKNIGHT DEMONHUNTER EVOKER ", " "+class+" ") || source.Text(raw["name"]) == "" {
		return r, fmt.Errorf("invalid inspect header")
	}
	talents := text(raw["talents"], 4096)
	if talents != "" && !importRE.MatchString(talents) {
		return r, fmt.Errorf("invalid talent import string")
	}
	nodes := []any{}
	seen := map[int64]bool{}
	if len(list(raw["list"])) > 500 {
		return r, fmt.Errorf("inspect node budget exceeded")
	}
	for _, v := range list(raw["list"]) {
		t := object(v)
		id := source.Int(t["node"])
		if id == 0 && schema == 3 {
			id = source.Int(t["talent"])
		}
		rank, max := source.Int(t["rank"]), source.Int(t["max"])
		if id <= 0 || seen[id] || rank < 1 || rank > max || max > 100 || text(t["name"], 200) == "" {
			return r, fmt.Errorf("invalid inspect talent")
		}
		seen[id] = true
		branch := ""
		if schema == 3 {
			branch = text(object(object(raw["trees"])[source.Text(t["tree"])])["name"], 40)
			if branch == "" {
				branch = text(object(object(raw["trees"])[strconv.FormatInt(source.Int(t["tree"]), 10)])["name"], 40)
			}
		}
		groups := list(t["groups"])
		if len(groups) > 50 {
			groups = groups[:50]
		}
		nodes = append(nodes, map[string]any{"node": id, "tree": nullable(t["tree"]), "spell": nullable(t["spell"]), "branch": branch, "name": text(t["name"], 200), "rank": rank, "max": max, "x": t["x"], "y": t["y"], "entry": nullable(t["entry"]), "definition": nullable(t["definition"]), "groups": groups})
	}
	if talents == "" && len(nodes) == 0 && !(edition == "mop-classic" && source.Int(raw["spec"]) > 0) {
		return r, fmt.Errorf("inspect contains no build")
	}
	name := text(raw["name"], 200)
	realm, faction, observerRealm, observerFaction, zone, client, locale := "", "", "", "", "", "", ""
	if schema >= 2 {
		realm = text(raw["realm"], 200)
		faction = text(raw["faction"], 200)
		if faction != "Alliance" && faction != "Horde" && faction != "Neutral" {
			faction = ""
		}
		observerRealm = text(raw["observerRealm"], 200)
		observerFaction = text(raw["observerFaction"], 200)
		zone = text(raw["observerZone"], 200)
		client = text(raw["clientBuild"], 40)
		locale = text(raw["locale"], 10)
	} else {
		name = strings.Replace(name, "-", " ", 1)
	}
	rawName := text(raw["rawName"], 200)
	if rawName == "" {
		rawName = text(raw["name"], 200)
	}
	g := gear(raw["gear"])
	var gj any
	if len(g) > 0 {
		gj = source.JSON(g)
	}
	r.nodes = nodes
	r.row = map[string]any{"source_game": edition, "guid": raw["guid"], "captured_at": ts, "raw_name": rawName, "name": name, "realm": nilText(realm), "faction": nilText(faction), "observer_realm": nilText(observerRealm), "observer_faction": nilText(observerFaction), "observer_zone": nilText(zone), "class_file": class, "race": text(raw["race"], 200), "level": level, "guild": text(raw["guild"], 200), "raw_spec_id": nullable(raw["spec"]), "raw_role": text(raw["role"], 30), "import_string": talents, "schema_version": schema, "client_build": client, "locale": locale, "game": nil, "character_key": nil, "match_status": "unmatched", "collector": "NameplateInspect", "nodes_json": source.JSON(nodes), "raw_json": source.JSON(raw), "gear_json": gj}
	return r, nil
}
func Prepare(_ context.Context, in staging.Submission) ([]ingest.Apply, error) {
	var raws []any
	region := ""
	if strings.HasPrefix(strings.TrimSpace(string(in.Payload)), "{") {
		var b map[string]any
		d := json.NewDecoder(strings.NewReader(string(in.Payload)))
		d.UseNumber()
		if err := d.Decode(&b); err != nil {
			return nil, err
		}
		if v := source.Text(b["source"]); v != "" && v != in.Edition {
			return nil, fmt.Errorf("inspect source mismatch")
		}
		region = source.Text(b["region"])
		raws = list(b["records"])
	} else {
		g, err := savedlua.Parse(in.Payload)
		if err != nil {
			return nil, err
		}
		db := object(g["NameplateInspectDB"])
		keys := make([]string, 0, len(db))
		for k := range db {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			if !strings.HasPrefix(k, "Player-") {
				continue
			}
			raw := object(db[k])
			flavor := source.Text(raw["flavor"])
			e := map[string]string{"classic-era": "classic", "tbc-anniversary": "classic-progression"}[flavor]
			if e == "" {
				e = flavor
			}
			if e == "" {
				e = "classic-beta"
			}
			if e != in.Edition {
				continue
			}
			raw["guid"] = k
			raws = append(raws, raw)
		}
	}
	if len(raws) > 100000 {
		return nil, fmt.Errorf("inspect record budget exceeded")
	}
	records := []record{}
	for _, v := range raws {
		raw := object(v)
		if nested := object(raw["raw"]); len(nested) > 0 {
			raw = nested
		}
		r, err := normalize(raw, in.Edition, region)
		if err != nil {
			return nil, err
		}
		records = append(records, r)
	}
	sort.SliceStable(records, func(i, j int) bool {
		a, b := records[i].row, records[j].row
		if source.Text(a["guid"]) != source.Text(b["guid"]) {
			return source.Text(a["guid"]) < source.Text(b["guid"])
		}
		return source.Int(a["captured_at"]) < source.Int(b["captured_at"])
	})
	var plans []ingest.Apply
	for start := 0; start < len(records); start += 50 {
		end := start + 50
		if end > len(records) {
			end = len(records)
		}
		batch := records[start:end]
		plans = append(plans, func(ctx context.Context, tx pgx.Tx) (int64, error) {
			inputs := make([]identity.Character, len(batch))
			rows := make([]map[string]any, len(batch))
			for i, r := range batch {
				row := map[string]any{}
				for k, v := range r.row {
					row[k] = v
				}
				rows[i] = row
				// Narrow incoming-name lookup retains the legacy optional census link. No full edition scan.
				found, err := tx.Query(ctx, `SELECT c.game,c.character_key,c.realm,cr.region FROM marketlens_import.characters c JOIN marketlens_import.census_collection_realms cr USING(game) WHERE c.source_game=$1 AND lower(c.name)=lower($2) AND c.class_file=$3 AND ($4='' OR lower(c.race)=lower($4)) AND ($5='' OR wc.realm_key(c.realm)=wc.realm_key($5)) AND ($6='' OR cr.region=$6) AND ($7='' OR c.game LIKE '%-'||$7) ORDER BY c.last_seen DESC LIMIT 100`, in.Edition, row["name"], row["class_file"], source.Text(row["race"]), source.Text(row["realm"]), r.region, source.Text(row["faction"]))
				if err != nil {
					return 0, err
				}
				type match struct{ game, key, realm, region string }
				var matches []match
				unique := map[string]bool{}
				for found.Next() {
					var m match
					if err = found.Scan(&m.game, &m.key, &m.realm, &m.region); err != nil {
						found.Close()
						return 0, err
					}
					matches = append(matches, m)
					unique[m.key] = true
				}
				err = found.Err()
				found.Close()
				if err != nil {
					return 0, err
				}
				reg, realm := r.region, source.Text(row["realm"])
				if len(unique) == 1 {
					m := matches[0]
					row["game"], row["character_key"] = m.game, m.key
					row["match_status"] = "legacy-name"
					if source.Int(row["schema_version"]) >= 2 {
						row["match_status"] = "context-name"
					}
					if reg == "" {
						reg = m.region
					}
					if realm == "" {
						realm = m.realm
					}
				} else if len(unique) > 1 {
					row["match_status"] = "ambiguous"
				}
				if reg != "us" && reg != "eu" && reg != "kr" && reg != "tw" && reg != "cn" {
					return 0, fmt.Errorf("inspect lacks unambiguous region provenance")
				}
				if in.Edition == "forever" || in.Edition == "classic-beta" {
					realm = ""
				} else if realm == "" {
					return 0, fmt.Errorf("inspect lacks unambiguous realm provenance")
				}
				inputs[i] = identity.Character{Edition: in.Edition, Region: reg, Realm: realm, Name: source.Text(row["name"])}
			}
			ids, err := identity.ResolveCharacters(ctx, tx, inputs)
			if err != nil {
				return 0, err
			}
			var changed int64
			var activity source.Activity
			for i, row := range rows {
				row["identity_id"] = ids[i]
				var schema int64
				var priorGear *string
				err = tx.QueryRow(ctx, `SELECT schema_version,gear_json FROM marketlens_import.character_inspects WHERE source_game=$1 AND guid=$2 AND captured_at=$3 FOR UPDATE`, in.Edition, row["guid"], row["captured_at"]).Scan(&schema, &priorGear)
				if err != nil && err != pgx.ErrNoRows {
					return 0, err
				}
				if err == nil {
					if source.Int(row["schema_version"]) < schema {
						continue
					}
					if row["gear_json"] == nil && priorGear != nil {
						row["gear_json"] = *priorGear
					}
				}
				n, err := source.Upsert(ctx, tx, "character_inspects", []string{"source_game", "guid", "captured_at"}, row, "")
				if err != nil {
					return 0, err
				}
				changed += n
				if n > 0 {
					activity.Add(ids[i], source.Int(row["captured_at"]))
					for _, v := range batch[i].nodes {
						t := object(v)
						node := map[string]any{"source_game": in.Edition, "guid": row["guid"], "captured_at": row["captured_at"], "node_id": t["node"], "tree_id": t["tree"], "spell_id": t["spell"], "name": t["name"], "rank": t["rank"], "max_rank": t["max"], "x": t["x"], "y": t["y"], "entry_id": t["entry"], "definition_id": t["definition"], "groups_json": source.JSON(t["groups"])}
						if _, err = source.Upsert(ctx, tx, "inspect_talents", []string{"source_game", "guid", "captured_at", "node_id"}, node, ""); err != nil {
							return 0, err
						}
					}
					if err = feed.Emit(ctx, tx, "inspect", in.Edition, []string{strconv.FormatInt(ids[i], 10)}); err != nil {
						return 0, err
					}
				}
			}
			return changed, activity.Record(ctx, tx, in.Edition, true)
		})
	}
	return plans, nil
}
