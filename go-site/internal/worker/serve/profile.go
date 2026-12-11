package serve

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strings"

	"github.com/jackc/pgx/v5"

	"wowcensus.io/go-site/internal/worker/feed"
)

const (
	// ProfileConsumer is the wc.feed_consumer name. Claude subscribes it to
	// inspect and armory_profile. Grok does not insert that row.
	ProfileConsumer = "serve_class_race"
	// ProfileScope is the wc.page_invalidation scope for class and race pages.
	ProfileScope = "profile"
)

// Talent is one selected talent. Icon is the catalog icon the pages show.
type Talent struct {
	Node   string `json:"node"`
	Name   string `json:"name"`
	Icon   string `json:"icon"`
	Branch string `json:"branch"`
	Rank   int    `json:"rank"`
	Max    int    `json:"max"`
}

// Points is one classic tree's spent points.
type Points struct {
	Tree   string `json:"tree"`
	Points int    `json:"points"`
}

// Contribution is one character's current class/race-page build.
// Nil, or a build that is not kept, removes the character.
type Contribution struct {
	ClassFile      string
	Race           string
	Classification string
	Provenance     string
	Level          int
	Talents        []Talent
	Points         []Points
}

// ReadBuild returns the character's current build. The feed key is the
// character identity id. Nil means the character has no build.
type ReadBuild func(ctx context.Context, tx pgx.Tx, edition, key string) (*Contribution, error)

// Profiles folds inspect and Armory builds into the class and race page rows.
type Profiles struct {
	Read ReadBuild
}

func (c *Contribution) kept(edition string) bool {
	if c == nil || c.ClassFile == "" {
		return false
	}
	if edition == "retail" || edition == "mop-classic" {
		return c.Classification != "" && c.Classification != "Unknown build"
	}
	return len(c.Talents) > 0
}

// buildTree is the profile_build.tree value: the spec, or hybrid / unknown.
func (c *Contribution) buildTree() string {
	if strings.Contains(c.Classification, "/") {
		return "hybrid"
	}
	if c.Classification == "" || c.Classification == "Unknown build" {
		return "unknown"
	}
	return c.Classification
}

type seenRow struct {
	exists bool
	c      Contribution
}

