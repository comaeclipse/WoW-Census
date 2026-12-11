package legacy_test

import (
	"context"
	"testing"
)

// A subscriber that starts as a copy of live has rows the triggers never saw.
// legacy_seed_step emits each existing key once, then the bridge resolves them
// like any other change.
func TestSeedEmitsEveryExistingKey(t *testing.T) {
	d := setup(t)
	d.Exec(t, `ALTER TABLE marketlens_import.characters DISABLE TRIGGER USER;
		ALTER TABLE marketlens_import.character_observations DISABLE TRIGGER USER;
		ALTER TABLE marketlens_import.character_location_observations DISABLE TRIGGER USER`)
	d.Exec(t, `INSERT INTO marketlens_import.characters (game, source_game, character_key, name, realm, level, last_seen)
		SELECT 'realm:us:classic:R' || (i % 3), 'classic', 'k' || i, 'N' || i, 'R', 60, 1790000000 FROM generate_series(1, 257) i`)
	d.Exec(t, `INSERT INTO marketlens_import.character_observations (game, source_game, character_key, day, sightings, first_seen, last_seen)
		SELECT 'realm:us:classic:R' || (i % 3), 'classic', 'k' || i, dd, 1, 1790000000, 1790000000
		  FROM generate_series(250, 300) i, generate_series(20000, 20002) dd`)
	d.Exec(t, `INSERT INTO marketlens_import.character_location_observations (game, source_game, sweep_id, character_key, query_index, observed_at)
		SELECT 'realm:us:classic:R' || (i % 3), 'classic', 's' || (i % 4), 'k' || i, 1, 1790000000 FROM generate_series(290, 320) i`)
	d.Exec(t, `SELECT wc.install_legacy_feed()`)
	if n := pending(t, d, "legacy_bridge"); n != 0 {
		t.Fatalf("pending before seed = %d", n)
	}
	steps := 0
	for {
		var n int
		if err := d.Pool.QueryRow(context.Background(), `SELECT wc.legacy_seed_step(17)`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		if n == 0 {
			break
		}
		if steps++; steps > 100 {
			t.Fatal("seed did not finish")
		}
	}
	// k1..k320: 257 characters, 258..300 only observed, 301..320 only swept.
	if n := pending(t, d, "legacy_bridge"); n != 320 {
		t.Fatalf("pending after seed = %d, want 320", n)
	}
	if n := count(t, d, `SELECT sum(emitted)::int FROM wc.legacy_seed`); n != 320 {
		t.Fatalf("emitted = %d, want 320", n)
	}
	var again int
	if err := d.Pool.QueryRow(context.Background(), `SELECT wc.legacy_seed_step(17)`).Scan(&again); err != nil || again != 0 {
		t.Fatalf("seed after done = %d, %v", again, err)
	}
	drain(t, d)
	// Only keys with a characters row resolve to an identity.
	if n := count(t, d, `SELECT count(*) FROM wc.legacy_identity`); n != 257 {
		t.Fatalf("legacy_identity = %d, want 257", n)
	}
}
