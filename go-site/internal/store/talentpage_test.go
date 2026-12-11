package store

import (
	"context"
	"testing"

	"wowcensus.io/go-site/internal/testkit"
)

func TestTalentAndGearPages(t *testing.T) {
	d := testkit.New(t)
	d.Exec(t, `
CREATE SCHEMA IF NOT EXISTS marketlens_import;
CREATE TABLE marketlens_import.talent_gear_meta (
  source_game text NOT NULL, page text NOT NULL, last_t bigint NOT NULL, window_days integer NOT NULL,
  truncated boolean NOT NULL, built_at timestamptz NOT NULL, fingerprint text NOT NULL,
  PRIMARY KEY (source_game, page));
CREATE TABLE marketlens_import.talent_gear_coverage (
  source_game text NOT NULL, page text NOT NULL, pos integer NOT NULL, key text NOT NULL, n bigint NOT NULL,
  PRIMARY KEY (source_game, page, pos));
CREATE TABLE marketlens_import.talent_gear_sources (
  source_game text NOT NULL, page text NOT NULL, pos integer NOT NULL, key text NOT NULL, n bigint NOT NULL,
  PRIMARY KEY (source_game, page, pos));
CREATE TABLE marketlens_import.talent_page_values (
  source_game text NOT NULL, field text NOT NULL, idx integer NOT NULL, val text NOT NULL, num boolean NOT NULL,
  PRIMARY KEY (source_game, field, idx));
CREATE TABLE marketlens_import.talent_page_names (
  source_game text NOT NULL, idx integer NOT NULL, name text, PRIMARY KEY (source_game, idx));
CREATE TABLE marketlens_import.talent_page_rows (
  source_game text NOT NULL, idx integer NOT NULL, refs integer[] NOT NULL, level integer NOT NULL,
  hybrid boolean NOT NULL, talents integer[] NOT NULL, PRIMARY KEY (source_game, idx));
CREATE TABLE marketlens_import.gear_page_values (
  source_game text NOT NULL, field text NOT NULL, idx integer NOT NULL, val text NOT NULL, num boolean NOT NULL,
  PRIMARY KEY (source_game, field, idx));
CREATE TABLE marketlens_import.gear_page_items (
  source_game text NOT NULL, idx integer NOT NULL, item_id bigint, name text, quality integer NOT NULL,
  icon text NOT NULL, PRIMARY KEY (source_game, idx));
CREATE TABLE marketlens_import.gear_page_rows (
  source_game text NOT NULL, idx integer NOT NULL, refs integer[] NOT NULL, level integer NOT NULL,
  slots integer[] NOT NULL, items integer[] NOT NULL, enchants integer[] NOT NULL, runes integer[] NOT NULL,
  PRIMARY KEY (source_game, idx));
INSERT INTO marketlens_import.talent_gear_meta VALUES
  ('classic', 'talents', 1700000000, 14, false, now(), 't'),
  ('classic', 'gear', 1700000001, 14, false, now(), 'g');
INSERT INTO marketlens_import.talent_gear_coverage VALUES
  ('classic', 'talents', 0, 'inspectUsed', 4),
  ('classic', 'talents', 1, 'armoryUsed', 6);
INSERT INTO marketlens_import.talent_gear_sources VALUES ('classic', 'gear', 0, 'inspect', 3), ('classic', 'gear', 1, 'armory', 1);
INSERT INTO marketlens_import.talent_page_values VALUES
  ('classic', 'classFile', 0, 'WARRIOR', false),
  ('classic', 'faction', 0, 'Alliance', false),
  ('classic', 'classification', 0, 'Arms', false);
INSERT INTO marketlens_import.talent_page_names VALUES ('classic', 0, 'Mortal Strike');
INSERT INTO marketlens_import.talent_page_rows VALUES ('classic', 0, '{0,-1,-1,0,0,-1}', 60, false, '{0}');
INSERT INTO marketlens_import.gear_page_items VALUES ('classic', 0, 19019, 'Thunderfury', 5, 'inv_sword_39');
INSERT INTO marketlens_import.gear_page_rows VALUES ('classic', 0, '{0,-1,-1,0}', 60, '{16}', '{0}', '{1}', '{-1}');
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
