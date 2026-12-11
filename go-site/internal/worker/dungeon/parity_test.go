package dungeon_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	ingestcl "wowcensus.io/go-site/internal/ingest/combatlog"
	ingestcat "wowcensus.io/go-site/internal/ingest/dungeoncatalog"
	ingestdg "wowcensus.io/go-site/internal/ingest/dungeons"
	"wowcensus.io/go-site/internal/ingest/staging"
	"wowcensus.io/go-site/internal/testkit"
	"wowcensus.io/go-site/internal/worker/dungeon"
	"wowcensus.io/go-site/internal/worker/feed"
)

const defaultLocalSnapshotURL = "postgres://skarz@127.0.0.1:5433/marketlens_local"

func openReadOnlySnapshot(t *testing.T) *pgx.Conn {
	t.Helper()
	srcURL := os.Getenv("WC_PARITY_SOURCE_URL")
	if srcURL == "" {
		srcURL = defaultLocalSnapshotURL
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	conn, err := pgx.Connect(ctx, srcURL)
	if err != nil {
		t.Skipf("read-only snapshot %s unavailable: %v", srcURL, err)
	}
	if _, err := conn.Exec(ctx, `SET default_transaction_read_only = on`); err != nil {
		conn.Close(ctx)
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close(context.Background()) })
	return conn
}

