package serve

import (
	"context"
	"fmt"
	"os"
	"runtime"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"wowcensus.io/go-site/internal/store"
	"wowcensus.io/go-site/internal/testkit"
)

// TestPackFoldScalePG16 validates 2.2 at full production window scale (25,000
// Armory profiles > 20,000 window, 12,000 inspects > 10,000 window) on PG 16.16
// (WC_TEST_ADMIN_URL). Gated behind WC_PACK_SCALE=1 so normal go test stays fast.
func TestPackFoldScalePG16(t *testing.T) {
	if os.Getenv("WC_PACK_SCALE") != "1" {
		t.Skip("set WC_PACK_SCALE=1 to run full-scale 25k-profile PG 16.16 benchmark")
	}
	d := testkit.New(t)
	ctx := context.Background()

	var pgVer string
	if err := d.Pool.QueryRow(ctx, `SELECT version()`).Scan(&pgVer); err != nil {
		t.Fatal(err)
	}
	t.Logf("Database: %s", pgVer)

	// 1. Seed 25,000 retail Armory profiles (+ builds + gear) and 12,000 inspects.
	seedStart := time.Now()
	d.Exec(t, `INSERT INTO marketlens_import.armory_item_variants (variant_key, item_id, name, quality, lines)
		SELECT 'v' || i, 19000 + i, 'Epic Item ' || i, CASE WHEN i % 5 = 0 THEN 'LEGENDARY' ELSE 'EPIC' END, '{}'
		FROM generate_series(1, 40) i`)
	d.Exec(t, `INSERT INTO marketlens_import.character_armory_profiles
		(source_game, public_id, region, character_id, realm_name, realm_slug, name, name_slug,
		 fetched_at, profile_json, class_id, race_name, faction, level, last_login_at)
		SELECT 'retail', 'pub' || lpad(i::text, 9, '0'), CASE WHEN i % 2 = 0 THEN 'us' ELSE 'eu' END, i,
		       'Area 52', 'area-52', 'Char' || i, 'char' || i,
		       now(), '{}', 2, (ARRAY['Human','Dwarf','Orc'])[1 + (i % 3)],
		       CASE WHEN i % 2 = 0 THEN 'Alliance' ELSE 'Horde' END, 80,
		       timestamptz '2026-12-01 00:00:00Z' + (i || ' seconds')::interval
		FROM generate_series(1, 25000) i`)
	d.Exec(t, `INSERT INTO marketlens_import.character_armory_builds
		(source_game, region, character_id, snapshot_at, active_spec_id, has_spec, has_loadout,
		 trees, entries, refs, ranks, default_points, descriptions)
		SELECT 'retail', CASE WHEN i % 2 = 0 THEN 'us' ELSE 'eu' END, i,
		       timestamptz '2026-12-01 00:00:00Z' + (i || ' seconds')::interval,
		       (ARRAY[65, 66, 70])[1 + (i % 3)], true, false, '{}', '{}', '{}', '{}', '{}', '{}'
		FROM generate_series(1, 25000) i`)
	d.Exec(t, `INSERT INTO marketlens_import.character_armory_gear
		(source_game, region, character_id, ord, slot_type, item_id, variant_id, ilvl, enchants)
		SELECT 'retail', CASE WHEN i % 2 = 0 THEN 'us' ELSE 'eu' END, i, s.ord,
		       (ARRAY['HEAD','CHEST','MAIN_HAND'])[s.ord + 1],
		       v.item_id, v.variant_id, 80, '{}'
		FROM generate_series(1, 25000) i
		CROSS JOIN (VALUES (0),(1),(2)) s(ord)
		JOIN marketlens_import.armory_item_variants v ON v.variant_key = 'v' || (1 + ((i + s.ord) % 40))`)
	d.Exec(t, `INSERT INTO marketlens_import.character_inspects
		(source_game, guid, captured_at, raw_name, name, class_file, race, faction, game, level,
		 schema_version, match_status, collector, nodes_json, raw_json, gear_json)
		SELECT 'retail', 'Player-1-' || lpad(i::text, 6, '0'), 1775000000 + i,
		       'Insp' || i, 'Insp' || i, CASE WHEN i % 2 = 0 THEN 'WARRIOR' ELSE 'MAGE' END,
		       'Orc', 'Horde', 'retail-Horde', 80, 1, 'matched', 'test', '[]', '{}',
		       '[{"slot":16,"id":' || (19001 + (i % 40)) || ',"name":"Epic Item ' || (1 + (i % 40)) || '","quality":4,"enchant":1}]'
		FROM generate_series(1, 12000) i`)
	d.Exec(t, `ANALYZE`)
	t.Logf("Seeded 25,000 Armory profiles + builds + 75,000 gear rows + 12,000 inspects in %s", time.Since(seedStart).Round(time.Millisecond))

	metrics := func() (wal int64, temp int64) {
		if err := d.Pool.QueryRow(ctx, `SELECT pg_wal_lsn_diff(pg_current_wal_lsn(), '0/0')::bigint,
			coalesce((SELECT temp_bytes FROM pg_stat_database WHERE datname = current_database()), 0)`).Scan(&wal, &temp); err != nil {
			t.Fatal(err)
		}
		return wal, temp
	}

	// 2. Run bounded bootstrap step-by-step, measuring EVERY individual transaction duration,
	// WAL, temp bytes, memory, and injecting concurrent Armory updates mid-bootstrap.
	wal0, temp0 := metrics()
	type txStat struct {
		phase string
		dur   time.Duration
	}
	var txStats []txStat
	bootStart := time.Now()
	injected := false
	for {
		var curPhase string
		_ = d.Pool.QueryRow(ctx, `SELECT phase FROM wc.serve_pack_bootstrap_cursor WHERE edition = 'retail'`).Scan(&curPhase)
		if curPhase == "" {
			curPhase = "init"
		}
		t0 := time.Now()
		var done bool
		err := pgx.BeginFunc(ctx, d.Pool, func(tx pgx.Tx) error {
			var serr error
			_, done, serr = bootstrapPackStep(ctx, tx, "retail")
			return serr
		})
		if err != nil {
			t.Fatalf("bootstrapPackStep failed at tx %d (%s): %v", len(txStats)+1, curPhase, err)
		}
		dur := time.Since(t0)
		txStats = append(txStats, txStat{curPhase, dur})
		if dur > 500*time.Millisecond {
			t.Logf("  slow tx #%d phase=%s dur=%s", len(txStats), curPhase, dur.Round(time.Millisecond))
		}
		// Mid-bootstrap: inject concurrent Armory entry (char 30001 beats top 20k) + deletion (char 25000).
		if !injected && len(txStats) == 15 {
			injected = true
			d.Exec(t, `INSERT INTO marketlens_import.character_armory_profiles
				(source_game, public_id, region, character_id, realm_name, realm_slug, name, name_slug,
				 fetched_at, profile_json, class_id, race_name, faction, level, last_login_at)
				VALUES ('retail', 'pub000030001', 'us', 30001, 'Area 52', 'area-52', 'ConcurrentNew', 'concurrentnew',
				 now(), '{}', 2, 'Human', 'Alliance', 80, '2026-12-31T00:00:00Z')`)
			d.Exec(t, `INSERT INTO marketlens_import.character_armory_builds
				(source_game, region, character_id, snapshot_at, active_spec_id, has_spec, has_loadout,
				 trees, entries, refs, ranks, default_points, descriptions)
				VALUES ('retail', 'us', 30001, '2026-12-31T00:00:00Z', 65, true, false, '{}', '{}', '{}', '{}', '{}', '{}')`)
			d.Exec(t, `INSERT INTO marketlens_import.character_armory_gear
				(source_game, region, character_id, ord, slot_type, item_id, variant_id, ilvl, enchants)
				SELECT 'retail', 'us', 30001, 0, 'MAIN_HAND', item_id, variant_id, 80, '{}' FROM marketlens_import.armory_item_variants WHERE variant_key = 'v1'`)
			d.Exec(t, `DELETE FROM marketlens_import.character_armory_gear WHERE source_game = 'retail' AND character_id = 25000`)
			d.Exec(t, `DELETE FROM marketlens_import.character_armory_builds WHERE source_game = 'retail' AND character_id = 25000`)
			d.Exec(t, `DELETE FROM marketlens_import.character_armory_profiles WHERE source_game = 'retail' AND character_id = 25000`)
		}
		if done {
			break
		}
	}
	d.Exec(t, `INSERT INTO wc.serve_pack_bootstrap (name) VALUES ('initial') ON CONFLICT DO NOTHING`)
	// Drain concurrent changes captured during bootstrap.
	for {
		if _, err := foldPack(ctx, d.Pool); err != nil {
			t.Fatal(err)
		}
		var left int
		if err := d.Pool.QueryRow(ctx, `SELECT count(*) FROM wc.serve_pack_change`).Scan(&left); err != nil {
			t.Fatal(err)
		}
		if left == 0 {
			break
		}
	}
	bootElapsed := time.Since(bootStart)
	wal1, temp1 := metrics()

	sort.Slice(txStats, func(i, j int) bool { return txStats[i].dur < txStats[j].dur })
	p50 := txStats[len(txStats)/2].dur
	p95 := txStats[int(float64(len(txStats))*0.95)].dur
	maxStat := txStats[len(txStats)-1]

	var ms runtime.MemStats
	runtime.ReadMemStats(&ms)
	t.Logf("Bootstrap + concurrent drain: total=%s, tx_count=%d, tx_p50=%s, tx_p95=%s, tx_max=%s (%s), WAL=%.2f MB, temp=%.2f MB, GoHeap=%.2f MB",
		bootElapsed.Round(time.Millisecond), len(txStats), p50.Round(time.Millisecond), p95.Round(time.Millisecond), maxStat.dur.Round(time.Millisecond), maxStat.phase,
		float64(wal1-wal0)/(1024*1024), float64(temp1-temp0)/(1024*1024), float64(ms.HeapAlloc)/(1024*1024))

	// Measure storage footprint of every wc.serve_pack_* table.
	var totalBytes int64
	for _, tbl := range []string{"wc.serve_pack_row", "wc.serve_pack_dict", "wc.serve_pack_member", "wc.serve_pack_inspect", "wc.serve_pack_change", "wc.serve_pack_state"} {
		var sz int64
		if err := d.Pool.QueryRow(ctx, `SELECT pg_total_relation_size($1)`, tbl).Scan(&sz); err != nil {
			t.Fatal(err)
		}
		totalBytes += sz
		t.Logf("  storage %-24s = %.2f MB", tbl, float64(sz)/(1024*1024))
	}
	t.Logf("  total serve_pack_* storage       = %.2f MB", float64(totalBytes)/(1024*1024))

	// Verify exact window counts (20,000 Armory, 10,000 inspect_all, 10,000 inspect_gear).
	for seg, want := range map[string]int{"armory": 20000, "inspect_all": 10000, "inspect_gear": 10000} {
		var got int
		if err := d.Pool.QueryRow(ctx, `SELECT count(*) FROM wc.serve_pack_member WHERE edition = 'retail' AND seg = $1`, seg).Scan(&got); err != nil || got != want {
			t.Fatalf("window %s count = %d (%v), want %d", seg, got, err, want)
		}
	}

	// Publish and verify exact parity (0 diffs across all 30,000 talent + 30,000 gear rows!).
	d.Exec(t, `UPDATE wc.serve_pack_state SET published = true`)
	st, err := store.Open(ctx, d.URL, "")
	if err != nil {
		t.Fatal(err)
	}
	compareFull := func(label string) {
		t.Helper()
		var refT, refG []string
		var refItems []store.GearItem
		err := pgx.BeginTxFunc(ctx, d.Pool, pgx.TxOptions{IsoLevel: pgx.RepeatableRead}, func(tx pgx.Tx) error {
			_, tp, names, err := readTalentBuilds(ctx, tx, "retail")
			if err != nil {
				return err
			}
			refT = canonTalents(talentPacked(tp, names))
			_, gp, err := readGearBuilds(ctx, tx, "retail", false)
			if err != nil {
				return err
			}
			g := gearPacked(gp)
			refG, refItems = canonGear(g), g.Items
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
		gotT, err := st.TalentPage(ctx, "retail")
		if err != nil {
			t.Fatal(err)
		}
		gotG, err := st.GearPage(ctx, "retail")
		if err != nil {
			t.Fatal(err)
		}
		if strings.Join(refT, "\n") != strings.Join(canonTalents(gotT), "\n") {
			t.Fatalf("%s: talents parity mismatch (ref=%d rows, got=%d rows)", label, len(refT), len(gotT.Rows))
		}
		if strings.Join(refG, "\n") != strings.Join(canonGear(gotG), "\n") {
			t.Fatalf("%s: gear parity mismatch (ref=%d rows, got=%d rows)", label, len(refG), len(gotG.Rows))
		}
		if fmt.Sprint(refItems) != fmt.Sprint(gotG.Items) {
			t.Fatalf("%s: gear items parity mismatch", label)
		}
		t.Logf("Parity [%s]: EXACT MATCH (talents=%d rows, gear=%d rows, items=%d)", label, len(gotT.Rows), len(gotG.Rows), len(gotG.Items))
	}
	compareFull("post-bootstrap + concurrent armory")

	// 3. Steady-state incremental fold: 50 new Armory entries (pushing 50 oldest out of top 20,000)
	// + 10 spec corrections. Verify minimal row writes (no dictionary rewrite!) and exact parity.
	wal2, temp2 := metrics()
	d.Exec(t, `INSERT INTO marketlens_import.character_armory_profiles
		(source_game, public_id, region, character_id, realm_name, realm_slug, name, name_slug,
		 fetched_at, profile_json, class_id, race_name, faction, level, last_login_at)
		SELECT 'retail', 'pub00004' || lpad(i::text, 4, '0'), 'us', 40000 + i,
		       'Area 52', 'area-52', 'New' || i, 'new' || i,
		       now(), '{}', 2, 'Human', 'Alliance', 80,
		       timestamptz '2026-12-31 01:00:00Z' + (i || ' seconds')::interval
		FROM generate_series(1, 50) i`)
	d.Exec(t, `INSERT INTO marketlens_import.character_armory_builds
		(source_game, region, character_id, snapshot_at, active_spec_id, has_spec, has_loadout,
		 trees, entries, refs, ranks, default_points, descriptions)
		SELECT 'retail', 'us', 40000 + i, timestamptz '2026-12-31 01:00:00Z' + (i || ' seconds')::interval,
		       70, true, false, '{}', '{}', '{}', '{}', '{}', '{}'
		FROM generate_series(1, 50) i`)
	d.Exec(t, `INSERT INTO marketlens_import.character_armory_gear
		(source_game, region, character_id, ord, slot_type, item_id, variant_id, ilvl, enchants)
		SELECT 'retail', 'us', 40000 + i, 0, 'HEAD', item_id, variant_id, 80, '{}'
		FROM generate_series(1, 50) i
		JOIN marketlens_import.armory_item_variants v ON v.variant_key = 'v2'`)
	d.Exec(t, `UPDATE marketlens_import.character_armory_profiles SET race_name = 'Draenei'
		WHERE source_game = 'retail' AND character_id BETWEEN 24001 AND 24010`)

	foldStart := time.Now()
	wrote, err := foldPack(ctx, d.Pool)
	if err != nil {
		t.Fatal(err)
	}
	foldElapsed := time.Since(foldStart)
	wal3, temp3 := metrics()
	// 50 entered + 50 exited + 10 updated across talents & gear = at most ~220 row ops (out of 60,000 total rows!).
	if wrote > 250 {
		t.Fatalf("steady-state fold rewrote %d rows for 60 changed chars (expected <= 250; possible unnecessary rewrite)", wrote)
	}
	t.Logf("Steady-state fold (50 entries, 50 exits, 10 updates): elapsed=%s, rows_changed=%d/60000, WAL=%.3f MB, temp=%.3f MB",
		foldElapsed.Round(time.Millisecond), wrote, float64(wal3-wal2)/(1024*1024), float64(temp3-temp2)/(1024*1024))
	compareFull("post-steady-state fold")

	// 4. Compare against legacy full-rebuild packEdition on the exact same 25k dataset.
	wal4, temp4 := metrics()
	legStart := time.Now()
	var legWrote int64
	if err := pgx.BeginFunc(ctx, d.Pool, func(tx pgx.Tx) error {
		var err error
		legWrote, err = packEdition(ctx, tx, "retail")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	legElapsed := time.Since(legStart)
	wal5, temp5 := metrics()
	t.Logf("Legacy packEdition (full DELETE+INSERT): elapsed=%s, rows_written=%d, WAL=%.2f MB, temp=%.2f MB",
		legElapsed.Round(time.Millisecond), legWrote, float64(wal5-wal4)/(1024*1024), float64(temp5-temp4)/(1024*1024))
}
