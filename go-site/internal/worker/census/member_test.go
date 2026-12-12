package census_test

import (
	"context"
	"fmt"
	"math/rand"
	"os"
	"strings"
	"testing"
	"time"

	"wowcensus.io/go-site/internal/testkit"
	"wowcensus.io/go-site/internal/worker/census"
	"wowcensus.io/go-site/internal/worker/feed"
	"wowcensus.io/go-site/internal/worker/legacy"
)

// Legacy tables as on live, plus aliases and datasets.
const fixture = `
CREATE SCHEMA IF NOT EXISTS marketlens_import;
DROP TABLE IF EXISTS marketlens_import.characters, marketlens_import.character_observations,
  marketlens_import.character_location_observations, marketlens_import.population_sweeps,
  marketlens_import.population_sweep_queries, marketlens_import.datasets CASCADE;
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
CREATE TABLE marketlens_import.datasets (game text PRIMARY KEY, source_game text NOT NULL);
CREATE OR REPLACE FUNCTION marketlens_import.collection_region_at(collection_game text, observed_at bigint) RETURNS text
  LANGUAGE sql IMMUTABLE AS $$ SELECT CASE WHEN collection_game ~ '^realm:(us|eu|kr|tw|cn):' THEN split_part(collection_game, ':', 2) END $$;
CREATE TABLE IF NOT EXISTS marketlens_import.census_aliases (seq int NOT NULL, old_game text NOT NULL, alias text NOT NULL);
`

// installFeed puts the legacy feed triggers on the fixture tables.
const installFeed = `
SELECT wc.install_legacy_feed();
SELECT wc.install_legacy_collection_feed();
`

const testAliases = `
INSERT INTO wc.collection_alias VALUES ('realm:Whitemane-Alliance', 'realm:us:classic:Whitemane-Alliance');
INSERT INTO marketlens_import.census_aliases VALUES (1, 'realm:Whitemane-Alliance', 'realm:us:classic:Whitemane-Alliance');
`

// The collections the random workload writes: an aliased pair, a plain
// collection, one outside datasets, and two connected MoP collections.
var collections = []struct{ game, edition, realm string }{
	{"realm:Whitemane-Alliance", "classic", "Whitemane"},
	{"realm:us:classic:Whitemane-Alliance", "classic", "Whitemane"},
	{"realm:us:classic:Mankrik-Horde", "classic", "Mankrik"},
	{"realm:us:classic:Pagle-Alliance", "classic", "Pagle"},
	{"realm:us:mop-classic:Galakras-Horde", "mop-classic", "Galakras"},
	{"realm:us:mop-classic:Pagle-Horde", "mop-classic", "Galakras"},
}

func setup(t *testing.T) *testkit.DB {
	d := testkit.New(t)
	d.Exec(t, fixture+installFeed+testAliases)
	d.Exec(t, `INSERT INTO marketlens_import.datasets VALUES
		('realm:Whitemane-Alliance', 'classic'), ('realm:us:classic:Whitemane-Alliance', 'classic'),
		('realm:us:classic:Mankrik-Horde', 'classic'),
		('realm:us:mop-classic:Galakras-Horde', 'mop-classic'), ('realm:us:mop-classic:Pagle-Horde', 'mop-classic')`)
	return d
}

func drain(t *testing.T, d *testkit.DB) { drainBatch(t, d, 200, 500) }

func drainBatch(t *testing.T, d *testkit.DB, batch, maxRounds int) {
	t.Helper()
	ctx := context.Background()
	bridge := &feed.Consumer{Pool: d.Pool, Name: legacy.Consumer, Owner: "t", Lease: time.Minute}
	cens := &feed.Consumer{Pool: d.Pool, Name: census.Consumer, Owner: "t", Lease: time.Minute}
	collections := &feed.Consumer{Pool: d.Pool, Name: census.CollectionConsumer, Owner: "t-collections", Lease: time.Minute}
	for i := 0; i < maxRounds; i++ {
		a, err := bridge.Process(ctx, batch, legacy.Apply)
		if err != nil {
			t.Fatal(err)
		}
		b, err := cens.Process(ctx, batch, census.Apply)
		if err != nil {
			t.Fatal(err)
		}
		c, err := collections.Process(ctx, 1, census.Apply)
		if err != nil {
			t.Fatal(err)
		}
		var left int
		if err := d.Pool.QueryRow(ctx, `SELECT count(*) FROM wc.feed_pending WHERE consumer IN ('legacy_bridge', 'census','census_collections')`).Scan(&left); err != nil {
			t.Fatal(err)
		}
		if a+b+c == 0 && left == 0 {
			return
		}
		if a+b+c == 0 && left > 0 {
			var errText *string
			_ = d.Pool.QueryRow(ctx, `SELECT max(last_error) FROM wc.feed_pending WHERE consumer IN ('legacy_bridge', 'census','census_collections')`).Scan(&errText)
			if errText != nil {
				t.Fatalf("feed stuck: %s", *errText)
			}
		}
	}
	t.Fatal("feed did not drain")
}

