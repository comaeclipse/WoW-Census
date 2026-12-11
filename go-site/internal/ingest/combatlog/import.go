package combatlog

import (
	"context"
	"fmt"
	"github.com/jackc/pgx/v5"
	"path/filepath"
	"sort"
	"strings"
	"wowcensus.io/go-site/internal/ingest"
	"wowcensus.io/go-site/internal/ingest/source"
	"wowcensus.io/go-site/internal/ingest/staging"
	"wowcensus.io/go-site/internal/worker/feed"
)

const Kind = "combatlog_v1"

type fact struct {
	table string
	keys  []string
	row   map[string]any
}

func FileKey(payload []byte, filename string) string {
	head := payload
	if i := strings.IndexByte(string(payload), '\n'); i >= 0 {
		head = payload[:i+1]
	}
	b := append([]byte{}, head...)
	b = append(b, 0x1f)
	b = append(b, filepath.Base(filename)...)
	return staging.Hash(b)
}
func Prepare(_ context.Context, in staging.Submission) ([]ingest.Apply, error) {
	if in.Filename == "" {
		return nil, fmt.Errorf("combat-log filename required for stable file key")
	}
	sg := map[string]string{"anniversary": "classic-progression", "classic": "mop-classic", "classic_era": "classic"}[in.Edition]
	if sg == "" {
		sg = in.Edition
	}
	if !contains(sg, "forever classic-beta retail classic-progression mop-classic classic sod hardcore") {
		return nil, fmt.Errorf("invalid combat edition")
	}
	d, err := parse(in.Payload)
	if err != nil {
		return nil, err
	}
	cs, err := parseClassSpells(in.Payload)
	if err != nil {
		return nil, err
	}
	key, hash := FileKey(in.Payload, in.Filename), staging.Hash(in.Payload)
	var facts []fact
	add := func(table string, keys []string, row map[string]any) {
		row["file_key"], row["source_game"], row["content_sha256"] = key, sg, hash
		facts = append(facts, fact{"ingest_combatlog_npc_" + table, append([]string{"file_key", "content_sha256"}, keys...), row})
	}
	for k, v := range cs {
		facts = append(facts, fact{
			table: "ingest_combatlog_class_spells",
			keys:  []string{"file_key", "content_sha256", "class_file", "level", "mode", "spell_id", "name", "periodic"},
			row: map[string]any{
				"file_key": key, "source_game": sg, "content_sha256": hash,
				"class_file": k.ClassFile, "level": k.Level, "mode": k.Mode,
				"spell_id": k.SpellID, "name": k.Name, "periodic": k.Periodic,
				"events": v.Events, "amount": v.Amount, "crits": v.Crits,
				"low": v.Low, "high": v.High, "overheal": v.Overheal,
			},
		})
	}
	for n, v := range d.Names {
		add("names", []string{"npc_id"}, map[string]any{"npc_id": n, "name": v.Name, "deaths": v.Deaths, "first_seen": v.First, "last_seen": v.Last})
	}
	for k, v := range d.Levels {
		add("levels", []string{"npc_id", "level"}, map[string]any{"npc_id": k.NPC, "level": k.Value, "sightings": v.N, "min_hp": v.Min, "max_hp": v.Max, "armor": v.Armor})
	}
	for k, v := range d.Abilities {
		if v.Name == "" {
			continue
		}
		add("abilities", []string{"npc_id", "spell_id"}, map[string]any{"npc_id": k.NPC, "spell_id": k.Value, "ability": v.Name, "school": v.School, "casts": v.Casts, "hits": v.Hits, "crits": v.Crits, "misses": v.Misses, "min_dmg": v.Min, "max_dmg": v.Max, "total_dmg": v.Total})
	}
	for k, v := range d.Places {
		var name any
		if n, ok := d.MapNames[k.Value]; ok {
			name = n
		}
		add("places", []string{"npc_id", "ui_map_id"}, map[string]any{"npc_id": k.NPC, "ui_map_id": k.Value, "map_name": name, "sightings": v})
	}
	for k, v := range d.Instances {
		add("instances", []string{"npc_id", "instance_id"}, map[string]any{"npc_id": k.NPC, "instance_id": k.Value, "sightings": v})
	}
	for k, v := range d.Mechanics {
		if v.Name == "" || v.Starts+v.Interrupted+v.Summons+v.GapN+v.Debuffs+v.Volleys == 0 {
			continue
		}
		add("mechanics", []string{"npc_id", "spell_id"}, map[string]any{"npc_id": k.NPC, "spell_id": k.Value, "ability": v.Name, "starts": v.Starts, "interrupted": v.Interrupted, "summons": v.Summons, "summon_name": v.Summon, "gap_sum_ms": v.GapSum, "gap_n": v.GapN, "debuffs": v.Debuffs, "debuff_max_stack": v.MaxStack, "debuff_ms_sum": v.DebuffSum, "debuff_n": v.DebuffN, "debuff_max_ms": v.DebuffMax, "volleys": v.Volleys, "volley_hits": v.VolleyHits})
	}
	sort.Slice(facts, func(i, j int) bool {
		if facts[i].table != facts[j].table {
			return facts[i].table < facts[j].table
		}
		return source.JSON(facts[i].row) < source.JSON(facts[j].row)
	})
	plans := []ingest.Apply{func(ctx context.Context, tx pgx.Tx) (int64, error) {
		_, err := tx.Exec(ctx, `INSERT INTO marketlens_import.combatlog_files(file_key,source_game,events,npcs) VALUES($1,$2,0,0) ON CONFLICT DO NOTHING`, key, sg)
		if err != nil {
			return 0, err
		}
		var edition string
		if err = tx.QueryRow(ctx, `SELECT source_game FROM marketlens_import.combatlog_files WHERE file_key=$1`, key).Scan(&edition); err != nil {
			return 0, err
		}
		if edition != sg {
			return 0, fmt.Errorf("combat-log key has conflicting edition provenance")
		}
		return 0, nil
	}}
	for start := 0; start < len(facts); start += 100 {
		end := min(start+100, len(facts))
		batch := facts[start:end]
		plans = append(plans, func(ctx context.Context, tx pgx.Tx) (int64, error) {
			var changed int64
			for _, f := range batch {
				n, err := source.Upsert(ctx, tx, f.table, f.keys, f.row, "")
				if err != nil {
					return 0, err
				}
				changed += n
			}
			return changed, nil
		})
	}
	plans = append(plans, func(ctx context.Context, tx pgx.Tx) (int64, error) {
		n, err := source.Upsert(ctx, tx, "combatlog_files", []string{"file_key"}, map[string]any{"file_key": key, "source_game": sg, "content_sha256": hash, "first_event": d.First, "last_event": d.Last, "events": d.Events, "npcs": len(d.Names)}, "excluded.events>=combatlog_files.events")
		if err != nil {
			return 0, err
		}
		if n > 0 {
			err = feed.Emit(ctx, tx, "combatlog", sg, []string{key})
		}
		return n, err
	})
	return plans, nil
}
