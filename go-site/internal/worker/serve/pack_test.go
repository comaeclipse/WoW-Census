package serve_test

import (
	"context"
	"testing"

	"wowcensus.io/go-site/internal/testkit"
	"wowcensus.io/go-site/internal/worker/serve"
)

func TestPackPagesFromArmory(t *testing.T) {
	d := testkit.New(t)
	d.Exec(t, `INSERT INTO marketlens_import.character_armory_profiles
		(source_game, public_id, region, character_id, realm_name, realm_slug, name, name_slug,
		 fetched_at, profile_json, class_id, race_name, faction, level, last_login_at)
		VALUES ('retail', 'aaaaaaaaaaaa', 'us', 7, 'Area 52', 'area-52', 'Ada', 'ada', now(), '{}', 2, 'Human', 'Alliance', 80, now())`)
	d.Exec(t, `INSERT INTO marketlens_import.character_armory_builds
		(source_game, region, character_id, snapshot_at, active_spec_id, has_spec, has_loadout,
		 trees, entries, refs, ranks, default_points, descriptions)
		VALUES ('retail', 'us', 7, now(), 70, true, false, '{}', '{}', '{}', '{}', '{}', '{}')`)
	d.Exec(t, `INSERT INTO marketlens_import.armory_item_variants (variant_key, item_id, name, quality, lines)
		VALUES ('k-pack', 19019, 'Thunderfury', 'EPIC', '{}')`)
	d.Exec(t, `INSERT INTO marketlens_import.character_armory_gear
		(source_game, region, character_id, ord, slot_type, item_id, variant_id, ilvl, enchants)
		SELECT 'retail', 'us', 7, 0, 'MAIN_HAND', 19019, variant_id, 80, '{Enchanted: +5}'
		FROM marketlens_import.armory_item_variants WHERE variant_key = 'k-pack'`)
	var n int64
	for _, j := range serve.Jobs() {
		if j.Name != "serve_pack_pages" {
			continue
		}
		var err error
		n, err = j.Run(context.Background(), d.Pool)
		if err != nil {
			t.Fatal(err)
		}
	}
	if n < 2 {
		t.Fatalf("packed rows %d", n)
	}
	var tree string
	if err := d.Pool.QueryRow(context.Background(), `SELECT val FROM wc.serve_talent_page_values
		WHERE source_game = 'retail' AND field = 'classification'`).Scan(&tree); err != nil || tree != "Retribution" {
		t.Fatalf("tree %q (%v)", tree, err)
	}
}

func TestPackPagesFromProfiles(t *testing.T) {
	d := testkit.New(t)
	d.Exec(t, `INSERT INTO wc_serve.profile_seen
		(edition, key, class_file, race, tree, bucket, provenance, level,
		 talent_node, talent_name, talent_icon, talent_branch, talent_rank, talent_max, point_tree, point_spent)
		VALUES ('classic', '1', 'WARRIOR', 'Human', 'Arms', 'arms', 'inspect', 60,
		        '{1}', '{Mortal Strike}', '{inv}', '{Arms}', '{1}', '{1}', '{Arms}', '{31}')`)
	d.Exec(t, `INSERT INTO wc.serve_item_applied
		(edition, identity, item_id, slot, name, quality, class_file, race, faction, level, enchanted)
		VALUES ('classic', '1', 19019, 'MAIN_HAND', 'Thunderfury', 4, 'WARRIOR', 'Human', 'Alliance', 60, true)`)
	var n int64
	for _, j := range serve.Jobs() {
		if j.Name != "serve_pack_pages" {
			continue
		}
		var err error
		n, err = j.Run(context.Background(), d.Pool)
		if err != nil {
			t.Fatal(err)
		}
	}
	if n < 2 {
		t.Fatalf("packed rows %d", n)
	}
	var name string
	var slot int32
	if err := d.Pool.QueryRow(context.Background(), `SELECT name FROM wc.serve_talent_page_names WHERE source_game = 'classic'`).Scan(&name); err != nil || name != "Mortal Strike" {
		t.Fatalf("talent name %q (%v)", name, err)
	}
	if err := d.Pool.QueryRow(context.Background(), `SELECT slots[1] FROM wc.serve_gear_page_rows WHERE source_game = 'classic'`).Scan(&slot); err != nil || slot != 16 {
		t.Fatalf("gear slot %d (%v)", slot, err)
	}
	var keys int
	if err := d.Pool.QueryRow(context.Background(), `SELECT count(*) FROM wc.page_invalidation
		WHERE key IN ('skin:talents:classic', 'skin:gear:classic')`).Scan(&keys); err != nil || keys != 2 {
		t.Fatalf("invalidations %d (%v)", keys, err)
	}
}