// legacyMembers is census_characters_live_sql() rn = 1, projected like census_member.
const legacyMembers = `
SELECT source_game, CASE WHEN source_game = 'mop-classic' THEN '' ELSE cg END pg, character_key, game, cg, race, class_file,
       level, guild, zone, last_seen, counted
  FROM (SELECT c0.*, coalesce(a.alias, c0.game) cg, d.game IS NOT NULL counted,
               row_number() OVER (PARTITION BY c0.source_game,
                   CASE WHEN c0.source_game = 'mop-classic' THEN '' ELSE coalesce(a.alias, c0.game) END, c0.character_key
                 ORDER BY c0.last_seen DESC, c0.game COLLATE "C") rn
          FROM marketlens_import.characters c0
          LEFT JOIN wc.collection_alias a ON a.old_game = c0.game
          LEFT JOIN marketlens_import.datasets d ON d.game = c0.game AND d.source_game = c0.source_game) x
 WHERE rn = 1`

const goMembers = `
SELECT edition, pg, character_key, game, cgame, race, class_file, level, guild, zone, last_seen, counted FROM wc.census_member`

func diffCount(t *testing.T, d *testkit.DB, label, a, b string) {
	t.Helper()
	var n int
	q := fmt.Sprintf(`SELECT count(*) FROM (((%s) EXCEPT ALL (%s)) UNION ALL ((%s) EXCEPT ALL (%s))) x`, a, b, b, a)
	if err := d.Pool.QueryRow(context.Background(), q).Scan(&n); err != nil {
		t.Fatalf("%s: %v", label, err)
	}
	if n != 0 {
		rows, err := d.Pool.Query(context.Background(), fmt.Sprintf(
			`SELECT 'maintained', * FROM ((%s) EXCEPT ALL (%s)) x UNION ALL SELECT 'recount', * FROM ((%s) EXCEPT ALL (%s)) y LIMIT 20`, a, b, b, a))
		if err == nil {
			for rows.Next() {
				v, _ := rows.Values()
				t.Logf("  %v", v)
			}
			rows.Close()
		}
		t.Fatalf("%s: %d rows differ from a full recount", label, n)
	}
}

// checkAll compares members with the legacy ranking, then the counters and
// census_latest with a full recount.
func checkAll(t *testing.T, d *testkit.DB) {
	t.Helper()
	diffCount(t, d, "members", goMembers, legacyMembers)
	checkCounters(t, d)
	checkDerived(t, d)
}

// identityRows maps every legacy and native source row to its identity.
const identityRows = `(SELECT game, source_game, character_key, id FROM wc.legacy_identity) li`

