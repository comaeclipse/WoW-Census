package serve_test

import (
	"context"
	"testing"

	"wowcensus.io/go-site/internal/testkit"
	"wowcensus.io/go-site/internal/worker/serve"
)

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