func TestPackPagesFromInspectGear(t *testing.T) {
	d := testkit.New(t)
	d.Exec(t, `INSERT INTO marketlens_import.character_inspects
		(source_game, guid, captured_at, raw_name, name, class_file, race, faction, game, level,
		 schema_version, match_status, collector, nodes_json, raw_json, gear_json)
		VALUES ('classic-beta', 'Player-1-0001', 1775000000, 'Orcguy', 'Orcguy', 'WARRIOR', 'Orc', '', 'beta-Horde', 25,
		        1, 'matched', 'test', '[]', '{}',
		        '[{"slot":5,"id":2578,"name":"Barbaric Linen Vest","quality":2,"enchant":24},{"slot":16,"id":15444,"name":"Staff of Orgrimmar","quality":3,"enchant":null}]')`)
	for _, j := range serve.Jobs() {
		if j.Name == "serve_pack_pages" {
			if _, err := j.Run(context.Background(), d.Pool); err != nil {
				t.Fatal(err)
			}
		}
	}
	var inspectN, armoryN int64
	if err := d.Pool.QueryRow(context.Background(), `SELECT n FROM wc.serve_talent_gear_sources
		WHERE source_game = 'classic-beta' AND page = 'gear' AND key = 'inspect'`).Scan(&inspectN); err != nil || inspectN != 1 {
		t.Fatalf("gear inspect source %d (%v)", inspectN, err)
	}
	if err := d.Pool.QueryRow(context.Background(), `SELECT n FROM wc.serve_talent_gear_sources
		WHERE source_game = 'classic-beta' AND page = 'gear' AND key = 'armory'`).Scan(&armoryN); err != nil || armoryN != 0 {
		t.Fatalf("gear armory source %d (%v)", armoryN, err)
	}
	var slots, enchants []int32
	if err := d.Pool.QueryRow(context.Background(), `SELECT slots, enchants FROM wc.serve_gear_page_rows
		WHERE source_game = 'classic-beta' AND idx = 0`).Scan(&slots, &enchants); err != nil {
		t.Fatal(err)
	}
	if len(slots) != 2 || slots[0] != 5 || slots[1] != 16 || enchants[0] != 1 || enchants[1] != 0 {
		t.Fatalf("unexpected packed gear slots=%v enchants=%v", slots, enchants)
	}
	var fac string
	if err := d.Pool.QueryRow(context.Background(), `SELECT val FROM wc.serve_gear_page_values
		WHERE source_game = 'classic-beta' AND field = 'faction' AND idx = 0`).Scan(&fac); err != nil || fac != "Horde" {
		t.Fatalf("faction fallback %q (%v)", fac, err)
	}
}

