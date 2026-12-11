package dungeon_test

import (
	"context"
	"encoding/json"
	"net/url"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"wowcensus.io/go-site/internal/ingest"
	ingestcl "wowcensus.io/go-site/internal/ingest/combatlog"
	ingestcat "wowcensus.io/go-site/internal/ingest/dungeoncatalog"
	ingestdg "wowcensus.io/go-site/internal/ingest/dungeons"
	"wowcensus.io/go-site/internal/ingest/staging"
	"wowcensus.io/go-site/internal/store"
	"wowcensus.io/go-site/internal/testkit"
	"wowcensus.io/go-site/internal/worker/dungeon"
	"wowcensus.io/go-site/internal/worker/feed"
)

func runPlans(t *testing.T, pool *pgxpool.Pool, plans []ingest.Apply) {
	t.Helper()
	ctx := context.Background()
	for _, fn := range plans {
		if err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
			_, err := fn(ctx, tx)
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}
}

func drainConsumer(t *testing.T, pool *pgxpool.Pool, name string, apply feed.Apply) int {
	t.Helper()
	c := &feed.Consumer{Pool: pool, Name: name, Owner: "test", Lease: time.Minute}
	total := 0
	for i := 0; i < 50; i++ {
		n, err := c.Process(context.Background(), 50, apply)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		total += n
		if n == 0 {
			return total
		}
	}
	t.Fatalf("%s did not drain", name)
	return total
}

func drainInvalidations(t *testing.T, pool *pgxpool.Pool) []string {
	t.Helper()
	rows, err := pool.Query(context.Background(), `DELETE FROM wc.page_invalidation RETURNING key`)
	if err != nil {
		t.Fatal(err)
	}
	keys, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	return keys
}

func webStore(t *testing.T, d *testkit.DB) *store.Store {
	t.Helper()
	u, err := url.Parse(d.URL)
	if err != nil {
		t.Fatal(err)
	}
	u.User = url.User("wc_web")
	st, err := store.Open(context.Background(), u.String(), u.String())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(st.Close)
	return st
}
func workerPool(t *testing.T, d *testkit.DB) *pgxpool.Pool {
	t.Helper()
	u, err := url.Parse(d.URL)
	if err != nil {
		t.Fatal(err)
	}
	u.User = url.User("wc_worker")
	p, err := pgxpool.New(context.Background(), u.String())
	if err != nil {
		t.Skipf("cannot connect as wc_worker: %v", err)
	}
	if err := p.Ping(context.Background()); err != nil {
		p.Close()
		t.Skipf("cannot ping as wc_worker: %v", err)
	}
	t.Cleanup(p.Close)
	return p
}