// checkDerived recomputes realm winners, guild activity and sighting days from
// the source tables, runs the window jobs, and compares everything stored with
// those recounts (and the seen spans with seen_activity_rows()'s own SQL).
func checkDerived(t *testing.T, d *testkit.DB) {
	t.Helper()
	ctx := context.Background()
	diffCount(t, d, "realm winners", `SELECT edition, identity, game, realm, region, race, cf, last_seen FROM wc.census_realm_member`,
		`SELECT DISTINCT ON (c.source_game, li.id) c.source_game, li.id, c.game, c.realm,
		        coalesce(marketlens_import.collection_region_at(c.game, c.last_seen), nullif(i.region, '')), c.race, c.class_file, c.last_seen
		   FROM marketlens_import.characters c
		   JOIN `+identityRows+` ON (li.game, li.source_game, li.character_key) = (c.game, c.source_game, c.character_key)
		   JOIN marketlens_import.datasets d ON d.game = c.game AND d.source_game = c.source_game
		   JOIN wc.character_identity i ON i.id = li.id
		  WHERE coalesce(c.realm, '') <> ''
		  ORDER BY c.source_game, li.id, c.last_seen DESC, c.game COLLATE "C"`)
	diffCount(t, d, "realm counts", `SELECT edition, game, realm, region, race, cf, n FROM wc.census_cnt_realm`,
		`SELECT edition, game, realm, region, race, cf, count(*) FROM wc.census_realm_member GROUP BY 1, 2, 3, 4, 5, 6`)
	diffCount(t, d, "guild activity", `SELECT edition, cgame, guild, n FROM wc.census_cnt_guild_active`,
		`SELECT edition, cgame, guild, count(*) FROM wc.census_member
		  WHERE counted AND btrim(coalesce(guild, '')) <> '' AND last_seen >= 1790139600 GROUP BY 1, 2, 3`)
	sightings := `SELECT x.source_game edition, coalesce(a.alias, x.game) cgame, x.id, x.day AS day FROM (
		    SELECT o.game, o.source_game, li.id, (o.observed_at / 86400)::int AS day FROM marketlens_import.character_location_observations o
		      JOIN ` + identityRows + ` ON (li.game, li.source_game, li.character_key) = (o.game, o.source_game, o.character_key)
		    UNION SELECT c.game, c.source_game, li.id, (c.first_seen / 86400)::int FROM marketlens_import.characters c
		      JOIN ` + identityRows + ` ON (li.game, li.source_game, li.character_key) = (c.game, c.source_game, c.character_key) WHERE c.first_seen IS NOT NULL
		    UNION SELECT c.game, c.source_game, li.id, (c.last_seen / 86400)::int FROM marketlens_import.characters c
		      JOIN ` + identityRows + ` ON (li.game, li.source_game, li.character_key) = (c.game, c.source_game, c.character_key) WHERE c.last_seen IS NOT NULL) x
		  JOIN marketlens_import.datasets d ON d.game = x.game AND d.source_game = x.source_game
		  LEFT JOIN wc.collection_alias a ON a.old_game = x.game`
	stored := `SELECT k.edition, k.cgame, s.identity, s.day FROM wc.census_seen s JOIN wc.collection k ON k.id = s.cid`
	diffCount(t, d, "sighting days", stored, `SELECT DISTINCT * FROM (`+sightings+`) z`)
	diffCount(t, d, "seen daily", `SELECT edition, day, n FROM wc.census_seen_daily`,
		`SELECT edition, day, count(*) FROM (`+stored+`) s GROUP BY 1, 2`)
	diffCount(t, d, "seen first", `SELECT edition, day, n FROM wc.census_seen_first`,
		`SELECT edition, f, count(*) FROM (SELECT edition, cgame, identity, min(day) f FROM (`+stored+`) s GROUP BY 1, 2, 3) x GROUP BY 1, 2`)

	// The window jobs, then seen_activity_rows() computed from the same sightings.
	for _, fn := range []string{"census_seen_windows", "census_realm_windows"} {
		if _, err := d.Pool.Exec(ctx, `SELECT wc.`+fn+`(e) FROM (SELECT DISTINCT edition e FROM wc.collection
			UNION SELECT DISTINCT edition FROM wc.census_seen_spans UNION SELECT DISTINCT edition FROM wc.census_realm_recent) x`); err != nil {
			t.Fatalf("%s: %v", fn, err)
		}
	}
	s := `(SELECT edition, cgame g, id k, day AS dy FROM (` + sightings + `) z) s`
	diffCount(t, d, "seen spans", `SELECT edition, last_day, n7, p7, n30, p30, nall, pall FROM wc.census_seen_spans`,
		`SELECT s.edition, l.dy, count(DISTINCT (s.g, s.k)) FILTER (WHERE s.dy > l.dy - 7),
		    count(DISTINCT (s.g, s.k)) FILTER (WHERE s.dy > l.dy - 14 AND s.dy <= l.dy - 7),
		    count(DISTINCT (s.g, s.k)) FILTER (WHERE s.dy > l.dy - 30),
		    count(DISTINCT (s.g, s.k)) FILTER (WHERE s.dy > l.dy - 60 AND s.dy <= l.dy - 30),
		    count(DISTINCT (s.g, s.k)), count(DISTINCT (s.g, s.k)) FILTER (WHERE s.dy <= l.dy - 30)
		   FROM `+s+` JOIN (SELECT edition, max(dy) dy FROM `+s+` GROUP BY 1) l USING (edition) GROUP BY s.edition, l.dy`)
	diffCount(t, d, "seen firsts", `SELECT edition, span, day, n FROM wc.census_seen_window`,
		`WITH l AS (SELECT edition, max(dy) dy FROM `+s+` GROUP BY 1),
		  f AS (SELECT s.edition, min(s.dy) a, min(s.dy) FILTER (WHERE s.dy > l.dy - 30) m30, min(s.dy) FILTER (WHERE s.dy > l.dy - 7) m7
		          FROM `+s+` JOIN l USING (edition) GROUP BY s.edition, s.g, s.k)
		 SELECT edition, 'all', a, count(*) FROM f GROUP BY 1, 3
		 UNION ALL SELECT edition, '30', m30, count(*) FROM f WHERE m30 IS NOT NULL GROUP BY 1, 3
		 UNION ALL SELECT edition, '7', m7, count(*) FROM f WHERE m7 IS NOT NULL GROUP BY 1, 3
		 UNION ALL SELECT s.edition, 'day', s.dy, count(DISTINCT (s.g, s.k)) FROM `+s+` JOIN l USING (edition) WHERE s.dy > l.dy - 30 GROUP BY 1, 3`)
	diffCount(t, d, "realm windows", `SELECT edition, game, realm, collection_region, race, cf, n, week_count, day_count FROM wc.census_realm_rows`,
		`SELECT r.edition, r.game, r.realm, r.region, r.race, r.cf, count(*),
		        count(*) FILTER (WHERE r.last_seen >= g.latest - 604800), count(*) FILTER (WHERE r.last_seen >= g.latest - 86400)
		   FROM wc.census_realm_member r
		   JOIN (SELECT c.source_game edition, c.game, max(c.last_seen) latest FROM marketlens_import.characters c
		           JOIN marketlens_import.datasets d ON d.game = c.game AND d.source_game = c.source_game GROUP BY 1, 2) g USING (edition, game)
		  GROUP BY 1, 2, 3, 4, 5, 6`)
}

