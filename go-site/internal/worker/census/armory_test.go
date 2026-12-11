package census_test

import (
	"context"
	"fmt"
	"math/rand"
	"testing"
	"time"

	"wowcensus.io/go-site/internal/testkit"
	"wowcensus.io/go-site/internal/worker/census"
	"wowcensus.io/go-site/internal/worker/feed"
)

// Random profile writes, moves and deletes against refresh_armory_spec_counts()'s full count.
func TestArmorySpecMatchesFullCount(t *testing.T) {
	d := testkit.New(t)
	ctx := context.Background()
	d.Exec(t, `ALTER TABLE marketlens_import.character_armory_profiles ADD COLUMN IF NOT EXISTS active_spec_id integer;
		CREATE TABLE marketlens_import.character_armory_slim (source_game text, region text, character_id bigint, snapshot_at timestamptz,
		  specializations jsonb, PRIMARY KEY (source_game, region, character_id, snapshot_at));
		CREATE TABLE marketlens_import.character_armory_builds (source_game text, region text, character_id bigint, snapshot_at timestamptz,
		  trees smallint[] NOT NULL);
		DELETE FROM wc.feed_consumer WHERE name <> 'armory_spec'`)
	c := &feed.Consumer{Pool: d.Pool, Name: census.ArmoryConsumer, Owner: "t", Lease: time.Minute}
	rng := rand.New(rand.NewSource(3))
	editions := []string{"retail", "classic"}
	for round := 0; round < 15; round++ {
		for i := 0; i < 40; i++ {
			e, cid, id := editions[rng.Intn(2)], int64(1+rng.Intn(80)), int64(1+rng.Intn(50))
			var spec any
			if rng.Intn(4) > 0 {
				spec = 60 + rng.Intn(6)
			}
			switch op := rng.Intn(10); {
			case op < 7:
				// A profile that changes identity emits the old identity too (COORDINATION.md).
				var prev int64
				if d.Pool.QueryRow(ctx, `SELECT identity_id FROM marketlens_import.character_armory_profiles
					WHERE source_game = $1 AND character_id = $2 AND identity_id <> $3`, e, cid, id).Scan(&prev) == nil {
					emit(t, d, e, prev)
				}
				d.Exec(t, `INSERT INTO marketlens_import.character_armory_profiles (source_game, public_id, region, character_id,
					  realm_name, realm_slug, name, name_slug, fetched_at, profile_json, identity_id, active_spec_id)
					VALUES ($1, substr(md5($1 || $2::bigint), 1, 12), 'us', $2::bigint, 'R', 'r', 'N', 'n', now() - ($3 || ' min')::interval, '{}', $4, $5)
					ON CONFLICT (source_game, region, character_id) DO UPDATE SET identity_id = excluded.identity_id,
					  active_spec_id = excluded.active_spec_id, fetched_at = excluded.fetched_at`, e, cid, fmt.Sprint(rng.Intn(500)), id, spec)
				if rng.Intn(3) == 0 {
					d.Exec(t, `INSERT INTO marketlens_import.character_armory_slim VALUES ($1, 'us', $2, now(), $3) ON CONFLICT DO NOTHING`,
						e, cid, `{"specializations":[{"loadouts":[{"selected_class_talents":[1]}]}]}`)
				}
				emit(t, d, e, id)
			case op < 8:
				var old int64
				if d.Pool.QueryRow(ctx, `DELETE FROM marketlens_import.character_armory_profiles WHERE source_game = $1 AND character_id = $2
					RETURNING identity_id`, e, cid).Scan(&old) == nil {
					emit(t, d, e, old)
				}
			default:
				emit(t, d, e, id) // no-op change
			}
		}
		for {
			n, err := c.Process(ctx, 1+rng.Intn(25), census.ApplyArmory)
			if err != nil {
				t.Fatal(err)
			}
			if n == 0 {
				break
			}
		}
		var stuck int
		if err := d.Pool.QueryRow(ctx, `SELECT count(*) FROM wc.feed_pending`).Scan(&stuck); err != nil || stuck > 0 {
			t.Fatalf("%d feed items left (%v)", stuck, err)
		}
		diffCount(t, d, "spec counts", `SELECT edition, spec_id, n FROM wc.armory_spec_cnt`,
			`SELECT source_game, active_spec_id, count(*) FROM marketlens_import.character_armory_profiles WHERE active_spec_id IS NOT NULL GROUP BY 1, 2`)
		diffCount(t, d, "spec totals", `SELECT edition, characters, with_spec, with_talents FROM wc.armory_spec_totals WHERE characters > 0`,
			`SELECT p.source_game, count(*), count(active_spec_id), count(*) FILTER (WHERE EXISTS (SELECT 1 FROM marketlens_import.character_armory_slim s
			    WHERE (s.source_game, s.region, s.character_id) = (p.source_game, p.region, p.character_id)))
			   FROM marketlens_import.character_armory_profiles p GROUP BY 1`)
	}
}

func emit(t *testing.T, d *testkit.DB, edition string, id int64) {
	t.Helper()
	d.Exec(t, `SELECT wc.feed_emit('armory_profile', $1, ARRAY[$2::text])`, edition, fmt.Sprint(id))
}
