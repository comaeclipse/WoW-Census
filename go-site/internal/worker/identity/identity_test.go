package identity_test

import (
	"context"
	"fmt"
	"net/url"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"

	"wowcensus.io/go-site/internal/testkit"
	"wowcensus.io/go-site/internal/worker/identity"
)

type C = identity.Character

func resolve(t *testing.T, d *testkit.DB, in ...C) []int64 {
	t.Helper()
	var ids []int64
	err := pgx.BeginFunc(context.Background(), d.Pool, func(tx pgx.Tx) error {
		var err error
		ids, err = identity.ResolveCharacters(context.Background(), tx, in)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return ids
}

func one(t *testing.T, d *testkit.DB, c C) int64 { return resolve(t, d, c)[0] }

func TestNormalisationMatchesLegacyKey(t *testing.T) {
	d := testkit.New(t)
	a := one(t, d, C{Edition: "mop-classic", Region: "us", Realm: "Ra-den", Name: "Dárk"})
	b := one(t, d, C{Edition: "mop-classic", Region: "us", Realm: "Raden", Name: "dárk "})
	c := one(t, d, C{Edition: "mop-classic", Region: "eu", Realm: "Raden", Name: "Dárk"})
	e := one(t, d, C{Edition: "classic", Region: "us", Realm: "Raden", Name: "Dárk"})
	if a != b {
		t.Errorf("same legacy key got %d and %d", a, b)
	}
	if a == c || a == e {
		t.Errorf("other region or edition reused id %d", a)
	}
	// Repeats inside one batch and across batches are stable.
	ids := resolve(t, d, C{Edition: "mop-classic", Region: "us", Realm: "Raden", Name: "Dárk"}, C{Edition: "mop-classic", Region: "us", Realm: "RA-DEN", Name: "DÁRK"})
	if ids[0] != a || ids[1] != a {
		t.Errorf("batch repeat = %v, want %d", ids, a)
	}
}

func TestForeverIsNamePlusRegion(t *testing.T) {
	d := testkit.New(t)
	a := one(t, d, C{Edition: "forever", Region: "us", Realm: "CAMWOW US2 Realm 8 PvP", Name: "Dárk Night", ArmoryID: 77})
	b := one(t, d, C{Edition: "forever", Region: "us", Realm: "CAMWOW US1 Realm 3 PvE", Name: "Dárk Night", ArmoryID: 99})
	c := one(t, d, C{Edition: "forever", Region: "eu", Realm: "CAMWOW US2 Realm 8 PvP", Name: "Dárk Night"})
	if a != b {
		t.Errorf("Forever same name+region on two hidden realms: %d vs %d", a, b)
	}
	if a == c {
		t.Error("Forever other region reused the id")
	}
}

func TestRenameAndTransferKeepIdentity(t *testing.T) {
	d := testkit.New(t)
	a := one(t, d, C{Edition: "retail", Region: "us", Realm: "Illidan", Name: "Alice", ArmoryID: 5})
	if r := one(t, d, C{Edition: "retail", Region: "us", Realm: "Illidan", Name: "Alicia", ArmoryID: 5}); r != a {
		t.Errorf("rename: %d, want %d", r, a)
	}
	if r := one(t, d, C{Edition: "retail", Region: "us", Realm: "Stormrage", Name: "Alicia", ArmoryID: 5}); r != a {
		t.Errorf("transfer: %d, want %d", r, a)
	}
	// Seen later without a Blizzard id under the new name: same identity.
	if r := one(t, d, C{Edition: "retail", Region: "us", Realm: "Stormrage", Name: "Alicia"}); r != a {
		t.Errorf("addon sighting after transfer: %d, want %d", r, a)
	}
}

func TestAddonSightingThenArmoryBinds(t *testing.T) {
	d := testkit.New(t)
	a := one(t, d, C{Edition: "classic-progression", Region: "eu", Realm: "Firemaw", Name: "Bob"})
	if r := one(t, d, C{Edition: "classic-progression", Region: "eu", Realm: "Firemaw", Name: "Bob", ArmoryID: 42}); r != a {
		t.Errorf("Armory fetch of a known name: %d, want %d", r, a)
	}
	if r := one(t, d, C{Edition: "classic-progression", Region: "eu", Realm: "Gehennas", Name: "Bob", ArmoryID: 42}); r != a {
		t.Errorf("then transferred: %d, want %d", r, a)
	}
}

func TestNameReusedByAnotherCharacter(t *testing.T) {
	d := testkit.New(t)
	d.Exec(t, `INSERT INTO wc.feed_consumer (name, owner, kinds) VALUES ('census', 'claude', '{character}') ON CONFLICT (name) DO NOTHING`)
	a := one(t, d, C{Edition: "retail", Region: "us", Realm: "Illidan", Name: "Carl", ArmoryID: 1})
	b := one(t, d, C{Edition: "retail", Region: "us", Realm: "Illidan", Name: "Carl", ArmoryID: 2})
	if a == b {
		t.Fatal("a different Blizzard id under the same name reused the identity")
	}
	if r := one(t, d, C{Edition: "retail", Region: "us", Realm: "Illidan", Name: "Carl"}); r != b {
		t.Errorf("the name now resolves to %d, want the new holder %d", r, b)
	}
	var n int
	if err := d.Pool.QueryRow(context.Background(), `SELECT count(*) FROM wc.feed_pending WHERE kind = 'character' AND key = $1`, fmt.Sprint(a)).Scan(&n); err != nil || n != 1 {
		t.Errorf("old holder %d emitted %d times (%v), want 1", a, n, err)
	}
}

func TestMergeFollowsSurvivor(t *testing.T) {
	d := testkit.New(t)
	d.Exec(t, `INSERT INTO wc.feed_consumer (name, owner, kinds) VALUES ('census', 'claude', '{character}') ON CONFLICT (name) DO NOTHING`)
	a := one(t, d, C{Edition: "sod", Region: "us", Realm: "Crusader Strike", Name: "Dee"})
	b := one(t, d, C{Edition: "sod", Region: "us", Realm: "Crusader Strike", Name: "Deedee", ArmoryID: 9})
	err := pgx.BeginFunc(context.Background(), d.Pool, func(tx pgx.Tx) error {
		return identity.MergeCharacters(context.Background(), tx, a, b, "test")
	})
	if err != nil {
		t.Fatal(err)
	}
	if r := one(t, d, C{Edition: "sod", Region: "us", Realm: "Crusader Strike", Name: "Dee"}); r != b {
		t.Errorf("merged name resolves to %d, want survivor %d", r, b)
	}
	var n int
	if err := d.Pool.QueryRow(context.Background(), `SELECT count(*) FROM wc.feed_pending WHERE key IN ($1, $2)`, fmt.Sprint(a), fmt.Sprint(b)).Scan(&n); err != nil || n != 2 {
		t.Errorf("merge emitted %d of 2 ids (%v)", n, err)
	}
	err = pgx.BeginFunc(context.Background(), d.Pool, func(tx pgx.Tx) error {
		c := one(t, d, C{Edition: "sod", Region: "eu", Realm: "Living Flame", Name: "Eve"})
		return identity.MergeCharacters(context.Background(), tx, c, b, "test")
	})
	if err == nil || !strings.Contains(err.Error(), "across editions or regions") {
		t.Errorf("cross-region merge: %v, want refused", err)
	}
}

func TestGuildScopes(t *testing.T) {
	d := testkit.New(t)
	g := func(gs ...identity.Guild) []int64 {
		var ids []int64
		err := pgx.BeginFunc(context.Background(), d.Pool, func(tx pgx.Tx) error {
			var err error
			ids, err = identity.ResolveGuilds(context.Background(), tx, gs)
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
		return ids
	}
	ids := g(
		identity.Guild{Edition: "classic", Region: "us", Realm: "Whitemane", Name: "Vanguard", Faction: "Alliance"},
		identity.Guild{Edition: "classic", Region: "us", Realm: "White-mane", Name: "vanguard", Faction: "alliance"},
		identity.Guild{Edition: "classic", Region: "us", Realm: "Whitemane", Name: "Vanguard", Faction: "Horde"},
		identity.Guild{Edition: "forever", Region: "us", Realm: "CAMWOW US2 Realm 8 PvP", Name: "The Comeback Kids", Ruleset: "PvP", Faction: "Horde"},
		identity.Guild{Edition: "forever", Region: "us", Realm: "CAMWOW US1 Realm 2 PvP", Name: "The Comeback Kids", Ruleset: "PvP", Faction: "Horde"},
		identity.Guild{Edition: "forever", Region: "us", Name: "The Comeback Kids", Ruleset: "Normal", Faction: "Horde"},
	)
	if ids[0] != ids[1] || ids[0] == ids[2] {
		t.Errorf("realm+faction scope: %v", ids[:3])
	}
	if ids[3] != ids[4] || ids[3] == ids[5] {
		t.Errorf("Forever ruleset+faction scope: %v", ids[3:])
	}
}

func TestConcurrentResolvesCreateOneID(t *testing.T) {
	d := testkit.New(t)
	keys := make([]C, 40)
	for i := range keys {
		keys[i] = C{Edition: "retail", Region: "us", Realm: "Area 52", Name: fmt.Sprint("p", i), ArmoryID: int64(1000 + i)}
	}
	results := make([][]int64, 6)
	var wg sync.WaitGroup
	for w := range results {
		wg.Add(1)
		go func(w int) {
			defer wg.Done()
			// Each worker sees the keys in a different order.
			in := append([]C(nil), keys[w:]...)
			in = append(in, keys[:w]...)
			err := pgx.BeginFunc(context.Background(), d.Pool, func(tx pgx.Tx) error {
				ids, err := identity.ResolveCharacters(context.Background(), tx, in)
				if err != nil {
					return err
				}
				byKey := make([]int64, len(keys))
				for i, id := range ids {
					byKey[(i+w)%len(keys)] = id
				}
				results[w] = byKey
				return nil
			})
			if err != nil {
				t.Error(err)
			}
		}(w)
	}
	wg.Wait()
	for w := 1; w < len(results); w++ {
		for i := range keys {
			if results[w] != nil && results[0] != nil && results[w][i] != results[0][i] {
				t.Fatalf("key %d: worker %d got %d, worker 0 got %d", i, w, results[w][i], results[0][i])
			}
		}
	}
	var n int
	if err := d.Pool.QueryRow(context.Background(), `SELECT count(*) FROM wc.character_identity`).Scan(&n); err != nil || n != len(keys) {
		t.Errorf("identities = %d (%v), want %d", n, err, len(keys))
	}
}

func TestIngestRoleResolvesButCannotWrite(t *testing.T) {
	d := testkit.New(t)
	u, _ := url.Parse(d.URL)
	u.User = url.User("wc_ingest")
	c, err := pgx.Connect(context.Background(), u.String())
	if err != nil {
		t.Skipf("cannot log in as wc_ingest: %v", err)
	}
	defer c.Close(context.Background())
	err = pgx.BeginFunc(context.Background(), c, func(tx pgx.Tx) error {
		_, err := identity.ResolveCharacters(context.Background(), tx, []C{{Edition: "retail", Region: "us", Realm: "Illidan", Name: "Ida"}})
		return err
	})
	if err != nil {
		t.Errorf("ingest resolve: %v", err)
	}
	if _, err := c.Exec(context.Background(), `INSERT INTO wc.character_identity (edition, region) VALUES ('retail', 'us')`); err == nil {
		t.Error("ingest wrote wc.character_identity directly")
	}
}

func TestEmptyNameIsAnError(t *testing.T) {
	d := testkit.New(t)
	err := pgx.BeginFunc(context.Background(), d.Pool, func(tx pgx.Tx) error {
		_, err := identity.ResolveCharacters(context.Background(), tx, []C{{Edition: "retail", Region: "us", Realm: "Illidan", Name: "  "}})
		return err
	})
	if err == nil {
		t.Error("empty name resolved")
	}
}
