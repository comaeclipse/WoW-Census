package serve

import (
	"context"
	"fmt"
	"strconv"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"

	"wowcensus.io/go-site/internal/testkit"
	"wowcensus.io/go-site/internal/worker/feed"
)

// Two batches sharing characters and items, applied at the same time, must
// neither deadlock nor lose an update: totals equal a recount afterwards.
func TestItemWearConcurrentBatches(t *testing.T) {
	d := testkit.New(t)
	ctx := context.Background()
	const chars, items = 40, 12
	slots := []string{"HEAD", "CHEST", "MAIN_HAND", "FEET"}
	for i := 0; i < items; i++ {
		d.Exec(t, fmt.Sprintf(`INSERT INTO marketlens_import.armory_item_variants (variant_key, item_id, name, quality, lines)
			VALUES ('v%d', %d, 'Item %d', 'EPIC', '{}')`, i, 1000+i, i))
	}
	for c := 0; c < chars; c++ {
		d.Exec(t, fmt.Sprintf(`INSERT INTO marketlens_import.character_armory_profiles
			(source_game, public_id, region, character_id, realm_name, realm_slug, name, name_slug,
			 fetched_at, profile_json, identity_id, class_id, race_name, faction, level)
			VALUES ('classic', 'p%011d', 'us', %d, 'Pagle', 'pagle', 'C%d', 'c%d', now(), '{}', %d, 1, 'Human', 'Alliance', 60)`,
			c, 500+c, c, c, 100+c))
	}
	gear := func(round int) {
		t.Helper()
		d.Exec(t, `DELETE FROM marketlens_import.character_armory_gear WHERE source_game = 'classic'`)
		for c := 0; c < chars; c++ {
			for s := 0; s < (c+round)%len(slots)+1; s++ {
				item := (c*7 + s*5 + round*3) % items
				d.Exec(t, fmt.Sprintf(`INSERT INTO marketlens_import.character_armory_gear
					(source_game, region, character_id, ord, slot_type, item_id, variant_id, ilvl, enchants)
					SELECT 'classic', 'us', %d, %d, '%s', %d, variant_id, 80, '{}'
					FROM marketlens_import.armory_item_variants WHERE variant_key = 'v%d'`,
					500+c, s, slots[s], 1000+item, item))
			}
		}
	}
	batch := func(from, to int) []feed.Item {
		var out []feed.Item
		for c := from; c < to; c++ {
			out = append(out, feed.Item{Kind: ArmoryKind, Edition: "classic", Key: strconv.Itoa(100 + c)})
		}
		return out
	}
	for round := 0; round < 6; round++ {
		gear(round)
		var wg sync.WaitGroup
		errs := make([]error, 2)
		for i, r := range [][2]int{{0, 30}, {10, 40}} {
			wg.Add(1)
			go func(i int, r [2]int) {
				defer wg.Done()
				errs[i] = pgx.BeginFunc(ctx, d.Pool, func(tx pgx.Tx) error {
					return applyWorn(ctx, tx, batch(r[0], r[1]))
				})
			}(i, r)
		}
		wg.Wait()
		for _, err := range errs {
			if err != nil {
				t.Fatalf("round %d: %v", round, err)
			}
		}
		var bad int
		if err := d.Pool.QueryRow(ctx, `SELECT
			(SELECT count(*) FROM (
				SELECT item_id, count(*) n FROM wc.serve_item_applied WHERE edition = 'classic' GROUP BY 1) a
			 FULL JOIN (SELECT item_id, players n FROM wc.serve_item_wear WHERE edition = 'classic') w USING (item_id)
			 WHERE a.n IS DISTINCT FROM w.n)
			+ (SELECT count(*) FROM (
				SELECT slot, count(DISTINCT identity) n FROM wc.serve_item_applied WHERE edition = 'classic' GROUP BY 1) a
			 FULL JOIN (SELECT slot, n FROM wc.serve_item_slot_n WHERE edition = 'classic') s USING (slot)
			 WHERE a.n IS DISTINCT FROM s.n)`).Scan(&bad); err != nil {
			t.Fatal(err)
		}
		if bad != 0 {
			t.Fatalf("round %d: %d item or slot totals differ from a recount", round, bad)
		}
	}
}