func TestCombatLogLifecycleReplayReuploadDelete(t *testing.T) {
	d := testkit.New(t)
	ctx := context.Background()
	wp := workerPool(t, d)

	// Seed a Forever dungeon + boss (npc_id 639 = Edwin VanCleef) so instance 36 resolves via rank-1 boss fallback.
	d.Exec(t, `
		INSERT INTO marketlens_import.forever_dungeons (slug, name, sort_order, level_range, location, description, icon, is_new, loot_incomplete)
		VALUES ('the-deadmines', 'The Deadmines', 1, '17-26', 'Westfall', 'Mine', 'inv_misc_coin_01', false, false);
		INSERT INTO marketlens_import.forever_dungeon_bosses (dungeon_slug, boss_order, npc_id, name, level, rare, description, killed_by)
		VALUES ('the-deadmines', 0, 639, 'Edwin VanCleef', '21', false, 'Leader of the Defias', 0);
	`)

	logV1 := []byte(
		"12/9/2026 18:43:50.857-6  COMBAT_LOG_VERSION,22,ADVANCED_LOG_ENABLED,1\n" +
			"12/9/2026 18:43:51.000-6  MAP_CHANGE,1436,\"Westfall\"\n" +
			"12/9/2026 18:44:00.000-6  SPELL_CAST_START,Creature-0-7072-36-5803-639-0001,\"Edwin VanCleef\",0xa48,0x0,0000000000000000,nil,0x80000000,0x80000000,5200,\"Thrash\",0x1\n" +
			"12/9/2026 18:44:01.000-6  SWING_DAMAGE,Creature-0-7072-36-5803-639-0001,\"Edwin VanCleef\",0xa48,0x0,Player-0-00000001,\"\",0x511,0x0,Creature-0-7072-36-5803-639-0001,0000000000000000,2500,3000,100,0,550,0,0,0,0,0,0,0,0,0,0,0.0,21,120,-1,1,0,0,0,nil,nil,nil\n" +
			"12/9/2026 18:44:05.000-6  UNIT_DIED,0000000000000000,nil,0x80000000,0x80000000,Creature-0-7072-36-5803-639-0001,\"Edwin VanCleef\",0xa48,0x0,0\n",
	)
	plans, err := ingestcl.Prepare(ctx, staging.Submission{
		Source: "test", ID: "v1", Kind: ingestcl.Kind, Edition: "forever",
		Filename: "WoWCombatLog-test.txt", Payload: logV1,
	})
	if err != nil {
		t.Fatal(err)
	}
	runPlans(t, d.Pool, plans)

	// Drain as actual wc_worker role.
	if n := drainConsumer(t, wp, dungeon.CombatLogConsumer, dungeon.ApplyCombatLogs); n != 1 {
		t.Fatalf("claimed %d, want 1", n)
	}

	// Verify store.BestiaryRows reads the exact shape written by our consumer (as wc_web).
	st := webStore(t, d)
	bx, err := st.BestiaryRows(ctx, "forever")
	if err != nil {
		t.Fatal(err)
	}
	if len(bx.Names) != 1 || bx.Names[0].ID != 639 || bx.Names[0].Name != "Edwin VanCleef" {
		t.Fatalf("names = %+v", bx.Names)
	}
	if len(bx.Totals) != 1 || bx.Totals[0].Deaths != 1 || bx.Totals[0].Logs != 1 {
		t.Fatalf("totals = %+v", bx.Totals)
	}
	if len(bx.Levels) != 1 || bx.Levels[0].Level != 21 || bx.Levels[0].Hi != 3000 {
		t.Fatalf("levels = %+v", bx.Levels)
	}
	if len(bx.Places) != 1 || bx.Places[0].Place != "The Deadmines" {
		t.Fatalf("places = %+v, want inferred The Deadmines from instance 36", bx.Places)
	}
	inv := drainInvalidations(t, d.Pool)
	for _, want := range []string{"skin:combatlogs", "skin:npc:", "skin:npc:edwin-vancleef", "skin:dungeon:the-deadmines"} {
		if !slices.Contains(inv, want) {
			t.Errorf("missing invalidation %q in %v", want, inv)
		}
	}

	// Replay the exact same feed item: must leave all tables unchanged and emit 0 invalidations.
	fk := ingestcl.FileKey(logV1, "WoWCombatLog-test.txt")
	if err := feed.Emit(ctx, d.Pool, "combatlog", "forever", []string{fk}); err != nil {
		t.Fatal(err)
	}
	if n := drainConsumer(t, wp, dungeon.CombatLogConsumer, dungeon.ApplyCombatLogs); n != 1 {
		t.Fatalf("replay claimed %d, want 1", n)
	}
	if inv2 := drainInvalidations(t, d.Pool); len(inv2) != 0 {
		t.Fatalf("replay emitted unexpected invalidations: %v", inv2)
	}

	// Re-upload the same log with more events (grew in place): replaces earlier rows with no double-counting.
	logV2 := append(append([]byte{}, logV1...), []byte(
		"12/9/2026 18:45:00.000-6  SWING_DAMAGE,Creature-0-7072-36-5803-646-0002,\"Mr. Smite\",0xa48,0x0,Player-0-00000001,\"\",0x511,0x0,Creature-0-7072-36-5803-646-0002,0000000000000000,1800,2000,90,0,400,0,0,0,0,0,0,0,0,0,0,0.0,20,85,-1,1,0,0,0,nil,nil,nil\n",
	)...)
	plans2, err := ingestcl.Prepare(ctx, staging.Submission{
		Source: "test", ID: "v2", Kind: ingestcl.Kind, Edition: "forever",
		Filename: "WoWCombatLog-test.txt", Payload: logV2,
	})
	if err != nil {
		t.Fatal(err)
	}
	runPlans(t, d.Pool, plans2)
	if n := drainConsumer(t, wp, dungeon.CombatLogConsumer, dungeon.ApplyCombatLogs); n != 1 {
		t.Fatalf("reupload claimed %d, want 1", n)
	}
	bx2, err := st.BestiaryRows(ctx, "forever")
	if err != nil {
		t.Fatal(err)
	}
	if len(bx2.Names) != 2 || len(bx2.Places) != 2 {
		t.Fatalf("after reupload: names=%d places=%d, want 2 and 2", len(bx2.Names), len(bx2.Places))
	}
	var edwinDeaths int
	for _, tot := range bx2.Totals {
		if tot.ID == 639 {
			edwinDeaths = tot.Deaths
		}
	}
	if edwinDeaths != 1 {
		t.Fatalf("edwin deaths after reupload = %d, want 1 (no double-counting)", edwinDeaths)
	}
	_ = drainInvalidations(t, d.Pool)

	// Delete the log from combatlog_files and emit -> all derived rows and instance counts subtract cleanly.
	d.Exec(t, `DELETE FROM marketlens_import.combatlog_files WHERE file_key = $1`, fk)
	if err := feed.Emit(ctx, d.Pool, "combatlog", "forever", []string{fk}); err != nil {
		t.Fatal(err)
	}
	if n := drainConsumer(t, wp, dungeon.CombatLogConsumer, dungeon.ApplyCombatLogs); n != 1 {
		t.Fatalf("delete claimed %d, want 1", n)
	}
	var remNames, remPlaces, remBossSightings, remInstNames int
	if err := d.Pool.QueryRow(ctx, `SELECT
		(SELECT count(*) FROM marketlens_import.combatlog_npc_names),
		(SELECT count(*) FROM marketlens_import.combatlog_npc_places),
		(SELECT count(*) FROM wc.combatlog_instance_boss_sightings),
		(SELECT count(*) FROM wc.combatlog_instance_name)`).
		Scan(&remNames, &remPlaces, &remBossSightings, &remInstNames); err != nil {
		t.Fatal(err)
	}
	if remNames != 0 || remPlaces != 0 || remBossSightings != 0 || remInstNames != 0 {
		t.Fatalf("after delete: names=%d places=%d boss_sightings=%d inst_names=%d, want all 0",
			remNames, remPlaces, remBossSightings, remInstNames)
	}
}

