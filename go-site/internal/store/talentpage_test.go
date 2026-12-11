package store

import (
	"context"
	"testing"

	"wowcensus.io/go-site/internal/testkit"
)

func TestTalentAndGearPages(t *testing.T) {
	d := testkit.New(t)
	d.Exec(t, `
INSERT INTO wc.serve_talent_gear_meta (source_game, page, last_t) VALUES
  ('classic', 'talents', 1700000000),
  ('classic', 'gear', 1700000001);
INSERT INTO wc.serve_talent_gear_coverage (source_game, page, pos, key, n) VALUES
  ('classic', 'talents', 0, 'inspectUsed', 4),
  ('classic', 'talents', 1, 'armoryUsed', 6);
INSERT INTO wc.serve_talent_gear_sources (source_game, page, pos, key, n) VALUES
  ('classic', 'gear', 0, 'inspect', 3), ('classic', 'gear', 1, 'armory', 1);
INSERT INTO wc.serve_talent_page_values (source_game, field, idx, val) VALUES
  ('classic', 'classFile', 0, 'WARRIOR'),
  ('classic', 'faction', 0, 'Alliance'),
  ('classic', 'classification', 0, 'Arms');
INSERT INTO wc.serve_talent_page_names (source_game, idx, name) VALUES ('classic', 0, 'Mortal Strike');
INSERT INTO wc.serve_talent_page_rows (source_game, idx, refs, hybrid, talents) VALUES
  ('classic', 0, '{0,-1,-1,0,0,-1}', false, '{0}');
INSERT INTO wc.serve_gear_page_items (source_game, idx, item_id, name, quality, icon) VALUES
  ('classic', 0, 19019, 'Thunderfury', 5, 'inv_sword_39');
INSERT INTO wc.serve_gear_page_rows (source_game, idx, refs, slots, items, enchants) VALUES
  ('classic', 0, '{0,-1,-1,0}', '{16}', '{0}', '{1}');
`)
	s := &Store{db: d.Pool, site: d.Pool}
	ctx := context.Background()
	tal, err := s.TalentPage(ctx, "classic")
	if err != nil {
		t.Fatal(err)
	}
	if tal.LastT != 1700000000 || tal.Coverage["inspectUsed"] != 4 || tal.Coverage["armoryUsed"] != 6 {
		t.Fatalf("summary %+v", tal.PackedSummary)
	}
	if len(tal.Rows) != 1 || tal.Rows[0].Hybrid || len(tal.Rows[0].Talents) != 1 || tal.Rows[0].Talents[0] != 0 ||
		tal.Names[0] != "Mortal Strike" || tal.Values["classFile"][0] != "WARRIOR" {
		t.Fatalf("rows %+v names %v values %v", tal.Rows, tal.Names, tal.Values)
	}
	if _, err := s.TalentPage(ctx, "missing"); err != ErrNotFound {
		t.Fatalf("missing edition: %v", err)
	}
	gear, err := s.GearPage(ctx, "classic")
	if err != nil {
		t.Fatal(err)
	}
	if gear.LastT != 1700000001 || gear.Sources["inspect"] != 3 || len(gear.Items) != 1 || gear.Items[0].Name != "Thunderfury" {
		t.Fatalf("gear %+v items %+v", gear.PackedSummary, gear.Items)
	}
	if len(gear.Rows) != 1 || gear.Rows[0].Slots[0] != 16 || gear.Rows[0].Items[0] != 0 || gear.Rows[0].Enchants[0] != 1 {
		t.Fatalf("gear row %+v", gear.Rows[0])
	}
}
