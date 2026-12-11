package serve_test

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"wowcensus.io/go-site/internal/testkit"
	"wowcensus.io/go-site/internal/worker/serve"
)

func TestArmoryLoginTieBreak(t *testing.T) {
	d := testkit.New(t)
	d.Exec(t, `INSERT INTO marketlens_import.character_armory_profiles
		(source_game, public_id, region, character_id, realm_name, realm_slug, name, name_slug,
		 fetched_at, profile_json, identity_id, last_login_at, class_id, race_name, level)
		VALUES
		('retail', 'aaaaaaaaaaaa', 'eu', 9, 'Argent Dawn', 'argent-dawn', 'Eu', 'eu', now(), '{}', 42, NULL, 2, 'Human', 80),
		('retail', 'bbbbbbbbbbbb', 'us', 1, 'Area 52', 'area-52', 'Us', 'us', now(), '{}', 42, '2026-06-01 00:00:00Z', 2, 'Human', 80)`)
	var got serve.Login
	err := pgx.BeginFunc(context.Background(), d.Pool, func(tx pgx.Tx) error {
		var err error
		got, err = serve.ArmoryLogin(context.Background(), tx, "retail", "42")
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	if got.Gone || got.At != nil {
		t.Fatalf("region order keeps the null login, got gone=%v at=%v", got.Gone, got.At)
	}
}

func TestProfileReadPrefersNewerInspect(t *testing.T) {
	d := testkit.New(t)
	d.Exec(t, `INSERT INTO marketlens_import.character_armory_profiles
		(source_game, public_id, region, character_id, realm_name, realm_slug, name, name_slug,
		 fetched_at, profile_json, identity_id, class_id, race_name, level)
		VALUES ('retail', 'cccccccccccc', 'us', 7, 'Area 52', 'area-52', 'Ada', 'ada', now(), '{}', 7, 2, 'Human', 80)`)
	d.Exec(t, `INSERT INTO marketlens_import.character_armory_builds
		(source_game, region, character_id, snapshot_at, active_spec_id, has_spec, has_loadout,
		 trees, entries, refs, ranks, default_points, descriptions)
		VALUES ('retail', 'us', 7, '2026-01-01 00:00:00Z', 70, true, false, '{}', '{}', '{}', '{}', '{}', '{}')`)
	ctx := context.Background()
	var got *serve.Contribution
	err := pgx.BeginFunc(ctx, d.Pool, func(tx pgx.Tx) error {
		var err error
		got, err = serve.ProfileRead(ctx, tx, "retail", "7")
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	if got == nil || got.Classification != "Retribution" || got.Provenance != "armory" || got.Race != "Human" || got.Level != 80 {
		t.Fatalf("armory spec: %+v", got)
	}
	d.Exec(t, `INSERT INTO marketlens_import.character_inspects
		(source_game, guid, captured_at, raw_name, name, class_file, race, level, raw_spec_id,
		 schema_version, match_status, collector, nodes_json, raw_json, identity_id)
		VALUES ('retail', 'g', 1893456000, 'Ada', 'Ada', 'PALADIN', 'Dwarf', 70, 66,
		        1, 'matched', 'test', '[]', '{}', 7)`)
	err = pgx.BeginFunc(ctx, d.Pool, func(tx pgx.Tx) error {
		var err error
		got, err = serve.ProfileRead(ctx, tx, "retail", "7")
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	if got == nil || got.Classification != "Protection" || got.Provenance != "inspect" || got.Race != "Dwarf" || got.Level != 70 {
		t.Fatalf("newer inspect: %+v", got)
	}
}

func TestConsumersExported(t *testing.T) {
	d := testkit.New(t)
	got := serve.Consumers(d.Pool)
	if len(got) != 2 || got[0].Name != serve.ArmoryConsumer || got[1].Name != serve.ProfileConsumer {
		t.Fatalf("%v", got)
	}
	if serve.Consumers(nil) != nil {
		t.Fatal("nil pool")
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	var enabled int
	err := d.Pool.QueryRow(ctx, `SELECT count(*) FROM wc.feed_consumer
		WHERE name IN ('serve_armory_sample', 'serve_class_race') AND enabled`).Scan(&enabled)
	if err != nil {
		t.Fatal(err)
	}
	if enabled != 2 {
		t.Fatalf("enabled consumers: %d", enabled)
	}
}