func TestDungeonRunGroupingMergeSplitAndInstancePlaces(t *testing.T) {
	d := testkit.New(t)
	ctx := context.Background()
	wp := workerPool(t, d)

	// Insert a Forever combat log with an unknown dungeon instance 36 (no boss catalog yet).
	logRaw := []byte(
		"12/9/2026 18:43:50.857-6  COMBAT_LOG_VERSION,22,ADVANCED_LOG_ENABLED,1\n" +
			"12/9/2026 18:44:01.000-6  SWING_DAMAGE,Creature-0-7072-36-5803-594-0001,\"Defias Henchman\",0xa48,0x0,Player-0-00000001,\"\",0x511,0x0,Creature-0-7072-36-5803-594-0001,0000000000000000,400,500,50,0,100,0,0,0,0,0,0,0,0,0,0,0.0,17,40,-1,1,0,0,0,nil,nil,nil\n",
	)
	clPlans, err := ingestcl.Prepare(ctx, staging.Submission{
		Source: "test", ID: "cl1", Kind: ingestcl.Kind, Edition: "forever",
		Filename: "WoWCombatLog-dm.txt", Payload: logRaw,
	})
	if err != nil {
		t.Fatal(err)
	}
	runPlans(t, d.Pool, clPlans)
	drainConsumer(t, wp, dungeon.CombatLogConsumer, dungeon.ApplyCombatLogs)
	_ = drainInvalidations(t, d.Pool)

	// Confirm instance 36 has no place yet.
	var negPlaces int
	if err := d.Pool.QueryRow(ctx, `SELECT count(*) FROM marketlens_import.combatlog_npc_places WHERE ui_map_id = -36`).Scan(&negPlaces); err != nil || negPlaces != 0 {
		t.Fatalf("negPlaces before runs = %d (%v), want 0", negPlaces, err)
	}

	// Ingest 3 runs of The Deadmines: A and B killed Edwin within 15s (same group), C is 1h later.
	mkSave := func(char string, created, killAt int64) []byte {
		return []byte(`DungeonJournal={character="` + char + `",realm="Realm",characterData={runLog={runs={{dungeon="The Deadmines",map=36,created=` +
			jsonInt(created) + `,lastSeen=` + jsonInt(killAt+10) + `,completed=true,deaths=0,kills={{t=` + jsonInt(killAt) +
			`,b="Edwin VanCleef",m="Edwin VanCleef",loot={{id=5191,count=1,link="|cnIQ3:|Hitem:5191:0|h[Cruel Barb]|h"}}}}}}}}}`)
	}
	for _, tc := range []struct {
		acc, char string
		created   int64
		killAt    int64
	}{
		{"acctA", "Alice", 1794000000, 1794000500},
		{"acctB", "Bob", 1794000005, 1794000515},
		{"acctC", "Carol", 1794004000, 1794004500},
	} {
		plans, err := ingestdg.Prepare(ctx, staging.Submission{
			Source: "test", ID: tc.acc, Kind: ingestdg.Kind, Edition: "forever",
			AccountID: tc.acc, Payload: mkSave(tc.char, tc.created, tc.killAt),
		})
		if err != nil {
			t.Fatal(err)
		}
		runPlans(t, d.Pool, plans)
	}

	if n := drainConsumer(t, wp, dungeon.RunConsumer, dungeon.ApplyRuns); n != 3 {
		t.Fatalf("claimed %d runs, want 3", n)
	}

	// Verify 2 distinct groups (A+B grouped together under min(run_key), C separate).
	var totalRuns, distinctGroups int
	if err := d.Pool.QueryRow(ctx, `SELECT count(*), count(DISTINCT group_key) FROM marketlens_import.dungeon_runs`).Scan(&totalRuns, &distinctGroups); err != nil {
		t.Fatal(err)
	}
	if totalRuns != 3 || distinctGroups != 2 {
		t.Fatalf("runs=%d groups=%d, want 3 and 2", totalRuns, distinctGroups)
	}

	// Verify combatlog_npc_places now got (-36, 'The Deadmines') from rank-0 run_kills!
	var mapName string
	if err := d.Pool.QueryRow(ctx, `SELECT map_name FROM marketlens_import.combatlog_npc_places WHERE ui_map_id = -36`).Scan(&mapName); err != nil || mapName != "The Deadmines" {
		t.Fatalf("inferred place = %q (%v), want The Deadmines", mapName, err)
	}

	inv := drainInvalidations(t, d.Pool)
	for _, want := range []string{"skin:dungeon:", "skin:dungeon:the-deadmines", "skin:npc:edwin-vancleef", "skin:itempage:forever:5191", "skin:npc:defias-henchman"} {
		if !slices.Contains(inv, want) {
			t.Errorf("missing invalidation %q in %v", want, inv)
		}
	}

	// Replay all 3 runs -> must produce 0 invalidations and keep exact groups.
	rows, err := d.Pool.Query(ctx, `SELECT run_key FROM marketlens_import.dungeon_runs`)
	if err != nil {
		t.Fatal(err)
	}
	runKeys, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	if err := feed.Emit(ctx, d.Pool, "dungeon_run", "forever", runKeys); err != nil {
		t.Fatal(err)
	}
	drainConsumer(t, wp, dungeon.RunConsumer, dungeon.ApplyRuns)
	if inv2 := drainInvalidations(t, d.Pool); len(inv2) != 0 {
		t.Fatalf("replay emitted unexpected invalidations: %v", inv2)
	}

	// Bridge-split test: add run D that bridges A(500) and E(550) via boss kill at 525, then delete D -> A and E split.
	for _, tc := range []struct {
		acc, char string
		created   int64
		killAt    int64
	}{
		{"acctD", "Dave", 1794000010, 1794000530},
		{"acctE", "Eve", 1794000020, 1794000555},
	} {
		plans, err := ingestdg.Prepare(ctx, staging.Submission{
			Source: "test", ID: tc.acc, Kind: ingestdg.Kind, Edition: "forever",
			AccountID: tc.acc, Payload: mkSave(tc.char, tc.created, tc.killAt),
		})
		if err != nil {
			t.Fatal(err)
		}
		runPlans(t, d.Pool, plans)
	}
	drainConsumer(t, wp, dungeon.RunConsumer, dungeon.ApplyRuns)
	if err := d.Pool.QueryRow(ctx, `SELECT count(*), count(DISTINCT group_key) FROM marketlens_import.dungeon_runs`).Scan(&totalRuns, &distinctGroups); err != nil {
		t.Fatal(err)
	}
	if totalRuns != 5 || distinctGroups != 2 {
		t.Fatalf("bridged runs=%d groups=%d, want 5 and 2", totalRuns, distinctGroups)
	}

	// Delete bridge run D (the one with started_at = 1794000010) and emit dungeon_run.
	var dKey string
	if err := d.Pool.QueryRow(ctx, `SELECT run_key FROM marketlens_import.dungeon_runs WHERE started_at = 1794000010`).Scan(&dKey); err != nil {
		t.Fatal(err)
	}
	d.Exec(t, `DELETE FROM marketlens_import.dungeon_run_kills WHERE run_key = $1`, dKey)
	d.Exec(t, `DELETE FROM marketlens_import.dungeon_runs WHERE run_key = $1`, dKey)
	if err := feed.Emit(ctx, d.Pool, "dungeon_run", "forever", []string{dKey}); err != nil {
		t.Fatal(err)
	}
	drainConsumer(t, wp, dungeon.RunConsumer, dungeon.ApplyRuns)
	if err := d.Pool.QueryRow(ctx, `SELECT count(*), count(DISTINCT group_key) FROM marketlens_import.dungeon_runs`).Scan(&totalRuns, &distinctGroups); err != nil {
		t.Fatal(err)
	}
	if totalRuns != 4 || distinctGroups != 3 {
		t.Fatalf("after bridge delete: runs=%d groups=%d, want 4 and 3 (A+B, C, E)", totalRuns, distinctGroups)
	}
}