// checkCounters compares every counter and census_latest with a full recount
// of wc.census_member.
func checkCounters(t *testing.T, d *testkit.DB) {
	t.Helper()
	lm := `(SELECT edition source_game, cgame cg, race, class_file, level, guild, zone, last_seen, counted FROM wc.census_member) m`
	zone := "coalesce(nullif(btrim(zone), ''), 'Unknown')"
	diffCount(t, d, "combo", `SELECT edition, cgame, race, cf, n FROM wc.census_cnt_combo`,
		`SELECT source_game, cg, race, class_file, count(*) FROM `+lm+` WHERE counted GROUP BY 1, 2, 3, 4`)
	diffCount(t, d, "race_day", `SELECT edition, cgame, race, day, n FROM wc.census_cnt_race_day`,
		`SELECT source_game, cg, race, last_seen / 86400, count(*) FROM `+lm+` WHERE counted AND race IS NOT NULL GROUP BY 1, 2, 3, 4`)
	diffCount(t, d, "guild", `SELECT edition, cgame, guild, n FROM wc.census_cnt_guild`,
		`SELECT source_game, cg, guild, count(*) FROM `+lm+` WHERE counted AND btrim(coalesce(guild, '')) <> '' GROUP BY 1, 2, 3`)
	diffCount(t, d, "zone_day", `SELECT edition, cgame, zone, level, day, n FROM wc.census_cnt_zone_day`,
		`SELECT source_game, cg, `+zone+`, level, last_seen / 86400, count(*) FROM `+lm+` WHERE counted GROUP BY 1, 2, 3, 4, 5`)
	diffCount(t, d, "edition totals", `SELECT edition, guilds, guilded, surveyed FROM wc.census_edition_totals
		  WHERE (guilds, guilded, surveyed) <> (0, 0, 0)`,
		`SELECT edition, sum(g), sum(gn), sum(s) FROM (
		   SELECT edition, count(*) g, sum(n) gn, 0 s FROM wc.census_cnt_guild GROUP BY 1
		   UNION ALL SELECT edition, 0, 0, sum(n) FROM wc.census_cnt_combo GROUP BY 1) x GROUP BY 1`)
	diffCount(t, d, "latest", `SELECT edition, cgame, latest FROM wc.census_latest`,
		`SELECT source_game, cg, max(last_seen) FROM `+lm+` GROUP BY 1, 2`)
}

