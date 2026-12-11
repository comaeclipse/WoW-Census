package legacy_test

import (
	"context"
	"fmt"
	"testing"
	"time"

	"wowcensus.io/go-site/internal/testkit"
	"wowcensus.io/go-site/internal/worker/feed"
	"wowcensus.io/go-site/internal/worker/legacy"
)

// The legacy tables, as on live (columns from marketlens_import). Ingest's
// migrations create stricter copies in fresh databases (where the legacy
// triggers are not installed: native ingest emits itself); replace them.
const legacySchema = `
CREATE SCHEMA IF NOT EXISTS marketlens_import;
DROP TABLE IF EXISTS marketlens_import.characters, marketlens_import.character_observations,
  marketlens_import.character_location_observations, marketlens_import.population_sweeps,
  marketlens_import.population_sweep_queries CASCADE;
CREATE TABLE marketlens_import.characters (game text, source_game text, character_key text, full_name text, name text, realm text,
  guild text, level bigint, race text, class text, class_file text, zone text, first_seen bigint, last_seen bigint, seen_count bigint,
  PRIMARY KEY (game, source_game, character_key));
CREATE TABLE marketlens_import.character_observations (game text, source_game text, character_key text, day bigint, sightings bigint,
  first_seen bigint, last_seen bigint, PRIMARY KEY (game, source_game, character_key, day));
CREATE TABLE marketlens_import.character_location_observations (game text, source_game text, sweep_id text, character_key text,
  query_index bigint, observed_at bigint, zone text, level bigint, class_file text, race text,
  PRIMARY KEY (game, source_game, sweep_id, character_key));
CREATE TABLE marketlens_import.population_sweeps (game text, source_game text, sweep_id text, started_at bigint, completed_at bigint,
  status text, label text, faction text, query_count bigint, character_count bigint, capped_count bigint);
CREATE TABLE marketlens_import.population_sweep_queries (game text, source_game text, sweep_id text, query_index bigint,
  observed_at bigint, filter text, observed bigint, total bigint, capped bigint);
CREATE FUNCTION marketlens_import.collection_region_at(collection_game text, observed_at bigint) RETURNS text
  LANGUAGE sql IMMUTABLE AS $$ SELECT CASE WHEN collection_game ~ '^realm:(us|eu|kr|tw|cn):' THEN split_part(collection_game, ':', 2) END $$;
CREATE TABLE marketlens_import.census_aliases (seq int NOT NULL, old_game text NOT NULL, alias text NOT NULL);
INSERT INTO marketlens_import.census_aliases VALUES (1, 'realm:Whitemane-Alliance', 'realm:us:classic:Whitemane-Alliance');
SELECT wc.install_legacy_feed();
INSERT INTO wc.feed_consumer (name, owner, kinds) VALUES ('census', 'claude', '{character}') ON CONFLICT (name) DO NOTHING;
`

func setup(t *testing.T) *testkit.DB {
	d := testkit.New(t)
	d.Exec(t, legacySchema)
	return d
}

func char(t *testing.T, d *testkit.DB, game, realm, name string, level int) {
	t.Helper()
	ck := fmt.Sprintf("classic:%s:%s", realm, name)
	d.Exec(t, `INSERT INTO marketlens_import.characters (game, source_game, character_key, name, realm, level, last_seen)
		VALUES ($1, 'classic', lower($2), $3, $4, $5, 1790000000)
		ON CONFLICT (game, source_game, character_key) DO UPDATE SET level = excluded.level`, game, ck, name, realm, level)
}