// Apply is the feed callback. A redelivery reads the same build and adds nothing.
func (p *Profiles) Apply(ctx context.Context, tx pgx.Tx, items []feed.Item) error {
	if p.Read == nil {
		return fmt.Errorf("serve profile: no build reader")
	}
	sort.Slice(items, func(i, j int) bool {
		if items[i].Edition != items[j].Edition {
			return items[i].Edition < items[j].Edition
		}
		return items[i].Key < items[j].Key
	})
	type id struct{ edition, key string }
	var order []id
	seen := map[id]bool{}
	var editions []string
	for _, it := range items {
		if it.Kind != "inspect" && it.Kind != "armory_profile" {
			return fmt.Errorf("serve profile: unexpected kind %q", it.Kind)
		}
		k := id{it.Edition, it.Key}
		if seen[k] {
			continue
		}
		seen[k] = true
		order = append(order, k)
		if len(editions) == 0 || editions[len(editions)-1] != it.Edition {
			editions = append(editions, it.Edition)
		}
	}
	for _, ed := range editions {
		if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1, 0))`, "wcprofile:"+ed); err != nil {
			return err
		}
	}
	dirty := map[string]bool{}
	for _, k := range order {
		old, err := lockSeen(ctx, tx, k.edition, k.key)
		if err != nil {
			return err
		}
		cur, err := p.Read(ctx, tx, k.edition, k.key)
		if err != nil {
			return err
		}
		if cur != nil && !cur.kept(k.edition) {
			cur = nil
		}
		if sameContribution(old, cur) {
			continue
		}
		if err := applyOne(ctx, tx, k.edition, k.key, old, cur); err != nil {
			return err
		}
		dirty[k.edition] = true
	}
	if len(dirty) == 0 {
		return nil
	}
	keys := make([]string, 0, len(dirty)*2)
	for ed := range dirty {
		keys = append(keys, "skin:classes:"+ed, "skin:races:"+ed)
	}
	sort.Strings(keys)
	return feed.Invalidate(ctx, tx, ProfileScope, keys)
}

func lockSeen(ctx context.Context, tx pgx.Tx, edition, key string) (seenRow, error) {
	var row seenRow
	var talents, points []byte
	err := tx.QueryRow(ctx, `SELECT class_file, race, tree, provenance, level, talents, points
		FROM wc_serve.profile_seen WHERE edition = $1 AND key = $2 FOR UPDATE`, edition, key).
		Scan(&row.c.ClassFile, &row.c.Race, &row.c.Classification, &row.c.Provenance, &row.c.Level, &talents, &points)
	if err == pgx.ErrNoRows {
		return seenRow{}, nil
	}
	if err != nil {
		return seenRow{}, err
	}
	row.exists = true
	if err := json.Unmarshal(talents, &row.c.Talents); err != nil {
		return seenRow{}, err
	}
	if len(points) > 0 {
		if err := json.Unmarshal(points, &row.c.Points); err != nil {
			return seenRow{}, err
		}
	}
	return row, nil
}

func sameContribution(old seenRow, cur *Contribution) bool {
	if !old.exists && cur == nil {
		return true
	}
	if !old.exists || cur == nil {
		return false
	}
	a, _ := json.Marshal(old.c)
	b, _ := json.Marshal(*cur)
	return string(a) == string(b)
}

func applyOne(ctx context.Context, tx pgx.Tx, edition, key string, old seenRow, cur *Contribution) error {
	if old.exists {
		if err := addContribution(ctx, tx, edition, &old.c, -1); err != nil {
			return err
		}
	}
	if cur == nil {
		_, err := tx.Exec(ctx, `DELETE FROM wc_serve.profile_seen WHERE edition = $1 AND key = $2`, edition, key)
		return err
	}
	if err := addContribution(ctx, tx, edition, cur, 1); err != nil {
		return err
	}
	talents, err := json.Marshal(cur.Talents)
	if err != nil {
		return err
	}
	points, err := json.Marshal(cur.Points)
	if err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `INSERT INTO wc_serve.profile_seen
		(edition, key, class_file, race, tree, bucket, provenance, level, talents, points)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10)
		ON CONFLICT (edition, key) DO UPDATE SET
			class_file = excluded.class_file, race = excluded.race, tree = excluded.tree,
			bucket = excluded.bucket, provenance = excluded.provenance, level = excluded.level,
			talents = excluded.talents, points = excluded.points`,
		edition, key, cur.ClassFile, cur.Race, cur.Classification, cur.buildTree(), cur.Provenance, cur.Level, string(talents), string(points))
	return err
}

func addContribution(ctx context.Context, tx pgx.Tx, edition string, c *Contribution, sign int) error {
	prov := c.Provenance
	if prov == "" {
		prov = "inspect"
	}
	if _, err := tx.Exec(ctx, `INSERT INTO wc_serve.profile_build (edition, race, class_file, tree, provenance, n)
		VALUES ($1,$2,$3,$4,$5,$6)
		ON CONFLICT (edition, race, class_file, tree, provenance)
		DO UPDATE SET n = wc_serve.profile_build.n + excluded.n`,
		edition, c.Race, c.ClassFile, c.buildTree(), prov, sign); err != nil {
		return err
	}
	if c.Level > 0 {
		if _, err := tx.Exec(ctx, `INSERT INTO wc_serve.profile_level (edition, race, class_file, tree, level, n)
			VALUES ($1,$2,$3,$4,$5,$6)
			ON CONFLICT (edition, race, class_file, tree, level)
			DO UPDATE SET n = wc_serve.profile_level.n + excluded.n`,
			edition, c.Race, c.ClassFile, c.buildTree(), c.Level, sign); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO wc_serve.profile_level (edition, race, class_file, tree, level, n)
			VALUES ($1,$2,'','',$3,$4)
			ON CONFLICT (edition, race, class_file, tree, level)
			DO UPDATE SET n = wc_serve.profile_level.n + excluded.n`,
			edition, c.Race, c.Level, sign); err != nil {
			return err
		}
	}
	for _, pt := range c.Points {
		if pt.Tree == "" || pt.Points == 0 {
			continue
		}
		if _, err := tx.Exec(ctx, `INSERT INTO wc_serve.profile_points (edition, race, class_file, tree, points)
			VALUES ($1,$2,$3,$4,$5)
			ON CONFLICT (edition, race, class_file, tree)
			DO UPDATE SET points = wc_serve.profile_points.points + excluded.points`,
			edition, c.Race, c.ClassFile, pt.Tree, sign*pt.Points); err != nil {
			return err
		}
	}
	spec := c.buildTree() != "hybrid" && c.buildTree() != "unknown"
	seenNode := map[string]bool{}
	for _, t := range c.Talents {
		if t.Node == "" || seenNode[t.Node] {
			continue
		}
		seenNode[t.Node] = true
		tree := t.Branch
		if tree == "" {
			tree = c.Classification
		}
		if tree == "" {
			tree = "Unmapped"
		}
		if err := addTalent(ctx, tx, edition, c, tree, t, sign, false); err != nil {
			return err
		}
		if spec {
			if err := addTalent(ctx, tx, edition, c, c.buildTree(), t, sign, true); err != nil {
				return err
			}
		}
	}
	_, err := tx.Exec(ctx, `DELETE FROM wc_serve.profile_build WHERE edition = $1 AND n <= 0`, edition)
	if err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `DELETE FROM wc_serve.profile_level WHERE edition = $1 AND n <= 0`, edition); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `DELETE FROM wc_serve.profile_points WHERE edition = $1 AND points <= 0`, edition); err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `DELETE FROM wc_serve.profile_talent WHERE edition = $1 AND n <= 0`, edition)
	return err
}

func addTalent(ctx context.Context, tx pgx.Tx, edition string, c *Contribution, tree string, t Talent, sign int, specOnly bool) error {
	icon := t.Icon
	_, err := tx.Exec(ctx, `INSERT INTO wc_serve.profile_talent
		(edition, race, class_file, tree, node, name, icon, max_rank, n, rank_sum, spec_only)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11)
		ON CONFLICT (edition, race, class_file, tree, node, spec_only) DO UPDATE SET
			n = wc_serve.profile_talent.n + excluded.n,
			rank_sum = wc_serve.profile_talent.rank_sum + excluded.rank_sum,
			name = CASE WHEN excluded.n > 0 THEN excluded.name ELSE wc_serve.profile_talent.name END,
			icon = CASE WHEN excluded.n > 0 AND excluded.icon <> '' THEN excluded.icon ELSE wc_serve.profile_talent.icon END,
			max_rank = CASE WHEN excluded.n > 0 THEN excluded.max_rank ELSE wc_serve.profile_talent.max_rank END`,
		edition, c.Race, c.ClassFile, tree, t.Node, t.Name, icon, t.Max, sign, sign*t.Rank, specOnly)
	return err
}