func put(t *testing.T, d *testkit.DB, game, edition, realm, name string, level int, race, guild string, seen int64) {
	t.Helper()
	d.Exec(t, `INSERT INTO marketlens_import.characters (game, source_game, character_key, name, realm, level, race, class_file, guild, zone,
		  first_seen, last_seen)
		VALUES ($1, $2, lower($2 || ':' || $3 || ':' || $4), $4, $3, $5, $6, 'WARRIOR', $7, 'Orgrimmar', $8 - 3 * 86400, $8)
		ON CONFLICT (game, source_game, character_key) DO UPDATE SET level = excluded.level, race = excluded.race,
		  guild = excluded.guild, last_seen = excluded.last_seen`, game, edition, realm, name, level, race, guild, seen)
}

func TestAliasedRowsRankAsOneMember(t *testing.T) {
	d := setup(t)
	put(t, d, "realm:Whitemane-Alliance", "classic", "Whitemane", "Alba", 10, "Human", "G", 1000)
	put(t, d, "realm:us:classic:Whitemane-Alliance", "classic", "Whitemane", "Alba", 12, "Human", "G", 2000)
	drain(t, d)
	checkAll(t, d)
	var n int
	if err := d.Pool.QueryRow(context.Background(), `SELECT count(*) FROM wc.census_member`).Scan(&n); err != nil || n != 1 {
		t.Fatalf("members = %d (%v), want 1", n, err)
	}
}

func TestDatasetsChangeRecountsCollection(t *testing.T) {
	d := setup(t)
	for i := 0; i < 30; i++ {
		put(t, d, "realm:us:classic:Pagle-Alliance", "classic", "Pagle", fmt.Sprint("p", i), 20, "Dwarf", "", 5000)
	}
	drain(t, d)
	checkAll(t, d) // members exist, none counted
	d.Exec(t, `INSERT INTO marketlens_import.datasets VALUES ('realm:us:classic:Pagle-Alliance', 'classic')`)
	drain(t, d)
	checkAll(t, d)
	d.Exec(t, `DELETE FROM marketlens_import.datasets WHERE game = 'realm:us:classic:Pagle-Alliance'`)
	drain(t, d)
	checkAll(t, d)
}

func TestCollectionReconcileIsChunked(t *testing.T) {
	d := setup(t)
	d.Exec(t, `INSERT INTO marketlens_import.characters (game, source_game, character_key, name, realm, level, race, last_seen)
		SELECT 'realm:us:classic:Pagle-Alliance', 'classic', 'classic:pagle:p' || g, 'P' || g, 'Pagle', 10, 'Human', 7000 + g
		  FROM generate_series(1, 12000) g`)
	drain(t, d)
	d.Exec(t, `INSERT INTO marketlens_import.datasets VALUES ('realm:us:classic:Pagle-Alliance', 'classic')`)
	drain(t, d)
	checkAll(t, d)
}

