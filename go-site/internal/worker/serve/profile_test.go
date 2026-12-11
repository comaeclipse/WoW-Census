package serve_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"wowcensus.io/go-site/internal/testkit"
	"wowcensus.io/go-site/internal/worker/feed"
	"wowcensus.io/go-site/internal/worker/serve"
)

const profileFixture = `
CREATE TABLE profile_src (
    edition text NOT NULL,
    key text NOT NULL,
    class_file text NOT NULL,
    race text NOT NULL,
    classification text NOT NULL,
    provenance text NOT NULL,
    level int NOT NULL,
    node text NOT NULL,
    name text NOT NULL,
    icon text NOT NULL,
    rank int NOT NULL,
    max_rank int NOT NULL,
    branch text NOT NULL,
    PRIMARY KEY (edition, key)
);
INSERT INTO wc.feed_consumer (name, owner, kinds)
VALUES ('serve_class_race', 'grok', '{inspect,armory_profile}')
ON CONFLICT (name) DO UPDATE SET enabled = true, kinds = excluded.kinds;
`

func TestProfileIconsAndRedelivery(t *testing.T) {
	d := testkit.New(t)
	d.Exec(t, profileFixture)
	p := &serve.Profiles{Read: profileRead}
	c := &feed.Consumer{Pool: d.Pool, Name: serve.ProfileConsumer, Owner: "test", Lease: time.Minute}
	ctx := context.Background()

	writeProfile(t, d, "classic", "7", "PALADIN", "Human", "Retribution", "inspect", 60,
		"123", "Conviction", "spell_holy_conviction", 5, 5, "Retribution")
	if _, err := c.Process(ctx, 10, p.Apply); err != nil {
		t.Fatal(err)
	}
	var n int
	var icon string
	if err := d.Pool.QueryRow(ctx, `SELECT n, icon FROM wc_serve.profile_talent
		WHERE edition='classic' AND class_file='PALADIN' AND node='123' AND spec_only`).Scan(&n, &icon); err != nil {
		t.Fatal(err)
	}
	if n != 1 || icon != "spell_holy_conviction" {
		t.Fatalf("talent n=%d icon=%s", n, icon)
	}

	// Same facts emitted again must not double the count.
	writeProfile(t, d, "classic", "7", "PALADIN", "Human", "Retribution", "inspect", 60,
		"123", "Conviction", "spell_holy_conviction", 5, 5, "Retribution")
	if _, err := c.Process(ctx, 10, p.Apply); err != nil {
		t.Fatal(err)
	}
	if err := d.Pool.QueryRow(ctx, `SELECT n FROM wc_serve.profile_talent
		WHERE edition='classic' AND node='123' AND spec_only`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Fatalf("redelivery counted %d", n)
	}

	writeProfile(t, d, "classic", "7", "PALADIN", "Human", "Holy", "armory", 60,
		"9", "Divine Strength", "spell_holy_healingfocus", 3, 5, "Holy")
	if _, err := c.Process(ctx, 10, p.Apply); err != nil {
		t.Fatal(err)
	}
	var left int
	err := d.Pool.QueryRow(ctx, `SELECT n FROM wc_serve.profile_talent WHERE edition='classic' AND node='123' AND spec_only`).Scan(&left)
	if !errors.Is(err, pgx.ErrNoRows) {
		t.Fatalf("old talent left n=%d err=%v", left, err)
	}
	if err := d.Pool.QueryRow(ctx, `SELECT n, icon FROM wc_serve.profile_talent
		WHERE edition='classic' AND node='9' AND spec_only`).Scan(&n, &icon); err != nil {
		t.Fatal(err)
	}
	if n != 1 || icon != "spell_holy_healingfocus" {
		t.Fatalf("moved talent n=%d icon=%s", n, icon)
	}

	if _, err := d.Pool.Exec(ctx, `DELETE FROM profile_src WHERE key='7'`); err != nil {
		t.Fatal(err)
	}
	if err := pgx.BeginFunc(ctx, d.Pool, func(tx pgx.Tx) error {
		return feed.Emit(ctx, tx, "inspect", "classic", []string{"7"})
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Process(ctx, 10, p.Apply); err != nil {
		t.Fatal(err)
	}
	err = d.Pool.QueryRow(ctx, `SELECT n FROM wc_serve.profile_build WHERE edition='classic'`).Scan(&left)
	if !errors.Is(err, pgx.ErrNoRows) {
		t.Fatalf("build remained n=%d err=%v", left, err)
	}
}

func profileRead(ctx context.Context, tx pgx.Tx, edition, key string) (*serve.Contribution, error) {
	var c serve.Contribution
	var node, name, icon, branch string
	var rank, max int
	err := tx.QueryRow(ctx, `SELECT class_file, race, classification, provenance, level, node, name, icon, rank, max_rank, branch
		FROM profile_src WHERE edition=$1 AND key=$2`, edition, key).
		Scan(&c.ClassFile, &c.Race, &c.Classification, &c.Provenance, &c.Level, &node, &name, &icon, &rank, &max, &branch)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	c.Talents = []serve.Talent{{Node: node, Name: name, Icon: icon, Branch: branch, Rank: rank, Max: max}}
	c.Points = []serve.Points{{Tree: branch, Points: rank}}
	return &c, nil
}

func writeProfile(t *testing.T, d *testkit.DB, edition, key, class, race, spec, prov string, level int, node, name, icon string, rank, max int, branch string) {
	t.Helper()
	ctx := context.Background()
	err := pgx.BeginFunc(ctx, d.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `INSERT INTO profile_src VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13)
			ON CONFLICT (edition, key) DO UPDATE SET
				class_file=excluded.class_file, race=excluded.race, classification=excluded.classification,
				provenance=excluded.provenance, level=excluded.level, node=excluded.node, name=excluded.name,
				icon=excluded.icon, rank=excluded.rank, max_rank=excluded.max_rank, branch=excluded.branch`,
			edition, key, class, race, spec, prov, level, node, name, icon, rank, max, branch); err != nil {
			return err
		}
		return feed.Emit(ctx, tx, "inspect", edition, []string{key})
	})
	if err != nil {
		t.Fatal(err)
	}
}