func TestPackPagesPartialBackfillAndFaction(t *testing.T) {
	d := testkit.New(t)
	// Partial backfill: only 1 row in serve_item_applied and profile_seen, backfill not done,
	// while character_armory_profiles has 2 full profiles with factions.
	d.Exec(t, `INSERT INTO wc.serve_item_backfill (edition, last_id, done) VALUES ('retail', 1, false)`)
	d.Exec(t, `INSERT INTO wc.serve_item_applied
		(edition, identity, item_id, slot, name, quality, class_file, race, faction, level, enchanted)
		VALUES ('retail', '1', 19019, 'MAIN_HAND', 'Thunderfury', 4, 'WARRIOR', 'Human', 'Alliance', 80, true)`)
	d.Exec(t, `INSERT INTO wc_serve.profile_seen
		(edition, key, class_file, race, tree, bucket, provenance, level,
		 talent_node, talent_name, talent_icon, talent_branch, talent_rank, talent_max, point_tree, point_spent)
		VALUES ('retail', '1', 'WARRIOR', 'Human', 'Arms', 'arms', 'armory', 80,
		        '{1}', '{Mortal Strike}', '{inv}', '{Arms}', '{1}', '{1}', '{Arms}', '{31}')`)
	d.Exec(t, `INSERT INTO marketlens_import.character_armory_profiles
		(source_game, public_id, region, character_id, realm_name, realm_slug, name, name_slug,
		 fetched_at, profile_json, class_id, race_name, faction, level, last_login_at)
		VALUES
		('retail', 'aaaaaaaaaaa1', 'us', 11, 'Area 52', 'area-52', 'Ada', 'ada', now(), '{}', 2, 'Human', 'Alliance', 80, now()),
		('retail', 'aaaaaaaaaaa2', 'us', 12, 'Area 52', 'area-52', 'Bob', 'bob', now(), '{}', 2, 'Orc', 'Horde', 80, now())`)
	d.Exec(t, `INSERT INTO marketlens_import.character_armory_builds
		(source_game, region, character_id, snapshot_at, active_spec_id, has_spec, has_loadout,
		 trees, entries, refs, ranks, default_points, descriptions)
		VALUES
		('retail', 'us', 11, now(), 70, true, false, '{}', '{}', '{}', '{}', '{}', '{}'),
		('retail', 'us', 12, now(), 70, true, false, '{}', '{}', '{}', '{}', '{}', '{}')`)
	d.Exec(t, `INSERT INTO marketlens_import.armory_item_variants (variant_key, item_id, name, quality, lines)
		VALUES ('k-part', 19019, 'Thunderfury', 'EPIC', '{}')`)
	d.Exec(t, `INSERT INTO marketlens_import.character_armory_gear
		(source_game, region, character_id, ord, slot_type, item_id, variant_id, ilvl, enchants)
		SELECT 'retail', 'us', cid, 0, 'MAIN_HAND', 19019, variant_id, 80, '{}'
		FROM marketlens_import.armory_item_variants, (VALUES (11), (12)) v(cid) WHERE variant_key = 'k-part'`)
	// Also verify WoW: Forever inspect talents are packed even when armory profiles are empty.
	d.Exec(t, `INSERT INTO marketlens_import.character_inspects
		(source_game, guid, captured_at, raw_name, name, class_file, race, faction, level,
		 schema_version, match_status, collector, nodes_json, raw_json)
		VALUES ('forever', 'Player-1-0099', 1775000000, 'Jaina', 'Jaina', 'MAGE', 'Human', 'Alliance', 60,
		        1, 'matched', 'test', '[{"name":"Arcane Power","branch":"Arcane","rank":1,"maxRank":1}]', '{}')`)

	for _, j := range serve.Jobs() {
		if j.Name == "serve_pack_pages" {
			if _, err := j.Run(context.Background(), d.Pool); err != nil {
				t.Fatal(err)
			}
		}
	}
	var gearN, talentN, factionVals, foreverInspectTalents int64
	if err := d.Pool.QueryRow(context.Background(), `SELECT n FROM wc.serve_talent_gear_sources
		WHERE source_game = 'retail' AND page = 'gear' AND key = 'armory'`).Scan(&gearN); err != nil || gearN != 2 {
		t.Fatalf("partial backfill truncated retail gear armory=%d (%v)", gearN, err)
	}
	if err := d.Pool.QueryRow(context.Background(), `SELECT n FROM wc.serve_talent_gear_sources
		WHERE source_game = 'retail' AND page = 'talents' AND key = 'armory'`).Scan(&talentN); err != nil || talentN != 2 {
		t.Fatalf("partial backfill truncated retail talents armory=%d (%v)", talentN, err)
	}
	if err := d.Pool.QueryRow(context.Background(), `SELECT count(*) FROM wc.serve_talent_page_values
		WHERE source_game = 'retail' AND field = 'faction'`).Scan(&factionVals); err != nil || factionVals != 2 {
		t.Fatalf("expected 2 faction values on retail talents, got %d (%v)", factionVals, err)
	}
	if err := d.Pool.QueryRow(context.Background(), `SELECT n FROM wc.serve_talent_gear_sources
		WHERE source_game = 'forever' AND page = 'talents' AND key = 'inspect'`).Scan(&foreverInspectTalents); err != nil || foreverInspectTalents != 1 {
		t.Fatalf("expected 1 forever inspect talent, got %d (%v)", foreverInspectTalents, err)
	}
}