func count(t *testing.T, d *testkit.DB, sql string, args ...any) int {
	t.Helper()
	var n int
	if err := d.Pool.QueryRow(context.Background(), sql, args...).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func drain(t *testing.T, d *testkit.DB) {
	t.Helper()
	c := &feed.Consumer{Pool: d.Pool, Name: legacy.Consumer, Owner: "test", Lease: time.Minute}
	for i := 0; i < 200; i++ {
		n, err := c.Process(context.Background(), 500, legacy.Apply)
		if err != nil {
			t.Fatal(err)
		}
		if n == 0 && count(t, d, `SELECT count(*) FROM wc.feed_pending WHERE consumer = $1 AND (lease_until IS NULL OR lease_until < now())`, legacy.Consumer) == 0 {
			return
		}
	}
	t.Fatal("bridge did not drain")
}

func pending(t *testing.T, d *testkit.DB, consumer string) int {
	return count(t, d, `SELECT count(*) FROM wc.feed_pending WHERE consumer = $1`, consumer)
}

func TestNoOpUpdatesEmitNothing(t *testing.T) {
	d := setup(t)
	char(t, d, "realm:us:classic:Whitemane-Alliance", "Whitemane", "Alba", 10)
	if n := pending(t, d, legacy.Consumer); n != 1 {
		t.Fatalf("insert emitted %d, want 1", n)
	}
	drain(t, d)
	// An unconditional rewrite of identical values (what PHP does today).
	d.Exec(t, `UPDATE marketlens_import.characters SET level = level, name = name`)
	if n := pending(t, d, legacy.Consumer); n != 0 {
		t.Fatalf("no-op update emitted %d, want 0", n)
	}
	d.Exec(t, `UPDATE marketlens_import.characters SET level = 11`)
	if n := pending(t, d, legacy.Consumer); n != 1 {
		t.Fatalf("real update emitted %d, want 1", n)
	}
}

func TestBridgeResolvesAndEmitsIdentity(t *testing.T) {
	d := setup(t)
	char(t, d, "realm:us:classic:Whitemane-Alliance", "Whitemane", "Alba", 10)
	char(t, d, "realm:eu:classic:Firemaw-Horde", "Firemaw", "Brin", 20)
	drain(t, d)
	if n := count(t, d, `SELECT count(*) FROM wc.legacy_identity`); n != 2 {
		t.Fatalf("legacy_identity = %d, want 2", n)
	}
	if n := count(t, d, `SELECT count(*) FROM wc.character_identity WHERE region IN ('us', 'eu')`); n != 2 {
		t.Fatalf("identities with a region = %d, want 2", n)
	}
	if n := pending(t, d, "census"); n != 2 {
		t.Fatalf("character emits = %d, want 2", n)
	}
	// The same character seen again resolves to the same identity.
	d.Exec(t, `DELETE FROM wc.feed_pending WHERE consumer = 'census'`)
	char(t, d, "realm:us:classic:Whitemane-Alliance", "Whitemane", "Alba", 12)
	drain(t, d)
	if n := count(t, d, `SELECT count(*) FROM wc.character_identity`); n != 2 {
		t.Fatalf("identities after a level change = %d, want 2", n)
	}
	if n := pending(t, d, "census"); n != 1 {
		t.Fatalf("character emits after a level change = %d, want 1", n)
	}
}

func TestDeletionEmitsPreviousIdentity(t *testing.T) {
	d := setup(t)
	char(t, d, "realm:us:classic:Whitemane-Alliance", "Whitemane", "Alba", 10)
	drain(t, d)
	id := count(t, d, `SELECT id FROM wc.legacy_identity`)
	d.Exec(t, `DELETE FROM wc.feed_pending WHERE consumer = 'census'`)
	d.Exec(t, `DELETE FROM marketlens_import.characters`)
	drain(t, d)
	if n := count(t, d, `SELECT count(*) FROM wc.legacy_identity`); n != 0 {
		t.Fatalf("legacy_identity after delete = %d, want 0", n)
	}
	if n := count(t, d, `SELECT count(*) FROM wc.feed_pending WHERE consumer = 'census' AND key = $1`, fmt.Sprint(id)); n != 1 {
		t.Fatalf("deleted identity %d not emitted", id)
	}
}

func TestSweepChangeFansOutToItsCharacters(t *testing.T) {
	d := setup(t)
	for i := 0; i < 5; i++ {
		char(t, d, "realm:us:classic:Whitemane-Alliance", "Whitemane", fmt.Sprint("c", i), 10)
		d.Exec(t, `INSERT INTO marketlens_import.character_location_observations (game, source_game, sweep_id, character_key, query_index)
			VALUES ('realm:us:classic:Whitemane-Alliance', 'classic', 's1', $1, 1)`, fmt.Sprint("classic:whitemane:c", i))
	}
	d.Exec(t, `INSERT INTO marketlens_import.population_sweeps (game, source_game, sweep_id, status)
		VALUES ('realm:us:classic:Whitemane-Alliance', 'classic', 's1', 'running')`)
	drain(t, d)
	d.Exec(t, `UPDATE marketlens_import.population_sweeps SET status = status`)
	if n := pending(t, d, legacy.Consumer); n != 0 {
		t.Fatalf("no-op sweep update emitted %d", n)
	}
	d.Exec(t, `UPDATE marketlens_import.population_sweeps SET status = 'complete'`)
	if n := pending(t, d, legacy.Consumer); n != 5 {
		t.Fatalf("completed sweep emitted %d, want its 5 characters", n)
	}
}

func TestTruncateReconcilesInBatches(t *testing.T) {
	d := setup(t)
	d.Exec(t, `INSERT INTO marketlens_import.characters (game, source_game, character_key, name, realm, last_seen)
		SELECT 'realm:us:classic:Whitemane-Alliance', 'classic', 'classic:whitemane:p' || g, 'P' || g, 'Whitemane', 1790000000
		  FROM generate_series(1, 45000) g`)
	drain(t, d)
	if n := count(t, d, `SELECT count(*) FROM wc.legacy_identity`); n != 45000 {
		t.Fatalf("legacy_identity = %d, want 45000", n)
	}
	d.Exec(t, `DELETE FROM wc.feed_pending WHERE consumer = 'census'`)
	// TRUNCATE and reload with one character fewer.
	d.Exec(t, `TRUNCATE marketlens_import.characters`)
	d.Exec(t, `INSERT INTO marketlens_import.characters (game, source_game, character_key, name, realm, last_seen)
		SELECT 'realm:us:classic:Whitemane-Alliance', 'classic', 'classic:whitemane:p' || g, 'P' || g, 'Whitemane', 1790000000
		  FROM generate_series(2, 45000) g`)
	drain(t, d)
	if n := count(t, d, `SELECT count(*) FROM wc.legacy_identity`); n != 44999 {
		t.Fatalf("legacy_identity after truncate+reload = %d, want 44999", n)
	}
	if n := count(t, d, `SELECT count(*) FROM wc.legacy_reconcile`); n != 0 {
		t.Fatalf("reconcile cursor left behind")
	}
}

func TestAliasedCollectionsShareOneIdentity(t *testing.T) {
	d := setup(t)
	char(t, d, "realm:Whitemane-Alliance", "Whitemane", "Alba", 10)
	char(t, d, "realm:us:classic:Whitemane-Alliance", "Whitemane", "Alba", 12)
	drain(t, d)
	if n := count(t, d, `SELECT count(DISTINCT id) FROM wc.legacy_identity`); n != 1 {
		t.Fatalf("one character under an aliased and a labelled collection = %d identities, want 1", n)
	}
	if n := count(t, d, `SELECT count(*) FROM wc.character_identity WHERE region = 'us'`); n != 1 {
		t.Fatalf("identity region not taken from the alias")
	}
}
