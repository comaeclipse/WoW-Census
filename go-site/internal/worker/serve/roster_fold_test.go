package serve

import (
	"context"
	"fmt"
	"math/rand"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"wowcensus.io/go-site/internal/testkit"
)

func TestRosterFoldParityAndLifecycle(t *testing.T) {
	boot, fold, profiles := rosterBootBatch, rosterFoldBatch, rosterProfileBatch
	rosterBootBatch, rosterFoldBatch, rosterProfileBatch = 2, 2, 2
	t.Cleanup(func() {
		rosterBootBatch, rosterFoldBatch, rosterProfileBatch = boot, fold, profiles
	})

	d := testkit.New(t)
	ctx := context.Background()
	r := rand.New(rand.NewSource(20261213))

	activeTime := rosterCutoff.Add(24 * time.Hour)
	staleTime := rosterCutoff.Add(-24 * time.Hour)

	// Seed retail profiles (active + stale, across 2 guilds) and forever profiles.
	for i := int64(1); i <= 6; i++ {
		login := activeTime
		if i%3 == 0 {
			login = staleTime
		}
		guild := "Alpha Guild"
		if i > 3 {
			guild = "Beta Guild"
		}
		d.Exec(t, `INSERT INTO marketlens_import.character_armory_profiles
			(source_game, public_id, region, character_id, realm_name, realm_slug, name, name_slug,
			 fetched_at, profile_json, class_id, race_name, faction, level, last_login_at, guild_name)
			VALUES ('retail', $1, 'us', $2, 'Area 52', 'area-52', $3, $4, now(), '{}', 2, 'Human', 'Alliance', 80, $5, $6)`,
			fmt.Sprintf("pub%09d", i), i, fmt.Sprintf("Char%d", i), fmt.Sprintf("char%d", i), login, guild)
	}
	d.Exec(t, `INSERT INTO marketlens_import.forever_armory_profiles
		(region, character_id, name, full_name, slug, fetched_at, run_id, profile_json, class_id, race_name, faction, level, last_login_at, ruleset_name, guild_name)
		VALUES ('us', 101, 'FHero1', 'FHero1', 'fhero1', now(), 1, '{}', 1, 'Human', 'Alliance', 60, $1, 'Normal', 'Eternal')`, activeTime)

	d.Exec(t, `INSERT INTO marketlens_import.blizzard_guild_rosters
		(source_game, region, realm_key, name_key, faction, fetched_at, members) VALUES
		('retail', 'us', 'area52', 'alpha guild', 'Alliance', now(), '[{"character":{"id":1}},{"character":{"id":2}},{"character":{"id":3}}]'::jsonb),
		('retail', 'us', 'area52', 'beta guild', 'Alliance', now(), '[{"character":{"id":4}},{"character":{"id":5}},{"character":{"id":6}}]'::jsonb),
		('forever', 'us', 'normal', 'eternal', 'Alliance', now(), '[{"character":{"id":101}}]'::jsonb)`)

	// retire-serve-roster.sql MUST refuse before bootstrap completes.
	retireSQL, err := os.ReadFile(filepath.Join("..", "..", "..", "deploy", "retire-serve-roster.sql"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := d.Pool.Exec(ctx, string(retireSQL)); err == nil {
		t.Fatal("retire-serve-roster.sql succeeded before bootstrap completed")
	}

	// Run bounded bootstrap (with batch size 2 -> multiple transactions).
	if _, err := foldRoster(ctx, d.Pool); err != nil {
		t.Fatal(err)
	}

	compareWithRef := func(when string) {
		t.Helper()
		// Compare wc.serve_profile_next against direct GROUP BY.
		var gotP, refP string
		if err := d.Pool.QueryRow(ctx, `SELECT coalesce(string_agg(edition||'|'||region||'|'||realm_key||'|'||name_key||'|'||faction||'='||members, E'\n' ORDER BY edition,region,realm_key,name_key,faction), '')
			FROM wc.serve_profile_next`).Scan(&gotP); err != nil {
			t.Fatal(err)
		}
		if err := d.Pool.QueryRow(ctx, `SELECT coalesce(string_agg(e||'|'||r||'|'||rk||'|'||nk||'|'||f||'='||n, E'\n' ORDER BY e,r,rk,nk,f), '') FROM (
			SELECT source_game AS e, coalesce(region,'') AS r,
			       regexp_replace(lower(coalesce(realm_slug,'')),'[^[:alnum:]]','','g') AS rk,
			       lower(guild_name) AS nk, coalesce(faction,'') AS f, count(*)::int AS n
			  FROM marketlens_import.character_armory_profiles
			 WHERE last_login_at >= $1 AND coalesce(guild_name, '') <> ''
			 GROUP BY 1, 2, 3, 4, 5
		) x`, rosterCutoff).Scan(&refP); err != nil {
			t.Fatal(err)
		}
		if gotP != refP {
			t.Fatalf("%s: profile_active mismatch\ngot:\n%s\nref:\n%s", when, gotP, refP)
		}

		// Compare wc.serve_roster_next against direct roster count.
		var gotR, refR string
		if err := d.Pool.QueryRow(ctx, `SELECT coalesce(string_agg(edition||'|'||region||'|'||realm_key||'|'||name_key||'|'||faction||'='||members, E'\n' ORDER BY edition,region,realm_key,name_key,faction), '')
			FROM wc.serve_roster_next`).Scan(&gotR); err != nil {
			t.Fatal(err)
		}
		if err := d.Pool.QueryRow(ctx, `SELECT coalesce(string_agg(e||'|'||reg||'|'||rk||'|'||nk||'|'||fac||'='||n, E'\n' ORDER BY e,reg,rk,nk,fac), '') FROM (
			SELECT r.source_game AS e, r.region AS reg, r.realm_key AS rk, r.name_key AS nk, r.faction AS fac,
			       (SELECT count(DISTINCT (m->'character'->>'id')::bigint)::int
			          FROM jsonb_array_elements(CASE WHEN jsonb_typeof(r.members) = 'array' THEN r.members ELSE '[]'::jsonb END) m
			          LEFT JOIN marketlens_import.character_armory_profiles p
			            ON r.source_game <> 'forever' AND p.source_game = r.source_game AND p.region = r.region AND p.character_id = (m->'character'->>'id')::bigint
			          LEFT JOIN marketlens_import.forever_armory_profiles fp
			            ON r.source_game = 'forever' AND fp.region = r.region AND fp.character_id = (m->'character'->>'id')::bigint
			         WHERE (m->'character'->>'id') ~ '^[0-9]{1,18}$' AND (m->'character'->>'id')::bigint <> 0
			           AND coalesce(p.last_login_at, fp.last_login_at) >= $1) AS n
			  FROM marketlens_import.blizzard_guild_rosters r
		) x`, rosterCutoff).Scan(&refR); err != nil {
			t.Fatal(err)
		}
		if gotR != refR {
			t.Fatalf("%s: roster_active mismatch\ngot:\n%s\nref:\n%s", when, gotR, refR)
		}
	}
	compareWithRef("post-bootstrap")

	// 1. Idle run: 0 writes, 0 invalidations.
	d.Exec(t, `DELETE FROM wc.page_invalidation`)
	if wrote, err := foldRoster(ctx, d.Pool); err != nil || wrote != 0 {
		t.Fatalf("idle foldRoster wrote=%d err=%v, want 0", wrote, err)
	}
	var inv int
	if err := d.Pool.QueryRow(ctx, `SELECT count(*) FROM wc.page_invalidation`).Scan(&inv); err != nil || inv != 0 {
		t.Fatalf("idle foldRoster invalidations=%d (%v), want 0", inv, err)
	}

	// 2. Non-relevant column update (fetched_at) logs nothing.
	d.Exec(t, `UPDATE marketlens_import.character_armory_profiles SET fetched_at = now() + interval '1 hour'`)
	var pending int
	if err := d.Pool.QueryRow(ctx, `SELECT (SELECT count(*) FROM wc.serve_roster_change) + (SELECT count(*) FROM wc.serve_roster_profile_change)`).Scan(&pending); err != nil || pending != 0 {
		t.Fatalf("fetched_at-only update logged %d changes (%v), want 0", pending, err)
	}

	// 3. Updating last_login_at of an ALREADY active member in the same guild writes 0 serving rows.
	d.Exec(t, `UPDATE marketlens_import.character_armory_profiles SET last_login_at = $1 WHERE character_id = 1`, activeTime.Add(time.Hour))
	if wrote, err := foldRoster(ctx, d.Pool); err != nil || wrote != 0 {
		t.Fatalf("same-bucket active login update wrote=%d err=%v, want 0", wrote, err)
	}

	// 4. Randomized 20-step mutation loop: cutoff crossings, guild transfers, deletions, roster updates & deletions.
	drain := func() {
		t.Helper()
		for {
			if _, err := foldRoster(ctx, d.Pool); err != nil {
				t.Fatal(err)
			}
			var left int
			if err := d.Pool.QueryRow(ctx, `SELECT (SELECT count(*) FROM wc.serve_roster_change) + (SELECT count(*) FROM wc.serve_roster_profile_change)`).Scan(&left); err != nil {
				t.Fatal(err)
			}
			if left == 0 {
				break
			}
		}
	}
	for step := 0; step < 20; step++ {
		id := int64(1 + r.Intn(6))
		switch r.Intn(5) {
		case 0: // toggle active/stale
			ts := activeTime
			if r.Intn(2) == 0 {
				ts = staleTime
			}
			d.Exec(t, `UPDATE marketlens_import.character_armory_profiles SET last_login_at = $2 WHERE character_id = $1`, id, ts)
		case 1: // guild transfer or leave guild
			g := []string{"Alpha Guild", "Beta Guild", ""}[r.Intn(3)]
			d.Exec(t, `UPDATE marketlens_import.character_armory_profiles SET guild_name = $2 WHERE character_id = $1`, id, g)
		case 2: // forever login toggle
			ts := activeTime
			if r.Intn(2) == 0 {
				ts = staleTime
			}
			d.Exec(t, `UPDATE marketlens_import.forever_armory_profiles SET last_login_at = $1 WHERE character_id = 101`, ts)
		case 3: // roster member list change
			d.Exec(t, `UPDATE marketlens_import.blizzard_guild_rosters SET fetched_at = now(),
				members = '[{"character":{"id":1}},{"character":{"id":2}},{"character":{"id":4}}]'::jsonb
				WHERE source_game = 'retail' AND name_key = 'alpha guild'`)
		case 4: // delete profile
			if step == 15 {
				d.Exec(t, `DELETE FROM marketlens_import.character_armory_profiles WHERE character_id = 6`)
			}
		}
		drain()
		compareWithRef(fmt.Sprintf("step %d", step))
	}

	// Profile guild metadata can disagree with an authoritative roster.
	d.Exec(t, `UPDATE marketlens_import.character_armory_profiles SET guild_name=NULL WHERE character_id=1`)
	drain()
	d.Exec(t, `UPDATE marketlens_import.character_armory_profiles SET last_login_at=$1 WHERE character_id=1`, staleTime)
	drain()
	compareWithRef("no guild on profile")
	// 5. Roster deletion removes its row from wc.serve_roster_next.
	d.Exec(t, `DELETE FROM marketlens_import.blizzard_guild_rosters WHERE source_game = 'retail' AND name_key = 'beta guild'`)
	drain()
	compareWithRef("after roster delete")

	// 6. Retire + Rollback + Re-apply round-trip.
	if _, err := d.Pool.Exec(ctx, string(retireSQL)); err != nil {
		t.Fatalf("retire-serve-roster.sql failed: %v", err)
	}
	var oldEnabled bool
	if err := d.Pool.QueryRow(ctx, `SELECT enabled FROM wc.job WHERE name = 'serve_guild_roster_active'`).Scan(&oldEnabled); err != nil || oldEnabled {
		t.Fatalf("serve_guild_roster_active enabled after retire = %v (%v), want false", oldEnabled, err)
	}
	rollbackSQL, err := os.ReadFile(filepath.Join("..", "..", "..", "deploy", "rollback-serve-roster.sql"))
	if err != nil {
		t.Fatal(err)
	}
	migSQL, err := os.ReadFile(filepath.Join("..", "..", "..", "db", "migrations", "3014_serve_roster_incremental.sql"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := d.Pool.Exec(ctx, string(rollbackSQL)); err != nil {
		t.Fatalf("rollback-serve-roster.sql failed: %v", err)
	}
	if err := d.Pool.QueryRow(ctx, `SELECT enabled FROM wc.job WHERE name = 'serve_guild_roster_active'`).Scan(&oldEnabled); err != nil || !oldEnabled {
		t.Fatalf("serve_guild_roster_active enabled after rollback = %v (%v), want true", oldEnabled, err)
	}
	if _, err := d.Pool.Exec(ctx, string(migSQL)); err != nil {
		t.Fatalf("re-applying 3014 failed: %v", err)
	}
	var foldEnabled bool
	if err := d.Pool.QueryRow(ctx, `SELECT enabled FROM wc.job WHERE name = 'serve_roster_fold'`).Scan(&foldEnabled); err != nil || !foldEnabled {
		t.Fatalf("serve_roster_fold enabled after re-apply = %v (%v), want true", foldEnabled, err)
	}
	// Suppress unused import check if any.
	_ = pgx.ErrNoRows
	_ = strings.TrimSpace
}
