package census_test

import (
	"context"
	"fmt"
	"math/rand"
	"testing"

	"wowcensus.io/go-site/internal/testkit"
)

func TestGuildScopeNames(t *testing.T) {
	d := testkit.New(t)
	for in, want := range map[string]string{
		"realm:us:forever:CAMWOW US1 Realm 3 PvE-Horde":       "forever:us:PvE:Horde",
		"realm:eu:forever:CAMWOW EU4 Realm 2 RP PvP-Alliance": "forever:eu:RP-PvP:Alliance",
		"realm:kr:forever:CAMWOW KR1 서버 2 PvP-Horde":          "forever:kr:PvP:Horde",
		"realm:us:forever:CAMWOW US0 Realm 0 PvE":             "forever:us:PvE:",
		"realm:us:forever:CAMWOW AU1 Realm 1 PvE-Horde":       "realm:us:forever:CAMWOW AU1 Realm 1 PvE-Horde",
		"realm:us:forever:Somewhere Else-Horde":               "realm:us:forever:Somewhere Else-Horde",
	} {
		var got string
		if err := d.Pool.QueryRow(context.Background(), `SELECT wc.guild_scope('forever', $1)`, in).Scan(&got); err != nil || got != want {
			t.Errorf("guild_scope(%q) = %q (%v), want %q", in, got, err, want)
		}
	}
	var other string
	if err := d.Pool.QueryRow(context.Background(), `SELECT wc.guild_scope('classic', 'realm:us:forever:CAMWOW US1 Realm 3 PvE-Horde')`).Scan(&other); err != nil || other != "realm:us:forever:CAMWOW US1 Realm 3 PvE-Horde" {
		t.Errorf("non-Forever scope = %q (%v)", other, err)
	}
}

// A Forever character on several collector realms of one ruleset counts once
// per merged guild; random moves, guild changes and deletes against a recount.
func TestForeverGuildScopeMatchesRecount(t *testing.T) {
	d := setup(t)
	realms := []string{
		"realm:us:forever:CAMWOW US1 Realm 3 PvE-Horde", "realm:us:forever:CAMWOW US2 Realm 5 PvE-Horde",
		"realm:us:forever:CAMWOW US1 Realm 8 PvP-Horde", "realm:us:forever:CAMWOW AU1 Realm 1 PvE-Horde",
	}
	for _, r := range realms {
		d.Exec(t, `INSERT INTO marketlens_import.datasets VALUES ($1, 'forever')`, r)
	}
	rng := rand.New(rand.NewSource(11))
	guilds := []string{"", "Alpha", "Beta", "Gamma"}
	for round := 0; round < 10; round++ {
		for i := 0; i < 50; i++ {
			game, name := realms[rng.Intn(len(realms))], fmt.Sprint("f", rng.Intn(40))
			if rng.Intn(8) == 0 {
				d.Exec(t, `DELETE FROM marketlens_import.characters WHERE game = $1 AND name = $2`, game, name)
				continue
			}
			put(t, d, game, "forever", "", name, 60, "Orc", guilds[rng.Intn(len(guilds))],
				int64(1790139600-5*86400+rng.Intn(10)*86400))
		}
		drain(t, d)
		checkAll(t, d)
		diffCount(t, d, "guild scope", `SELECT edition, scope, guild, n, n_active FROM wc.census_cnt_guild_scope`,
			`SELECT edition, wc.guild_scope(edition, cgame), guild, count(DISTINCT identity),
			        count(DISTINCT identity) FILTER (WHERE last_seen >= 1790139600)
			   FROM wc.census_member WHERE edition = 'forever' AND counted AND btrim(coalesce(guild, '')) <> ''
			  GROUP BY 1, 2, 3`)
	}
	var merged int
	if err := d.Pool.QueryRow(context.Background(), `SELECT count(*) FROM wc.census_cnt_guild_scope WHERE scope = 'forever:us:PvE:Horde'`).Scan(&merged); err != nil || merged == 0 {
		t.Fatalf("no merged US PvE Horde guilds (%v)", err)
	}
}