func TestCatalogJournalDiffAndPlayerKills(t *testing.T) {
	d := testkit.New(t)
	ctx := context.Background()
	wp := workerPool(t, d)

	dungeonsLua := `local _, FDJ = ...
FDJ.ORDER = {"The Deadmines", "Hall of Thanes"}
FDJ.DB = {
  ["The Deadmines"] = {
    level = "17-26",
    location = "Westfall",
    description = "Defias hideout.",
    icon = "Interface\\Icons\\INV_Misc_Coin_01",
    quests = {
      {
        id = 166,
        name = "The Defias Brotherhood",
        objective = "Kill Edwin VanCleef and bring his head.",
        pickup = "Gryan Stoutmantle",
        turnin = "Gryan Stoutmantle",
        faction = "Alliance",
        requires = 14,
        rewardChoice = true,
        rewardItems = {{2041, "Tunic of Westfall", 3}},
      },
    },
    bosses = {
      {
        name = "Edwin VanCleef",
        npcID = 639,
        description = "Defias leader.",
        loot = {{5191, "Cruel Barb", "One-Hand", 3}},
      },
      {
        trash = true,
        loot = {{1930, "Defias Rapier", "One-Hand", 2, "Defias Pirate"}},
      },
    },
  },
  ["Hall of Thanes"] = {
    level = "13-20",
    location = "Dun Morogh",
    description = "Burial vault.",
    icon = "Interface\\Icons\\INV_Hammer_04",
    bosses = {
      { name = "Faldrim Anvilmar", npcID = 263390, rare = false, description = "Ancient spirit.", loot = {} },
    },
  },
}
`
	bossesLua := `local _, FDJ = ...
FDJ.BOSS_LEVELS = {
  ["The Deadmines"] = { ["Edwin VanCleef"] = "21" },
  ["Hall of Thanes"] = { ["Faldrim Anvilmar"] = "19" },
}
`
	bundle, _ := json.Marshal(map[string]any{
		"version":      "3.0.1",
		"dungeons_lua": dungeonsLua,
		"bosses_lua":   bossesLua,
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
	if n := drainConsumer(t, wp, dungeon.CatalogConsumer, dungeon.ApplyCatalog); n != 1 {
		t.Fatalf("claimed %d catalog items, want 1", n)
	}
	_ = drainInvalidations(t, d.Pool)

	// Upload two players' DungeonJournal saves with rpgBosses kills.
	now := time.Now().UTC()
	for _, tc := range []struct {
		acc, char, bosses string
	}{
		{"a1", "Hero1", `["The Deadmines"] = { ["639"] = true }`},
		{"a2", "Hero2", `["The Deadmines"] = { ["edwin vancleef"] = true }, ["Hall of Thanes"] = { ["263390"] = true }`},
	} {
		raw := []byte(`DungeonJournal = { character = "` + tc.char + `", realm = "R", characterData = { rpgBosses = { ` + tc.bosses + ` } } }`)
		p, err := ingestcat.PrepareSave(ctx, staging.Submission{
			Edition: "forever", AccountID: tc.acc, UploadedAt: now, Payload: raw,
		})
		if err != nil {
			t.Fatal(err)
		}
		runPlans(t, d.Pool, p)
	}
	if n := drainConsumer(t, wp, dungeon.CatalogConsumer, dungeon.ApplyCatalog); n != 2 {
		t.Fatalf("claimed %d journal saves, want 2", n)
	}

	st := webStore(t, d)
	jr, err := st.ForeverDungeonJournal(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if jr.Uploaders != 2 || jr.Version == nil || *jr.Version != "3.0.1" {
		t.Fatalf("journal header = %+v", jr)
	}
	if len(jr.Dungeons) != 2 {
		t.Fatalf("dungeons = %d, want 2", len(jr.Dungeons))
	}
	dm := jr.Dungeons[0]
	if dm.Slug != "the-deadmines" || dm.New || len(dm.Bosses) != 1 || dm.Bosses[0].KilledBy != 1 {
		// Note: player 1 killed by npc_id "639" (1) and player 2 by name "edwin vancleef" (1);
		// build-forever-dungeons.py computes max(by_id, by_name) = max(1, 1) = 1.
		t.Fatalf("deadmines = %+v", dm)
	}
	if len(dm.Quests) != 1 || len(dm.Quests[0].Bosses) != 1 || dm.Quests[0].Bosses[0] != "Edwin VanCleef" {
		t.Fatalf("deadmines quests = %+v", dm.Quests)
	}
	hot := jr.Dungeons[1]
	if hot.Slug != "hall-of-thanes" || !hot.New || hot.Bosses[0].KilledBy != 1 {
		t.Fatalf("hall of thanes = %+v", hot)
	}

	// Player 1 uploads an updated save that ALSO killed Edwin by name (matching player 2) -> killed_by rises to 2.
	_ = drainInvalidations(t, d.Pool)
	rawUpd := []byte(`DungeonJournal = { character = "Hero1", realm = "R", characterData = { rpgBosses = { ["The Deadmines"] = { ["edwin vancleef"] = true } } } }`)
	pUpd, err := ingestcat.PrepareSave(ctx, staging.Submission{
		Edition: "forever", AccountID: "a1", UploadedAt: now.Add(time.Minute), Payload: rawUpd,
	})
	if err != nil {
		t.Fatal(err)
	}
	runPlans(t, d.Pool, pUpd)
	drainConsumer(t, wp, dungeon.CatalogConsumer, dungeon.ApplyCatalog)

	jr2, err := st.ForeverDungeonJournal(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if jr2.Uploaders != 2 || jr2.Dungeons[0].Bosses[0].KilledBy != 2 {
		t.Fatalf("after player1 update: uploaders=%d killed_by=%d, want 2 and 2", jr2.Uploaders, jr2.Dungeons[0].Bosses[0].KilledBy)
	}
	inv := drainInvalidations(t, d.Pool)
	if !slices.Contains(inv, "skin:dungeon:the-deadmines") || slices.Contains(inv, "skin:dungeon:hall-of-thanes") {
		t.Fatalf("expected only deadmines invalidated, got %v", inv)
	}
}

func TestClassSpellsAggregationAndDelta(t *testing.T) {
	d := testkit.New(t)
	ctx := context.Background()
	wp := workerPool(t, d)

	// Log 1: class-tagged Mage casts Fireball (143) + custom spell 99999 on an NPC, and Priest heals.
	// Advanced block = 19 fields after spell school: GUID(0),owner(1),curHP(2),maxHP(3),14 zeros(4..17),level(18), then suffix starting at offset 19.
	raw1 := []byte(
		"12/9/2026 18:43:50.000-6  COMBAT_LOG_VERSION,22,ADVANCED_LOG_ENABLED,1\n" +
			"12/9/2026 18:44:00.000-6  SPELL_DAMAGE,Player-0-00000008,\"\",0x511,0x0,Creature-0-1-36-1-639-001,\"Edwin VanCleef\",0xa48,0x0,143,\"Fireball\",0x4,Creature-0-1-36-1-639-001,0000000000000000,100,200,0,0,0,0,0,0,0,0,0,0,0,0,0,0,21,250,250,0,4,0,0,0,1,nil,nil\n" +
			"12/9/2026 18:44:01.000-6  SPELL_DAMAGE,Player-0-00000008,\"\",0x511,0x0,Creature-0-1-36-1-639-001,\"Edwin VanCleef\",0xa48,0x0,99999,\"Arcane Surge\",0x40,Creature-0-1-36-1-639-001,0000000000000000,100,200,0,0,0,0,0,0,0,0,0,0,0,0,0,0,21,150,150,0,64,0,0,0,0,nil,nil\n" +
			"12/9/2026 18:44:02.000-6  SPELL_HEAL,Player-0-00000005,\"\",0x511,0x0,Player-0-00000008,\"\",0x511,0x0,2052,\"Lesser Heal\",0x2,Player-0-00000008,0000000000000000,100,200,0,0,0,0,0,0,0,0,0,0,0,0,0,0,20,120,120,30,0,1\n",
	)
	if err := pgx.BeginFunc(ctx, wp, func(tx pgx.Tx) error {
		return dungeon.ApplyClassSpellsFromRaw(ctx, tx, "file1", "forever", raw1)
	}); err != nil {
		t.Fatal(err)
	}

	// Log 2: blanked Player-0-00000000 casts custom spell 99999 -> attributed to MAGE via wc.combatlog_known_spell!
	raw2 := []byte(
		"12/9/2026 18:45:00.000-6  COMBAT_LOG_VERSION,22,ADVANCED_LOG_ENABLED,1\n" +
			"12/9/2026 18:45:01.000-6  SPELL_DAMAGE,Player-0-00000000,\"\",0x511,0x0,Creature-0-1-36-1-639-001,\"Edwin VanCleef\",0xa48,0x0,99999,\"Arcane Surge\",0x40,Creature-0-1-36-1-639-001,0000000000000000,100,200,0,0,0,0,0,0,0,0,0,0,0,0,0,0,21,180,180,0,64,0,0,0,0,nil,nil\n",
	)
	if err := pgx.BeginFunc(ctx, wp, func(tx pgx.Tx) error {
		return dungeon.ApplyClassSpellsFromRaw(ctx, tx, "file2", "forever", raw2)
	}); err != nil {
		t.Fatal(err)
	}

	st := webStore(t, d)
	rows, logs, err := st.ClassCombatRows(ctx, "forever", "MAGE", "PvE", 0)
	if err != nil {
		t.Fatal(err)
	}
	if logs != 2 || len(rows) != 2 {
		t.Fatalf("mage pve rows=%+v logs=%d, want 2 rows across 2 logs", rows, logs)
	}
	if rows[0].SpellID != 99999 || rows[0].Amount != 330 || rows[0].Events != 2 {
		t.Fatalf("arcane surge row = %+v, want amount=330 events=2", rows[0])
	}
	hRows, _, err := st.ClassCombatRows(ctx, "forever", "PRIEST", "Healing", 0)
	if err != nil || len(hRows) != 1 || hRows[0].Overheal != 30 || hRows[0].Crits != 1 {
		t.Fatalf("priest healing = %+v (%v)", hRows, err)
	}
}

func jsonInt(v int64) string {
	b, _ := json.Marshal(v)
	return string(b)
}
