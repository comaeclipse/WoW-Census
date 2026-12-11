package legacy

import (
	"context"
	"testing"

	"wowcensus.io/go-site/internal/testkit"
)

// Existing profiles and inspects get identities and are emitted once by the
// walk; a row copied in afterwards is resolved and emitted by its trigger.
func TestLegacyArmory(t *testing.T) {
	d := testkit.New(t)
	ctx := context.Background()
	q := func(sql string) int {
		var n int
		if err := d.Pool.QueryRow(ctx, sql).Scan(&n); err != nil {
			t.Fatalf("%v\n%s", err, sql)
		}
		return n
	}
	d.Exec(t, `INSERT INTO marketlens_import.character_armory_profiles (source_game,public_id,region,character_id,realm_name,realm_slug,name,name_slug,fetched_at,profile_json)
		SELECT 'retail', lpad(i::text,12,'0'), 'us', i, 'Stormrage', 'stormrage', 'Name'||i, 'name'||i, now(), '{}' FROM generate_series(1, 7) i;
		SELECT wc.install_legacy_armory();
		DELETE FROM wc.feed_pending`)
	for {
		var n int
		if err := d.Pool.QueryRow(ctx, `SELECT wc.legacy_armory_step(3)`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		if n == 0 {
			break
		}
	}
	if got := q(`SELECT count(*) FROM marketlens_import.character_armory_profiles WHERE identity_id IS NOT NULL`); got != 7 {
		t.Fatalf("resolved %d of 7", got)
	}
	if got := q(`SELECT count(DISTINCT key) FROM wc.feed_pending WHERE kind = 'armory_profile'`); got != 7 {
		t.Fatalf("emitted %d of 7", got)
	}
	d.Exec(t, `DELETE FROM wc.feed_pending;
		INSERT INTO marketlens_import.character_armory_profiles (source_game,public_id,region,character_id,realm_name,realm_slug,name,name_slug,fetched_at,profile_json)
		VALUES ('retail','x00000000008','us',8,'Stormrage','stormrage','Late','late',now(),'{}')`)
	if got := q(`SELECT count(*) FROM marketlens_import.character_armory_profiles WHERE character_id = 8 AND identity_id IS NOT NULL`); got != 1 {
		t.Fatal("copied row not resolved")
	}
	if got := q(`SELECT count(*) FROM wc.feed_pending WHERE kind = 'armory_profile'`); got < 1 {
		t.Fatal("copied row not emitted")
	}
	// Same Blizzard id again resolves to the same identity.
	if got := q(`SELECT count(DISTINCT identity_id) FROM marketlens_import.character_armory_profiles`); got != 8 {
		t.Fatalf("%d identities for 8 characters", got)
	}
}
