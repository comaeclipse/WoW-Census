package serve_test

import (
	"context"
	"testing"

	"wowcensus.io/go-site/internal/testkit"
	"wowcensus.io/go-site/internal/worker/serve"
)

func TestRosterActiveCount(t *testing.T) {
	d := testkit.New(t)
	ctx := context.Background()
	d.Exec(t, `INSERT INTO marketlens_import.blizzard_guild_rosters
		(source_game, region, realm_key, name_key, faction, members)
		VALUES ('classic', 'us', 'pagle', 'everlook', 'Alliance',
		        '[{"character":{"id":"7","name":"Ada"}}]')`)
	d.Exec(t, `INSERT INTO marketlens_import.character_armory_profiles
		(source_game, public_id, region, character_id, realm_name, realm_slug, name, name_slug,
		 fetched_at, profile_json, last_login_at, guild_name, faction)
		VALUES ('classic', 'bbbbbbbbbbbb', 'us', 7, 'Pagle', 'pagle', 'Ada', 'ada', now(), '{}',
		        now(), 'Everlook', 'Alliance')`)
	var n int64
	for _, j := range serve.Jobs() {
		if j.Name != "serve_guild_roster_active" {
			continue
		}
		var err error
		n, err = j.Run(ctx, d.Pool)
		if err != nil {
			t.Fatal(err)
		}
	}
	if n < 1 {
		t.Fatalf("roster rows %d", n)
	}
	var members int
	if err := d.Pool.QueryRow(ctx, `SELECT members FROM wc.serve_guild_roster_active
		WHERE edition = 'classic' AND name_key = 'everlook'`).Scan(&members); err != nil || members != 1 {
		t.Fatalf("active members %d (%v)", members, err)
	}
	if err := d.Pool.QueryRow(ctx, `SELECT members FROM wc.serve_guild_profile_active
		WHERE edition = 'classic' AND name_key = 'everlook'`).Scan(&members); err != nil || members != 1 {
		t.Fatalf("profile members %d (%v)", members, err)
	}
}