// Random inserts, updates, moves between collections and deletes; after every
// round the maintained state must equal a full recount.
func TestRandomWorkloadMatchesFullRecount(t *testing.T) {
	d := setup(t)
	rng := rand.New(rand.NewSource(42))
	races := []string{"Human", "Orc", "Dwarf", ""}
	guilds := []string{"", "Alpha", "Beta"}
	for round := 0; round < 12; round++ {
		for i := 0; i < 80; i++ {
			c := collections[rng.Intn(len(collections))]
			name := fmt.Sprint("n", rng.Intn(60))
			switch op := rng.Intn(10); {
			case op < 7:
				// Days around the guild-activity cutoff, spread over 70 days for the seen windows.
				put(t, d, c.game, c.edition, c.realm, name, 1+rng.Intn(70), races[rng.Intn(len(races))],
					guilds[rng.Intn(len(guilds))], int64(1790139600-40*86400+rng.Intn(70)*86400+rng.Intn(3)))
			case op < 8:
				// A sweep sighting of an existing character.
				d.Exec(t, `INSERT INTO marketlens_import.character_location_observations (game, source_game, sweep_id, character_key, query_index, observed_at)
					SELECT game, source_game, $3, character_key, 0, $4 FROM marketlens_import.characters
					 WHERE game = $1 AND character_key = lower($2 || ':' || $5 || ':' || $6)
					ON CONFLICT DO NOTHING`, c.game, c.edition, fmt.Sprint("sw", rng.Intn(9)), 1790139600-60*86400+rng.Intn(80)*86400, c.realm, name)
			case op < 9:
				d.Exec(t, `DELETE FROM marketlens_import.characters WHERE game = $1 AND character_key = lower($2 || ':' || $3 || ':' || $4)`,
					c.game, c.edition, c.realm, name)
			default:
				d.Exec(t, `UPDATE marketlens_import.characters SET level = level WHERE game = $1`, c.game) // no-op rewrite
			}
		}
		if round == 6 {
			d.Exec(t, `INSERT INTO marketlens_import.datasets VALUES ('realm:us:classic:Pagle-Alliance', 'classic')`)
		}
		drain(t, d)
		checkAll(t, d)
	}
}

func TestWorkerCrashDoesNotDoubleCount(t *testing.T) {
	d := setup(t)
	for i := 0; i < 50; i++ {
		put(t, d, "realm:us:classic:Mankrik-Horde", "classic", "Mankrik", fmt.Sprint("m", i), 30, "Orc", "Horde Guild", 9000)
	}
	ctx := context.Background()
	bridge := &feed.Consumer{Pool: d.Pool, Name: legacy.Consumer, Owner: "t", Lease: time.Minute}
	for {
		n, err := bridge.Process(ctx, 500, legacy.Apply)
		if err != nil {
			t.Fatal(err)
		}
		if n == 0 {
			break
		}
	}
	// A census worker applies the batch, then crashes before commit.
	cens := &feed.Consumer{Pool: d.Pool, Name: census.Consumer, Owner: "crash", Lease: time.Millisecond}
	items, err := cens.Claim(ctx, 500)
	if err != nil {
		t.Fatal(err)
	}
	tx, err := d.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	err = census.Apply(ctx, tx, items)
	_ = tx.Rollback(ctx)
	if err != nil {
		t.Fatal(err)
	}
	time.Sleep(5 * time.Millisecond)
	drain(t, d)
	checkAll(t, d)
}

// Migration 1010's one-time seed (it runs only where census rows already
// exist) gives the same newest rows the consumer keeps, identities included.
func TestGameLatestSeedMatchesConsumer(t *testing.T) {
	d := setup(t)
	for i := 0; i < 20; i++ {
		put(t, d, "realm:us:classic:Mankrik-Horde", "classic", "Mankrik", fmt.Sprint("m", i), 30, "Orc", "", int64(1790000000+i*3600))
		put(t, d, "realm:Whitemane-Alliance", "classic", "Whitemane", fmt.Sprint("w", i), 30, "Human", "", int64(1790000000+i*7200))
	}
	drain(t, d)
	body, err := os.ReadFile("../../../db/migrations/1010_census_game_latest.sql")
	if err != nil {
		t.Fatal(err)
	}
	seed := string(body)
	seed = seed[strings.Index(seed, "DO $$"):]
	seed = seed[:strings.Index(seed, "END $$;")+len("END $$;")]
	want := `SELECT edition, game, latest, latest_key, latest_id FROM wc.census_game_latest`
	before := rowsOf(t, d, want)
	d.Exec(t, `DELETE FROM wc.census_game_latest`)
	d.Exec(t, seed)
	after := rowsOf(t, d, want)
	if fmt.Sprint(before) != fmt.Sprint(after) || len(after) != 2 {
		t.Fatalf("seed %v, consumer %v", after, before)
	}
}

func rowsOf(t *testing.T, d *testkit.DB, q string) []string {
	t.Helper()
	rows, err := d.Pool.Query(context.Background(), q+` ORDER BY 1, 2`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		v, err := rows.Values()
		if err != nil {
			t.Fatal(err)
		}
		out = append(out, fmt.Sprint(v))
	}
	return out
}