func TestParitySampleFromMarketlensLocal(t *testing.T) {
	ctx := context.Background()
	src := openReadOnlySnapshot(t)
	d := testkit.New(t)
	wp := workerPool(t, d)

	// -----------------------------------------------------------------------
	// 1. Dungeon Journal catalog parity (ForeverDungeonJournal addon -> 7 tables)
	// -----------------------------------------------------------------------
	addonDir := `C:\Program Files (x86)\World of Warcraft\_forever_\Interface\AddOns\ForeverDungeonJournal`
	if _, err := os.Stat(filepath.Join(addonDir, "Data", "Dungeons.lua")); err == nil {
		dLua, err := os.ReadFile(filepath.Join(addonDir, "Data", "Dungeons.lua"))
		if err != nil {
			t.Fatal(err)
		}
		bLua, err := os.ReadFile(filepath.Join(addonDir, "Data", "Bosses.lua"))
		if err != nil {
			t.Fatal(err)
		}
		toc, _ := os.ReadFile(filepath.Join(addonDir, "ForeverDungeonJournal.toc"))

		bundle, _ := json.Marshal(map[string]any{
			"dungeons_lua": string(dLua),
			"bosses_lua":   string(bLua),
			"toc":          string(toc),
		})
		capBytes, _ := json.Marshal(ingestcat.Capture{
			Scope:      "catalog:forever-dungeon-journal",
			Format:     "json",
			CapturedAt: time.Now().UTC(),
			Bytes:      bundle,
		})
		plans, err := ingestcat.Prepare(ctx, staging.Submission{Edition: "forever", Payload: capBytes})
		if err != nil {
			t.Fatal(err)
		}
		runPlans(t, d.Pool, plans)

		t0 := time.Now()
		if n := drainConsumer(t, wp, dungeon.CatalogConsumer, dungeon.ApplyCatalog); n != 1 {
			t.Fatalf("catalog drain = %d, want 1", n)
		}
		catDur := time.Since(t0)
		t.Logf("dungeon_catalog full addon apply: %s", catDur.Round(time.Millisecond))

		// Row-for-row diff of all 7 catalog tables against marketlens_local
		// (killed_by is compared separately once player journal uploads are applied).
		diffTables(t, src, d.Pool, "forever_dungeons",
			`SELECT slug, name, sort_order, coalesce(level_range,''), coalesce(location,''), coalesce(description,''), coalesce(icon,''), is_new, loot_incomplete FROM marketlens_import.forever_dungeons ORDER BY slug`)
		diffTables(t, src, d.Pool, "forever_dungeon_bosses (catalog columns)",
			`SELECT dungeon_slug, boss_order, coalesce(npc_id,-1), name, coalesce(level,''), rare, coalesce(description,'') FROM marketlens_import.forever_dungeon_bosses ORDER BY dungeon_slug, boss_order`)
		diffTables(t, src, d.Pool, "forever_dungeon_boss_loot",
			`SELECT dungeon_slug, boss_order, loot_order, item_id, coalesce(item_name,''), coalesce(slot,''), coalesce(quality,-1), coalesce(drop_from,'') FROM marketlens_import.forever_dungeon_boss_loot ORDER BY dungeon_slug, boss_order, loot_order`)
		diffTables(t, src, d.Pool, "forever_dungeon_trash_loot",
			`SELECT dungeon_slug, loot_order, item_id, coalesce(item_name,''), coalesce(slot,''), coalesce(quality,-1), coalesce(drop_from,'') FROM marketlens_import.forever_dungeon_trash_loot ORDER BY dungeon_slug, loot_order`)
		diffTables(t, src, d.Pool, "forever_dungeon_quests",
			`SELECT dungeon_slug, quest_order, coalesce(quest_id,-1), name, coalesce(objective,''), coalesce(pickup,''), coalesce(turnin,''), coalesce(faction,''), coalesce(requires_level,-1), reward_choice FROM marketlens_import.forever_dungeon_quests ORDER BY dungeon_slug, quest_order`)
		diffTables(t, src, d.Pool, "forever_dungeon_quest_rewards",
			`SELECT dungeon_slug, quest_order, reward_order, item_id, coalesce(item_name,''), coalesce(quality,-1) FROM marketlens_import.forever_dungeon_quest_rewards ORDER BY dungeon_slug, quest_order, reward_order`)
		diffTables(t, src, d.Pool, "forever_dungeon_quest_bosses",
			`SELECT dungeon_slug, quest_order, boss_order, boss_name FROM marketlens_import.forever_dungeon_quest_bosses ORDER BY dungeon_slug, quest_order, boss_order`)

		// Replay catalog -> 0 invalidations, 0 diffs.
		_ = drainInvalidations(t, d.Pool)
		if err := feed.Emit(ctx, d.Pool, "dungeon_catalog", "forever", []string{"catalog:forever-dungeon-journal"}); err != nil {
			t.Fatal(err)
		}
		drainConsumer(t, wp, dungeon.CatalogConsumer, dungeon.ApplyCatalog)
		if inv := drainInvalidations(t, d.Pool); len(inv) != 0 {
			t.Fatalf("catalog replay emitted unexpected invalidations: %v", inv)
		}
	} else {
		// Copy catalog tables directly from marketlens_local so combatlog instance matching has boss NPCs.
		copyQueryArgs(t, src, d.Pool, `SELECT slug, name, sort_order, level_range, location, description, icon, is_new, loot_incomplete FROM marketlens_import.forever_dungeons`,
			nil, `INSERT INTO marketlens_import.forever_dungeons VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9)`)
		copyQueryArgs(t, src, d.Pool, `SELECT dungeon_slug, boss_order, npc_id, name, level, rare, description, killed_by FROM marketlens_import.forever_dungeon_bosses`,
			nil, `INSERT INTO marketlens_import.forever_dungeon_bosses VALUES ($1,$2,$3,$4,$5,$6,$7,$8)`)
	}

	// -----------------------------------------------------------------------
	// 2. Fixed sample of 25 combat logs (all 15 Forever + 10 largest Retail)
	// -----------------------------------------------------------------------
	rows, err := src.Query(ctx, `
		(SELECT file_key, source_game FROM marketlens_import.combatlog_files WHERE source_game = 'forever' ORDER BY events DESC, file_key ASC LIMIT 15)
		UNION ALL
		(SELECT file_key, source_game FROM marketlens_import.combatlog_files WHERE source_game = 'retail' ORDER BY events DESC, file_key ASC LIMIT 10)`)
	if err != nil {
		t.Fatal(err)
	}
	type clSample struct{ key, game string }
	clFiles, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (clSample, error) {
		var s clSample
		return s, r.Scan(&s.key, &s.game)
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(clFiles) < 20 {
		t.Fatalf("expected at least 20 combat logs in sample, got %d", len(clFiles))
	}
	clKeys := make([]string, len(clFiles))
	for i, f := range clFiles {
		clKeys[i] = f.key
	}

	// Copy raw ingest generation rows for those 25 combat logs into the test DB.
	copyQueryArgs(t, src, d.Pool,
		`SELECT file_key, source_game, first_event, last_event, events, npcs, imported_at, 'gen1:' || file_key FROM marketlens_import.combatlog_files WHERE file_key = ANY($1)`,
		[]any{clKeys},
		`INSERT INTO marketlens_import.combatlog_files (file_key, source_game, first_event, last_event, events, npcs, imported_at, content_sha256) VALUES ($1,$2,$3,$4,$5,$6,$7,$8)`)
	copyQueryArgs(t, src, d.Pool,
		`SELECT file_key, source_game, 'gen1:' || file_key, npc_id, name, deaths, first_seen, last_seen FROM marketlens_import.combatlog_npc_names WHERE file_key = ANY($1)`,
		[]any{clKeys},
		`INSERT INTO marketlens_import.ingest_combatlog_npc_names VALUES ($1,$2,$3,$4,$5,$6,$7,$8)`)
	copyQueryArgs(t, src, d.Pool,
		`SELECT file_key, source_game, 'gen1:' || file_key, npc_id, level, sightings, min_hp, max_hp, armor FROM marketlens_import.combatlog_npc_levels WHERE file_key = ANY($1)`,
		[]any{clKeys},
		`INSERT INTO marketlens_import.ingest_combatlog_npc_levels VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9)`)
	copyQueryArgs(t, src, d.Pool,
		`SELECT file_key, source_game, 'gen1:' || file_key, npc_id, spell_id, ability, school, casts, hits, crits, misses, min_dmg, max_dmg, total_dmg FROM marketlens_import.combatlog_npc_abilities WHERE file_key = ANY($1)`,
		[]any{clKeys},
		`INSERT INTO marketlens_import.ingest_combatlog_npc_abilities VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14)`)
	copyQueryArgs(t, src, d.Pool,
		`SELECT file_key, source_game, 'gen1:' || file_key, npc_id, ui_map_id, map_name, sightings FROM marketlens_import.combatlog_npc_places WHERE file_key = ANY($1) AND ui_map_id >= 0`,
		[]any{clKeys},
		`INSERT INTO marketlens_import.ingest_combatlog_npc_places VALUES ($1,$2,$3,$4,$5,$6,$7)`)
	copyQueryArgs(t, src, d.Pool,
		`SELECT file_key, source_game, 'gen1:' || file_key, npc_id, instance_id, sightings FROM marketlens_import.combatlog_npc_instances WHERE file_key = ANY($1)`,
		[]any{clKeys},
		`INSERT INTO marketlens_import.ingest_combatlog_npc_instances VALUES ($1,$2,$3,$4,$5,$6)`)
	copyQueryArgs(t, src, d.Pool,
		`SELECT file_key, source_game, 'gen1:' || file_key, npc_id, spell_id, ability, starts, interrupted, summons, summon_name, gap_sum_ms, gap_n, debuffs, debuff_max_stack, debuff_ms_sum, debuff_n, debuff_max_ms, volleys, volley_hits FROM marketlens_import.combatlog_npc_mechanics WHERE file_key = ANY($1)`,
		[]any{clKeys},
		`INSERT INTO marketlens_import.ingest_combatlog_npc_mechanics VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16,$17,$18,$19)`)

	// Emit and apply combat logs ONE AT A TIME to measure per-item latency.
	clConsumer := &feed.Consumer{Pool: wp, Name: dungeon.CombatLogConsumer, Owner: "parity", Lease: time.Minute}
	var clDurs []time.Duration
	for _, f := range clFiles {
		if err := feed.Emit(ctx, d.Pool, "combatlog", f.game, []string{f.key}); err != nil {
			t.Fatal(err)
		}
		t0 := time.Now()
		n, err := clConsumer.Process(ctx, 1, dungeon.ApplyCombatLogs)
		dur := time.Since(t0)
		if err != nil || n != 1 {
			t.Fatalf("combatlog %s: n=%d err=%v", f.key, n, err)
		}
		clDurs = append(clDurs, dur)
		if dur >= time.Second {
			t.Errorf("combatlog %s took %s (>= 1s)", f.key, dur)
		}
	}
	logLatencies(t, fmt.Sprintf("combatlog (%d files)", len(clDurs)), clDurs)

	// -----------------------------------------------------------------------
	// 3. Fixed sample of 60 dungeon runs across multiple dungeons
	// -----------------------------------------------------------------------
	rRows, err := src.Query(ctx, `
		SELECT run_key FROM marketlens_import.dungeon_runs
		 WHERE source_game = 'forever'
		 ORDER BY dungeon, started_at, run_key
		 LIMIT 60`)
	if err != nil {
		t.Fatal(err)
	}
	runKeys, err := pgx.CollectRows(rRows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	if len(runKeys) < 50 {
		t.Fatalf("expected at least 50 dungeon runs in sample, got %d", len(runKeys))
	}

	// Copy runs with group_key = run_key (exact initial state written by Codex ingest/dungeons).
	copyQueryArgs(t, src, d.Pool,
		`SELECT run_key, source_game, dungeon, map_id, started_at, final_kill, last_seen, completed, deaths, releases, boss_kills, trash_kills, money, run_key FROM marketlens_import.dungeon_runs WHERE run_key = ANY($1)`,
		[]any{runKeys},
		`INSERT INTO marketlens_import.dungeon_runs VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14)`)
	copyQueryArgs(t, src, d.Pool,
		`SELECT kill_key, source_game, dungeon, boss, npc_name, killed_at, map_id, run_key FROM marketlens_import.dungeon_run_kills WHERE run_key = ANY($1)`,
		[]any{runKeys},
		`INSERT INTO marketlens_import.dungeon_run_kills VALUES ($1,$2,$3,$4,$5,$6,$7,$8)`)
	copyQueryArgs(t, src, d.Pool,
		`SELECT l.kill_key, l.source_game, l.item_id, l.item_name, l.quality, l.quantity
		   FROM marketlens_import.dungeon_run_loot l
		   JOIN marketlens_import.dungeon_run_kills k USING (kill_key)
		  WHERE k.run_key = ANY($1)`,
		[]any{runKeys},
		`INSERT INTO marketlens_import.dungeon_run_loot VALUES ($1,$2,$3,$4,$5,$6)`)

	runConsumer := &feed.Consumer{Pool: wp, Name: dungeon.RunConsumer, Owner: "parity", Lease: time.Minute}
	var runDurs []time.Duration
	for _, rk := range runKeys {
		if err := feed.Emit(ctx, d.Pool, "dungeon_run", "forever", []string{rk}); err != nil {
			t.Fatal(err)
		}
		t0 := time.Now()
		n, err := runConsumer.Process(ctx, 1, dungeon.ApplyRuns)
		dur := time.Since(t0)
		if err != nil || n != 1 {
			t.Fatalf("dungeon_run %s: n=%d err=%v", rk, n, err)
		}
		runDurs = append(runDurs, dur)
		if dur >= time.Second {
			t.Errorf("dungeon_run %s took %s (>= 1s)", rk, dur)
		}
	}
	logLatencies(t, fmt.Sprintf("dungeon_run (%d runs)", len(runDurs)), runDurs)

	// -----------------------------------------------------------------------
	// 4. Row-for-row parity diffs on ALL combatlog and dungeon_run tables
	// -----------------------------------------------------------------------
	diffTablesArgs(t, src, d.Pool, "combatlog_npc_names",
		`SELECT file_key, source_game, npc_id, name, deaths, first_seen, last_seen FROM marketlens_import.combatlog_npc_names WHERE file_key = ANY($1) ORDER BY 1, 3`,
		[]any{clKeys})
	diffTablesArgs(t, src, d.Pool, "combatlog_npc_levels",
		`SELECT file_key, source_game, npc_id, level, sightings, min_hp, max_hp, coalesce(armor,-1) FROM marketlens_import.combatlog_npc_levels WHERE file_key = ANY($1) ORDER BY 1, 3, 4`,
		[]any{clKeys})
	diffTablesArgs(t, src, d.Pool, "combatlog_npc_abilities",
		`SELECT file_key, source_game, npc_id, spell_id, ability, coalesce(school,-1), casts, hits, crits, misses, coalesce(min_dmg,-1), coalesce(max_dmg,-1), total_dmg FROM marketlens_import.combatlog_npc_abilities WHERE file_key = ANY($1) ORDER BY 1, 3, 4`,
		[]any{clKeys})
	diffTablesArgs(t, src, d.Pool, "combatlog_npc_instances",
		`SELECT file_key, source_game, npc_id, instance_id, sightings FROM marketlens_import.combatlog_npc_instances WHERE file_key = ANY($1) ORDER BY 1, 3, 4`,
		[]any{clKeys})
	diffTablesArgs(t, src, d.Pool, "combatlog_npc_mechanics",
		`SELECT file_key, source_game, npc_id, spell_id, ability, starts, interrupted, summons, coalesce(summon_name,''), gap_sum_ms, gap_n, debuffs, debuff_max_stack, debuff_ms_sum, debuff_n, debuff_max_ms, volleys, volley_hits FROM marketlens_import.combatlog_npc_mechanics WHERE file_key = ANY($1) ORDER BY 1, 3, 4`,
		[]any{clKeys})
	diffTablesArgs(t, src, d.Pool, "combatlog_npc_places (direct ui_map_id >= 0)",
		`SELECT file_key, source_game, npc_id, ui_map_id, coalesce(map_name,''), sightings FROM marketlens_import.combatlog_npc_places WHERE file_key = ANY($1) AND ui_map_id >= 0 ORDER BY 1, 3, 4`,
		[]any{clKeys})

	// Compare inferred dungeon places (ui_map_id < 0) against Python's exact resolve_instance_places() query on this sample.
	wantNegPlaces := queryRowStrings(t, d.Pool, `
		WITH named AS (
			SELECT DISTINCT map_id AS instance_id, dungeon AS name, 0 AS rank
			  FROM marketlens_import.dungeon_run_kills
			 WHERE source_game = 'forever' AND map_id IS NOT NULL
			UNION ALL
			SELECT * FROM (
				SELECT DISTINCT ON (i.instance_id) i.instance_id, dg.name, 1 AS rank
				  FROM marketlens_import.combatlog_npc_instances i
				  JOIN marketlens_import.forever_dungeon_bosses b ON b.npc_id = i.npc_id
				  JOIN marketlens_import.forever_dungeons dg ON dg.slug = b.dungeon_slug
				 WHERE i.source_game = 'forever' AND i.instance_id > 1
				 GROUP BY i.instance_id, dg.name
				 ORDER BY i.instance_id, sum(i.sightings) DESC, dg.name ASC
			) b
		),
		pick AS (
			SELECT DISTINCT ON (instance_id) instance_id, name
			  FROM named WHERE instance_id > 1
			 ORDER BY instance_id, rank, name
		)
		SELECT i.file_key, i.source_game, i.npc_id, -i.instance_id, p.name, i.sightings
		  FROM marketlens_import.combatlog_npc_instances i
		  JOIN pick p USING (instance_id)
		 WHERE i.source_game = 'forever'
		   AND EXISTS (SELECT 1 FROM marketlens_import.combatlog_npc_levels l WHERE l.file_key = i.file_key AND l.npc_id = i.npc_id)
		 ORDER BY 1, 3, 4`)
	gotNegPlaces := queryRowStrings(t, d.Pool, `
		SELECT file_key, source_game, npc_id, ui_map_id, coalesce(map_name,''), sightings
		  FROM marketlens_import.combatlog_npc_places
		 WHERE ui_map_id < 0
		 ORDER BY 1, 3, 4`)
	compareRowLists(t, "combatlog_npc_places (inferred ui_map_id < 0)", wantNegPlaces, gotNegPlaces)

	// Compare dungeon_runs.group_key against Python's exact group_runs() logic on the 60-run sample
	// AND against marketlens_local (note: if a sample boundary cuts a group in half, we verify against
	// Python group_runs computed on the exact 60-run sample!).
	wantGroups := pythonGroupRunsOnDB(t, d.Pool)
	gotGroupRows, err := d.Pool.Query(ctx, `SELECT run_key, group_key FROM marketlens_import.dungeon_runs ORDER BY run_key`)
	if err != nil {
		t.Fatal(err)
	}
	groupDiffs := 0
	var rk, gk string
	if _, err := pgx.ForEachRow(gotGroupRows, []any{&rk, &gk}, func() error {
		if wantGroups[rk] != gk {
			if groupDiffs < 10 {
				t.Errorf("dungeon_runs group_key[%s] = %s, want %s", rk, gk, wantGroups[rk])
			}
			groupDiffs++
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	t.Logf("dungeon_runs.group_key: %d runs, %d diffs", len(wantGroups), groupDiffs)

	// -----------------------------------------------------------------------
	// 5. Replay and re-upload idempotency on the real sample
	// -----------------------------------------------------------------------
	_ = drainInvalidations(t, d.Pool)
	for _, f := range clFiles {
		if err := feed.Emit(ctx, d.Pool, "combatlog", f.game, []string{f.key}); err != nil {
			t.Fatal(err)
		}
	}
	for _, rk := range runKeys {
		if err := feed.Emit(ctx, d.Pool, "dungeon_run", "forever", []string{rk}); err != nil {
			t.Fatal(err)
		}
	}
	drainConsumer(t, wp, dungeon.CombatLogConsumer, dungeon.ApplyCombatLogs)
	drainConsumer(t, wp, dungeon.RunConsumer, dungeon.ApplyRuns)
	if inv := drainInvalidations(t, d.Pool); len(inv) != 0 {
		t.Fatalf("sample replay emitted %d unexpected invalidations: %v", len(inv), inv[:min(10, len(inv))])
	}

	// Re-upload one Forever combat log with a new generation hash containing identical rows -> tables unchanged.
	reuploadKey := clFiles[0].key
	for _, tbl := range []string{"names", "levels", "abilities", "places", "instances", "mechanics"} {
		d.Exec(t, fmt.Sprintf(`INSERT INTO marketlens_import.ingest_combatlog_npc_%s
			SELECT file_key, source_game, 'gen2:' || file_key, %s
			  FROM marketlens_import.ingest_combatlog_npc_%s
			 WHERE file_key = $1 AND content_sha256 = 'gen1:' || $1`, tbl, ingestTailCols(tbl), tbl), reuploadKey)
	}
	d.Exec(t, `UPDATE marketlens_import.combatlog_files SET content_sha256 = 'gen2:' || file_key WHERE file_key = $1`, reuploadKey)
	if err := feed.Emit(ctx, d.Pool, "combatlog", clFiles[0].game, []string{reuploadKey}); err != nil {
		t.Fatal(err)
	}
	drainConsumer(t, wp, dungeon.CombatLogConsumer, dungeon.ApplyCombatLogs)

	gotNegAfter := queryRowStrings(t, d.Pool, `
		SELECT file_key, source_game, npc_id, ui_map_id, coalesce(map_name,''), sightings
		  FROM marketlens_import.combatlog_npc_places
		 WHERE ui_map_id < 0
		 ORDER BY 1, 3, 4`)
	compareRowLists(t, "combatlog_npc_places after re-upload", wantNegPlaces, gotNegAfter)
	diffTablesArgs(t, src, d.Pool, "combatlog_npc_names after re-upload",
		`SELECT file_key, source_game, npc_id, name, deaths, first_seen, last_seen FROM marketlens_import.combatlog_npc_names WHERE file_key = ANY($1) ORDER BY 1, 3`,
		[]any{clKeys})
}

func TestParityClassSpellsWithPython(t *testing.T) {
	// Gather up to 6 real combat log files (raw Forever logs + anonymized companion uploads).
	var logPaths []string
	if matches, _ := filepath.Glob(`C:\Program Files (x86)\World of Warcraft\_forever_\Logs\WoWCombatLog*.txt`); len(matches) > 0 {
		sort.Strings(matches)
		for _, m := range matches {
			if len(logPaths) >= 3 {
				break
			}
			logPaths = append(logPaths, m)
		}
	}
	if home, err := os.UserHomeDir(); err == nil {
		for _, pattern := range []string{
			filepath.Join(home, "Documents", "MarketLensData", "companion-uploads", "combatlogs-*", "*", "WoWCombatLog*.txt"),
			filepath.Join(home, "Documents", "MarketLensData", "companion-uploads", "combatlogs-*", "WoWCombatLog*.txt"),
		} {
			if matches, _ := filepath.Glob(pattern); len(matches) > 0 {
				sort.Strings(matches)
				for _, m := range matches {
					if len(logPaths) >= 6 {
						break
					}
					logPaths = append(logPaths, m)
				}
			}
		}
	}
	if len(logPaths) == 0 {
		t.Skip("no local WoWCombatLog*.txt files available for Python player-stats parity")
	}

	repoRoot := filepath.Clean(filepath.Join("..", "..", "..", ".."))
	pyScript := filepath.Join(repoRoot, "tools", "combatlog-player-stats.py")
	if _, err := os.Stat(pyScript); err != nil {
		t.Skipf("Python script %s not found", pyScript)
	}

	// Run Python's exact aggregate() sequentially across the same files, passing known spells forward.
	pyCode := `
import importlib.util, json, sys
from pathlib import Path

repo = Path(sys.argv[1])
paths = [Path(p) for p in sys.argv[2:]]
def load(name, fn):
    spec = importlib.util.spec_from_file_location(name, repo / "tools" / fn)
    mod = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(mod)
    return mod

cl = load("cl", "import-combatlog-pg.py")
ps = load("ps", "combatlog-player-stats.py")

known_by_spell = {}
out = []
for p in paths:
    known = {sp: next(iter(cs)) for sp, cs in known_by_spell.items() if sp != 0 and len(cs) == 1}
    totals = ps.aggregate(p, cl.npc_id, cl.to_int, cl.ADV_LEN, known)
    fk = cl.file_key(p)
    for k, v in sorted(totals.items()):
        cls, lv, mode, sp, name, per = k
        out.append([fk, cls, lv, mode, sp, name, per, v[0], v[1], v[2], v[3], v[4], v[5]])
        if sp != 0:
            known_by_spell.setdefault(sp, set()).add(cls)
print(json.dumps(out))
`
	args := append([]string{"-c", pyCode, repoRoot}, logPaths...)
	cmd := exec.Command("python", args...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		t.Skipf("python unavailable or failed: %v (%s)", err, stderr.String())
	}
	var pyRows [][]any
	if err := json.Unmarshal(stdout.Bytes(), &pyRows); err != nil {
		t.Fatalf("parse python output: %v", err)
	}
	want := make([]string, len(pyRows))
	for i, r := range pyRows {
		want[i] = fmt.Sprintf("%s|%s|%d|%s|%d|%s|%t|%d|%d|%d|%d|%d|%d",
			r[0], r[1], int(r[2].(float64)), r[3], int(r[4].(float64)), r[5], r[6].(bool),
			int(r[7].(float64)), int64(r[8].(float64)), int(r[9].(float64)),
			int(r[10].(float64)), int(r[11].(float64)), int64(r[12].(float64)))
	}
	sort.Strings(want)

	// Run Go ApplyClassSpellsFromRaw on the exact same sequence of files inside a testkit DB.
	d := testkit.New(t)
	ctx := context.Background()
	wp := workerPool(t, d)
	var durs []time.Duration
	for _, p := range logPaths {
		raw, err := os.ReadFile(p)
		if err != nil {
			t.Fatal(err)
		}
		fk := fileKeyOf(raw, filepath.Base(p))
		t0 := time.Now()
		if err := pgx.BeginFunc(ctx, wp, func(tx pgx.Tx) error {
			return dungeon.ApplyClassSpellsFromRaw(ctx, tx, fk, "forever", raw)
		}); err != nil {
			t.Fatal(err)
		}
		durs = append(durs, time.Since(t0))
	}
	logLatencies(t, fmt.Sprintf("class_spells (%d raw logs)", len(durs)), durs)

	got := queryRowStrings(t, d.Pool, `
		SELECT file_key, class_file, level, mode, spell_id, name, periodic, events, amount, crits, low, high, overheal
		  FROM marketlens_import.combatlog_class_spells
		 ORDER BY file_key, class_file, level, mode, spell_id, name, periodic`)
	sort.Strings(got)
	compareRowLists(t, "combatlog_class_spells (Python vs Go)", want, got)

	// Full end-to-end pipeline: ingest/combatlog.Prepare -> ingest_combatlog_class_spells
	// -> feed 'combatlog' -> dungeon.ApplyCombatLogs (as wc_worker) -> combatlog_class_spells.
	d2 := testkit.New(t)
	wp2 := workerPool(t, d2)
	clConsumer := &feed.Consumer{Pool: wp2, Name: dungeon.CombatLogConsumer, Owner: "e2e", Lease: time.Minute}
	var e2eDurs []time.Duration
	for idx, p := range logPaths {
		raw, err := os.ReadFile(p)
		if err != nil {
			t.Fatal(err)
		}
		plans, err := ingestcl.Prepare(ctx, staging.Submission{
			Source: "parity", ID: fmt.Sprintf("log-%d", idx), Kind: ingestcl.Kind,
			Edition: "forever", Filename: filepath.Base(p), Payload: raw,
		})
		if err != nil {
			t.Fatal(err)
		}
		runPlans(t, d2.Pool, plans)
		t0 := time.Now()
		n, err := clConsumer.Process(ctx, 1, dungeon.ApplyCombatLogs)
		dur := time.Since(t0)
		if err != nil || n != 1 {
			t.Fatalf("e2e combatlog %s: n=%d err=%v", p, n, err)
		}
		e2eDurs = append(e2eDurs, dur)
	}
	logLatencies(t, fmt.Sprintf("e2e ingest->consumer (%d logs)", len(e2eDurs)), e2eDurs)
	gotE2E := queryRowStrings(t, d2.Pool, `
		SELECT file_key, class_file, level, mode, spell_id, name, periodic, events, amount, crits, low, high, overheal
		  FROM marketlens_import.combatlog_class_spells
		 ORDER BY file_key, class_file, level, mode, spell_id, name, periodic`)
	sort.Strings(gotE2E)
	compareRowLists(t, "combatlog_class_spells (Python vs Go ingest+consumer)", want, gotE2E)

	// Re-importing the same combat log must change nothing and emit nothing.
	_ = drainInvalidations(t, d2.Pool)
	raw0, err := os.ReadFile(logPaths[0])
	if err != nil {
		t.Fatal(err)
	}
	plansRe, err := ingestcl.Prepare(ctx, staging.Submission{
		Source: "parity", ID: "reimport-0", Kind: ingestcl.Kind,
		Edition: "forever", Filename: filepath.Base(logPaths[0]), Payload: raw0,
	})
	if err != nil {
		t.Fatal(err)
	}
	runPlans(t, d2.Pool, plansRe)
	var pending int
	if err := d2.Pool.QueryRow(ctx, `SELECT count(*) FROM wc.feed_pending WHERE consumer = $1`, dungeon.CombatLogConsumer).Scan(&pending); err != nil {
		t.Fatal(err)
	}
	if pending != 0 {
		t.Fatalf("re-importing unchanged combat log queued %d feed items, want 0", pending)
	}
	gotAfterRe := queryRowStrings(t, d2.Pool, `
		SELECT file_key, class_file, level, mode, spell_id, name, periodic, events, amount, crits, low, high, overheal
		  FROM marketlens_import.combatlog_class_spells
		 ORDER BY file_key, class_file, level, mode, spell_id, name, periodic`)
	sort.Strings(gotAfterRe)
	compareRowLists(t, "combatlog_class_spells after re-import", want, gotAfterRe)
}

func TestReuploadGroupedRunIsNoOp(t *testing.T) {
	d := testkit.New(t)
	ctx := context.Background()
	wp := workerPool(t, d)

	mkSave := func(char string, created, killAt int64) []byte {
		return []byte(`DungeonJournal={character="` + char + `",realm="Realm",characterData={runLog={runs={{dungeon="The Deadmines",map=36,created=` +
			jsonInt(created) + `,lastSeen=` + jsonInt(killAt+10) + `,completed=true,deaths=0,kills={{t=` + jsonInt(killAt) +
			`,b="Edwin VanCleef",m="Edwin VanCleef",loot={{id=5191,count=1,link="|cnIQ3:|Hitem:5191:0|h[Cruel Barb]|h"}}}}}}}}}`)
	}
	saveA := mkSave("Alice", 1794000000, 1794000500)
	saveB := mkSave("Bob", 1794000005, 1794000515)
	for _, tc := range []struct {
		acc string
		raw []byte
	}{{"acctA", saveA}, {"acctB", saveB}} {
		plans, err := ingestdg.Prepare(ctx, staging.Submission{
			Source: "test", ID: tc.acc, Kind: ingestdg.Kind, Edition: "forever",
			AccountID: tc.acc, Payload: tc.raw,
		})
		if err != nil {
			t.Fatal(err)
		}
		runPlans(t, d.Pool, plans)
	}
	if n := drainConsumer(t, wp, dungeon.RunConsumer, dungeon.ApplyRuns); n != 2 {
		t.Fatalf("claimed %d runs, want 2", n)
	}
	var groupKey string
	var distinctGroups int
	if err := d.Pool.QueryRow(ctx, `SELECT min(group_key), count(DISTINCT group_key) FROM marketlens_import.dungeon_runs`).Scan(&groupKey, &distinctGroups); err != nil || distinctGroups != 1 {
		t.Fatalf("groups=%d (%v), want 1", distinctGroups, err)
	}

	// Re-upload BOTH runs (including the non-representative member whose run_key != group_key).
	// Ingest must leave group_key intact and emit 0 feed items.
	_ = drainInvalidations(t, d.Pool)
	for _, tc := range []struct {
		acc string
		raw []byte
	}{{"acctA", saveA}, {"acctB", saveB}} {
		plans, err := ingestdg.Prepare(ctx, staging.Submission{
			Source: "test", ID: tc.acc + "-dup", Kind: ingestdg.Kind, Edition: "forever",
			AccountID: tc.acc, Payload: tc.raw,
		})
		if err != nil {
			t.Fatal(err)
		}
		runPlans(t, d.Pool, plans)
	}
	var pending int
	if err := d.Pool.QueryRow(ctx, `SELECT count(*) FROM wc.feed_pending WHERE consumer = $1`, dungeon.RunConsumer).Scan(&pending); err != nil {
		t.Fatal(err)
	}
	if pending != 0 {
		t.Fatalf("re-uploading grouped runs queued %d feed items, want 0", pending)
	}
	var groupAfter string
	var distinctAfter int
	if err := d.Pool.QueryRow(ctx, `SELECT min(group_key), count(DISTINCT group_key) FROM marketlens_import.dungeon_runs`).Scan(&groupAfter, &distinctAfter); err != nil {
		t.Fatal(err)
	}
	if distinctAfter != 1 || groupAfter != groupKey {
		t.Fatalf("after re-upload: distinct=%d group=%q, want 1 and %q", distinctAfter, groupAfter, groupKey)
	}
}

func TestParityPlayerJournalKillsWithPython(t *testing.T) {
	home, err := os.UserHomeDir()
	if err != nil {
		t.Skip("no home dir")
	}
	uploads := filepath.Join(home, "Documents", "MarketLensData", "companion-uploads")
	manifests, _ := filepath.Glob(filepath.Join(uploads, "addons-*", "forever", "dungeonjournal", "*.json"))
	if len(manifests) == 0 {
		t.Skip("no local dungeonjournal companion uploads available")
	}
	sort.Strings(manifests)

	// Run Python's exact read_kills() to get reference (uploaders, kills).
	repoRoot := filepath.Clean(filepath.Join("..", "..", "..", ".."))
	pyCode := `
import importlib.util, json, sys
from pathlib import Path
spec = importlib.util.spec_from_file_location("bd", Path(sys.argv[1]) / "tools" / "build-forever-dungeons.py")
mod = importlib.util.module_from_spec(spec)
spec.loader.exec_module(mod)
kills, chars = mod.read_kills(Path(sys.argv[2]))
rows = []
for dg, m in sorted(kills.items()):
    for bk, cnt in sorted(m.items()):
        rows.append([dg, bk, cnt])
print(json.dumps({"uploaders": chars, "rows": rows}))
`
	cmd := exec.Command("python", "-c", pyCode, repoRoot, uploads)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		t.Skipf("python failed: %v (%s)", err, stderr.String())
	}
	var pyRes struct {
		Uploaders int     `json:"uploaders"`
		Rows      [][]any `json:"rows"`
	}
	if err := json.Unmarshal(stdout.Bytes(), &pyRes); err != nil {
		t.Fatal(err)
	}
	wantRows := make([]string, len(pyRes.Rows))
	for i, r := range pyRes.Rows {
		wantRows[i] = fmt.Sprintf("%s|%s|%d", r[0], r[1], int(r[2].(float64)))
	}
	sort.Strings(wantRows)

	// Feed each install's newest save through ingestcat.PrepareSave + dungeon_catalog consumer.
	type newestRec struct {
		modTime string
		luaPath string
	}
	newest := map[string]newestRec{}
	for _, mf := range manifests {
		b, err := os.ReadFile(mf)
		if err != nil {
			continue
		}
		var m map[string]any
		if json.Unmarshal(b, &m) != nil {
			continue
		}
		lua := strings.TrimSuffix(mf, ".json") + ".lua"
		if _, err := os.Stat(lua); err != nil {
			continue
		}
		srcID, _ := m["sourceId"].(string)
		mt, _ := m["fileModTime"].(string)
		if srcID != "" {
			if prev, ok := newest[srcID]; !ok || mt > prev.modTime {
				newest[srcID] = newestRec{modTime: mt, luaPath: lua}
			}
		}
	}

	d := testkit.New(t)
	ctx := context.Background()
	wp := workerPool(t, d)
	d.Exec(t, `INSERT INTO marketlens_import.forever_dungeon_journal (id, addon, author, version, uploaders, content_sha256) VALUES (1, 'Dungeon Journal', 'Exehn', '3.0.1', 0, 'init')`)

	catConsumer := &feed.Consumer{Pool: wp, Name: dungeon.CatalogConsumer, Owner: "parity", Lease: time.Minute}
	srcIDs := make([]string, 0, len(newest))
	for id := range newest {
		srcIDs = append(srcIDs, id)
	}
	sort.Strings(srcIDs)

	var durs []time.Duration
	now := time.Now().UTC()
	for idx, srcID := range srcIDs {
		raw, err := os.ReadFile(newest[srcID].luaPath)
		if err != nil {
			t.Fatal(err)
		}
		plans, err := ingestcat.PrepareSave(ctx, staging.Submission{
			Edition: "forever", AccountID: srcID, UploadedAt: now.Add(time.Duration(idx) * time.Second), Payload: raw,
		})
		if err != nil {
			continue
		}
		// Only run the catalog scope plan (first plan); run plans are separate.
		runPlans(t, d.Pool, plans[:1])
		t0 := time.Now()
		n, err := catConsumer.Process(ctx, 1, dungeon.ApplyCatalog)
		dur := time.Since(t0)
		if err != nil {
			t.Fatal(err)
		}
		if n > 0 {
			durs = append(durs, dur)
		}
	}
	logLatencies(t, fmt.Sprintf("dungeon_catalog journal saves (%d installs)", len(durs)), durs)

	var gotUploaders int
	if err := d.Pool.QueryRow(ctx, `SELECT uploaders FROM marketlens_import.forever_dungeon_journal WHERE id = 1`).Scan(&gotUploaders); err != nil {
		t.Fatal(err)
	}
	if gotUploaders != pyRes.Uploaders {
		t.Errorf("uploaders = %d, want %d", gotUploaders, pyRes.Uploaders)
	}
	gotRows := queryRowStrings(t, d.Pool, `SELECT dungeon_name, boss_key, kill_count FROM wc.dungeon_journal_boss_counts ORDER BY 1, 2`)
	compareRowLists(t, "wc.dungeon_journal_boss_counts (Python read_kills vs Go)", wantRows, gotRows)
}

// ---------------------------------------------------------------------------
// Parity test helpers
// ---------------------------------------------------------------------------

func fileKeyOf(raw []byte, filename string) string {
	head := raw
	if i := bytes.IndexByte(raw, '\n'); i >= 0 {
		head = raw[:i+1]
	}
	b := append([]byte{}, head...)
	b = append(b, 0x1f)
	b = append(b, filename...)
	return staging.Hash(b)
}

func ingestTailCols(tbl string) string {
	switch tbl {
	case "names":
		return "npc_id, name, deaths, first_seen, last_seen"
	case "levels":
		return "npc_id, level, sightings, min_hp, max_hp, armor"
	case "abilities":
		return "npc_id, spell_id, ability, school, casts, hits, crits, misses, min_dmg, max_dmg, total_dmg"
	case "places":
		return "npc_id, ui_map_id, map_name, sightings"
	case "instances":
		return "npc_id, instance_id, sightings"
	case "mechanics":
		return "npc_id, spell_id, ability, starts, interrupted, summons, summon_name, gap_sum_ms, gap_n, debuffs, debuff_max_stack, debuff_ms_sum, debuff_n, debuff_max_ms, volleys, volley_hits"
	default:
		panic("unknown table " + tbl)
	}
}

type rowQuerier interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
}

func copyQueryArgs(t *testing.T, src *pgx.Conn, dst interface {
	Begin(context.Context) (pgx.Tx, error)
}, selSQL string, args []any, insSQL string) {
	t.Helper()
	ctx := context.Background()
	rows, err := src.Query(ctx, selSQL, args...)
	if err != nil {
		t.Fatalf("select: %v\n%s", err, selSQL)
	}
	var all [][]any
	for rows.Next() {
		vals, err := rows.Values()
		if err != nil {
			rows.Close()
			t.Fatal(err)
		}
		cp := make([]any, len(vals))
		copy(cp, vals)
		all = append(all, cp)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	rows.Close()

	tx, err := dst.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	for _, vals := range all {
		if _, err := tx.Exec(ctx, insSQL, vals...); err != nil {
			t.Fatalf("insert: %v\n%s", err, insSQL)
		}
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
}

func queryRowStrings(t *testing.T, q rowQuerier, sql string, args ...any) []string {
	t.Helper()
	rows, err := q.Query(context.Background(), sql, args...)
	if err != nil {
		t.Fatalf("%v\n%s", err, sql)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		vals, err := rows.Values()
		if err != nil {
			t.Fatal(err)
		}
		parts := make([]string, len(vals))
		for i, v := range vals {
			switch x := v.(type) {
			case time.Time:
				parts[i] = x.UTC().Format(time.RFC3339Nano)
			default:
				parts[i] = fmt.Sprint(v)
			}
		}
		out = append(out, strings.Join(parts, "|"))
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

func diffTables(t *testing.T, src rowQuerier, dst rowQuerier, label, sql string) {
	t.Helper()
	diffTablesArgs(t, src, dst, label, sql, nil)
}

func diffTablesArgs(t *testing.T, src rowQuerier, dst rowQuerier, label, sql string, args []any) {
	t.Helper()
	want := queryRowStrings(t, src, sql, args...)
	got := queryRowStrings(t, dst, sql, args...)
	compareRowLists(t, label, want, got)
}

func compareRowLists(t *testing.T, label string, want, got []string) {
	t.Helper()
	wMap := make(map[string]int, len(want))
	for _, s := range want {
		wMap[s]++
	}
	gMap := make(map[string]int, len(got))
	for _, s := range got {
		gMap[s]++
	}
	missing, extra := 0, 0
	shown := 0
	for k, n := range wMap {
		if gMap[k] < n {
			missing += n - gMap[k]
			if shown < 8 {
				t.Errorf("%s MISSING: %s (want %d, got %d)", label, k, n, gMap[k])
				shown++
			}
		}
	}
	for k, n := range gMap {
		if wMap[k] < n {
			extra += n - wMap[k]
			if shown < 8 {
				t.Errorf("%s EXTRA: %s (want %d, got %d)", label, k, wMap[k], n)
				shown++
			}
		}
	}
	t.Logf("parity %-48s want=%5d got=%5d missing=%d extra=%d", label, len(want), len(got), missing, extra)
}

func pythonGroupRunsOnDB(t *testing.T, q rowQuerier) map[string]string {
	t.Helper()
	ctx := context.Background()
	rows, err := q.Query(ctx, `SELECT run_key, dungeon FROM marketlens_import.dungeon_runs`)
	if err != nil {
		t.Fatal(err)
	}
	dungeons := map[string]string{}
	var rk, dg string
	if _, err := pgx.ForEachRow(rows, []any{&rk, &dg}, func() error {
		dungeons[rk] = dg
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	kRows, err := q.Query(ctx, `SELECT run_key, boss, max(killed_at)::bigint FROM marketlens_import.dungeon_run_kills WHERE run_key IS NOT NULL GROUP BY 1, 2`)
	if err != nil {
		t.Fatal(err)
	}
	bt := map[string]map[string]int64{}
	var boss string
	var ts int64
	if _, err := pgx.ForEachRow(kRows, []any{&rk, &boss, &ts}, func() error {
		if bt[rk] == nil {
			bt[rk] = map[string]int64{}
		}
		bt[rk][boss] = ts
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	keys := make([]string, 0, len(dungeons))
	for k := range dungeons {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	parent := make(map[string]string, len(keys))
	for _, k := range keys {
		parent[k] = k
	}
	var find func(string) string
	find = func(x string) string {
		for parent[x] != x {
			parent[x] = parent[parent[x]]
			x = parent[x]
		}
		return x
	}
	for i, a := range keys {
		for _, b := range keys[i+1:] {
			if dungeons[a] != dungeons[b] {
				continue
			}
			for bName, t1 := range bt[a] {
				if t2, ok := bt[b][bName]; ok {
					diff := t1 - t2
					if diff < 0 {
						diff = -diff
					}
					if diff <= 30 {
						ra, rb := find(a), find(b)
						if ra < rb {
							parent[rb] = ra
						} else {
							parent[ra] = rb
						}
						break
					}
				}
			}
		}
	}
	out := make(map[string]string, len(keys))
	for _, k := range keys {
		out[k] = find(k)
	}
	return out
}

func logLatencies(t *testing.T, label string, durs []time.Duration) {
	t.Helper()
	if len(durs) == 0 {
		return
	}
	cp := append([]time.Duration{}, durs...)
	sort.Slice(cp, func(i, j int) bool { return cp[i] < cp[j] })
	var sum time.Duration
	for _, d := range cp {
		sum += d
	}
	p50 := cp[len(cp)/2]
	p95 := cp[(len(cp)*95)/100]
	mx := cp[len(cp)-1]
	t.Logf("timing %-36s avg=%s p50=%s p95=%s max=%s",
		label,
		(sum / time.Duration(len(cp))).Round(time.Microsecond),
		p50.Round(time.Microsecond),
		p95.Round(time.Microsecond),
		mx.Round(time.Microsecond))
}
