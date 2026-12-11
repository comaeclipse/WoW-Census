package web

import (
	"context"
	"testing"

	"wowcensus.io/go-site/internal/testkit"
)

func TestGuildHashMatchesSQL(t *testing.T) {
	d := testkit.New(t)
	ctx := context.Background()
	for _, row := range [][3]string{
		{"classic", "realm:us:classic:Pagle-Alliance", "Everlook"},
		{"forever", "forever:us:PvE:Horde", "Alpha"},
		{"forever", "realm:us:forever:CAMWOW US1 Realm 3 PvE-Horde", "Alpha"},
	} {
		var got string
		if err := d.Pool.QueryRow(ctx, `SELECT wc.guild_hash_id($1, $2, $3)`, row[0], row[1], row[2]).Scan(&got); err != nil {
			t.Fatal(err)
		}
		if want := guildHashID(row[0], row[1], row[2]); got != want {
			t.Fatalf("guild_hash_id(%q, %q, %q) = %s, Go %s", row[0], row[1], row[2], got, want)
		}
	}
}

func TestServeGuildAlias(t *testing.T) {
	d := testkit.New(t)
	ctx := context.Background()
	cgame := "realm:us:forever:CAMWOW US1 Realm 3 PvE-Horde"
	d.Exec(t, `INSERT INTO wc.census_cnt_guild (edition, cgame, guild, n) VALUES ('forever', $1, 'Alpha', 4)`, cgame)
	var id, scope string
	if err := d.Pool.QueryRow(ctx, `SELECT id, scope FROM wc.serve_guild_id WHERE edition = 'forever' AND guild = 'Alpha'`).Scan(&id, &scope); err != nil {
		t.Fatal(err)
	}
	if scope != "forever:us:PvE:Horde" || id != guildHashID("forever", scope, "Alpha") {
		t.Fatalf("id %s scope %s", id, scope)
	}
	var legacy, alias string
	if err := d.Pool.QueryRow(ctx, `SELECT legacy_id, id FROM wc.serve_guild_alias WHERE edition = 'forever'`).Scan(&legacy, &alias); err != nil {
		t.Fatal(err)
	}
	if legacy != guildHashID("forever", cgame, "Alpha") || alias != id {
		t.Fatalf("alias %s -> %s, want %s -> %s", legacy, alias, guildHashID("forever", cgame, "Alpha"), id)
	}

	d.Exec(t, `CREATE TABLE marketlens_import.census_guilds (
		source_game text, id text, legacy_id text)`)
	d.Exec(t, `INSERT INTO marketlens_import.census_guilds VALUES ('forever', $1, '111111111111')`, id)
	var n int64
	if err := d.Pool.QueryRow(ctx, `SELECT wc.serve_fill_guild_alias()`).Scan(&n); err != nil || n != 1 {
		t.Fatalf("fill = %d (%v)", n, err)
	}
	var resolved string
	if err := d.Pool.QueryRow(ctx, `SELECT id FROM wc.serve_guild_alias WHERE edition = 'forever' AND legacy_id = '111111111111'`).Scan(&resolved); err != nil || resolved != id {
		t.Fatalf("legacy resolve %s (%v)", resolved, err)
	}

	d.Exec(t, `DELETE FROM wc.census_cnt_guild WHERE edition = 'forever'`)
	var games int
	if err := d.Pool.QueryRow(ctx, `SELECT count(*) FROM wc.serve_guild_game WHERE edition = 'forever'`).Scan(&games); err != nil || games != 0 {
		t.Fatalf("games after delete = %d (%v)", games, err)
	}
	var kept string
	if err := d.Pool.QueryRow(ctx, `SELECT id FROM wc.serve_guild_id WHERE edition = 'forever' AND guild = 'Alpha'`).Scan(&kept); err != nil || kept != id {
		t.Fatalf("id kept %s (%v)", kept, err)
	}
}
