package serve

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"

	"wowcensus.io/go-site/internal/testkit"
	"wowcensus.io/go-site/internal/worker/feed"
)

func TestItemWearersFollowEquipment(t *testing.T) {
	d := testkit.New(t)
	ctx := context.Background()
	d.Exec(t, `INSERT INTO marketlens_import.character_armory_profiles
		(source_game, public_id, region, character_id, realm_name, realm_slug, name, name_slug,
		 fetched_at, profile_json, identity_id, class_id, race_name, faction, level)
		VALUES ('classic', 'aaaaaaaaaaaa', 'us', 7, 'Pagle', 'pagle', 'Ada', 'ada', now(), '{}', 42, 1, 'Human', 'Alliance', 60)`)
	d.Exec(t, `INSERT INTO marketlens_import.armory_item_variants (variant_key, item_id, name, quality, lines)
		VALUES ('k1', 19019, 'Thunderfury', 'EPIC', '{}')`)
	d.Exec(t, `INSERT INTO marketlens_import.character_armory_gear
		(source_game, region, character_id, ord, slot_type, item_id, variant_id, ilvl, enchants)
		SELECT 'classic', 'us', 7, 0, 'MAIN_HAND', 19019, variant_id, 80, '{Enchanted: +5}'
		FROM marketlens_import.armory_item_variants WHERE variant_key = 'k1'`)

	apply := func() {
		t.Helper()
		err := pgx.BeginFunc(ctx, d.Pool, func(tx pgx.Tx) error {
			return applyWorn(ctx, tx, []feed.Item{{Kind: ArmoryKind, Edition: "classic", Key: "42"}})
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	apply()

	var players, quality int
	var enchanted, share float64
	var slot string
	err := d.Pool.QueryRow(ctx, `SELECT w.players, w.quality, w.slot,
			CASE WHEN w.players > 0 THEN 100.0 * w.enchanted / w.players ELSE 0 END,
			CASE WHEN s.n > 0 THEN 100.0 * w.players / s.n ELSE 0 END
		FROM wc.serve_item_wear w
		LEFT JOIN wc.serve_item_slot_n s ON s.edition = w.edition AND s.slot = w.slot
		WHERE w.edition = 'classic' AND w.item_id = 19019`).Scan(&players, &quality, &slot, &enchanted, &share)
	if err != nil {
		t.Fatal(err)
	}
	if players != 1 || quality != 4 || slot != "MAIN_HAND" || enchanted != 100 || share != 100 {
		t.Fatalf("wear players=%d quality=%d slot=%s enchanted=%v share=%v", players, quality, slot, enchanted, share)
	}
	var classN int
	if err := d.Pool.QueryRow(ctx, `SELECT n FROM wc.serve_item_split
		WHERE edition = 'classic' AND item_id = 19019 AND kind = 'class' AND label = 'WARRIOR'`).Scan(&classN); err != nil || classN != 1 {
		t.Fatalf("class split %d (%v)", classN, err)
	}

	d.Exec(t, `DELETE FROM wc.page_invalidation`)
	apply()
	var keys int
	if err := d.Pool.QueryRow(ctx, `SELECT count(*) FROM wc.page_invalidation`).Scan(&keys); err != nil || keys != 0 {
		t.Fatalf("replay queued %d invalidations (%v)", keys, err)
	}

	d.Exec(t, `DELETE FROM marketlens_import.character_armory_gear WHERE item_id = 19019`)
	apply()
	err = d.Pool.QueryRow(ctx, `SELECT 1 FROM wc.serve_item_wear WHERE edition = 'classic' AND item_id = 19019`).Scan(&players)
	if err != pgx.ErrNoRows {
		t.Fatalf("wear row after unequip: %v", err)
	}
}
