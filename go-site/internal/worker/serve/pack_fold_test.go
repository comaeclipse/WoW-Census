package serve

import (
	"context"
	"errors"
	"fmt"
	"math/rand"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"wowcensus.io/go-site/internal/store"
	"wowcensus.io/go-site/internal/testkit"
)

// TestPackFoldParity drives random input changes through the keyed fold and
// checks, after every step, that each edition's talent and gear pages equal
// the full build's: same rows in the same order, same names and items at the
// same indexes, same counts. Windows are shrunk so members enter and leave.
func TestPackFoldParity(t *testing.T) {
	armoryPackLimit, inspectPackLimit = 6, 5
	packBootstrapBatch, packInspectBatch = 3, 3
	t.Cleanup(func() {
		armoryPackLimit, inspectPackLimit = 20000, 10000
		packBootstrapBatch, packInspectBatch = 500, 1000
	})
	seeds := []int64{20261212, 3, 7}
	if v, err := strconv.ParseInt(os.Getenv("WC_PACK_SEED"), 10, 64); err == nil {
		seeds = []int64{v}
	}
	for _, seed := range seeds {
		t.Run(strconv.FormatInt(seed, 10), func(t *testing.T) { packFoldParity(t, seed) })
	}
}

func packFoldParity(t *testing.T, seed int64) {
	d := testkit.New(t)
	ctx := context.Background()
	st, err := store.Open(ctx, d.URL, "")
	if err != nil {
		t.Fatal(err)
	}
	f := &packFixture{t: t, d: d, r: rand.New(rand.NewSource(seed)), base: time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)}
	f.setup()
	for i := 0; i < 12; i++ {
		f.step()
	}
	editions := []string{"classic", "classic-beta", "forever", "retail"}
	if _, err := foldPack(ctx, d.Pool); err != nil { // bounded bootstrap
		t.Fatal(err)
	}
	// Before publication, store must NOT serve keyed rows (falls back to legacy / ErrNotFound).
	if _, err := st.TalentPage(ctx, "retail"); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("unpublished TalentPage returned err=%v, want ErrNotFound", err)
	}
	// Publish via deploy/publish-serve-pack.sql.
	pubSQL, err := os.ReadFile(filepath.Join("..", "..", "..", "deploy", "publish-serve-pack.sql"))
	if err != nil {
		t.Fatal(err)
	}
	f.exec(string(pubSQL))
	f.compare(st, editions, "bootstrap")
	for step := 0; step < 40; step++ {
		n := 1 + f.r.Intn(6)
		for i := 0; i < n; i++ {
			f.step()
		}
		if step == 25 {
			// The retail backfill finishes with item and profile rows:
			// both pages change mode, which rebuilds the edition.
			f.exec(`INSERT INTO wc.serve_item_backfill (edition, last_id, done) VALUES ('retail', 0, true)`)
			f.exec(`INSERT INTO wc_serve.profile_seen (edition, key, class_file, race, tree, bucket, provenance, level,
				talent_node, talent_name, talent_icon, talent_branch, talent_rank, talent_max, point_tree, point_spent)
				VALUES ('retail', '900', 'PALADIN', 'Human', 'Holy', 'holy', 'armory', 80, '{1}', '{Holy Shock}', '{i}', '{Holy}', '{1}', '{1}', '{Holy}', '{1}')`)
			f.exec(`INSERT INTO wc.serve_item_applied (edition, identity, item_id, slot, name, quality, class_file, race, faction, level, enchanted)
				VALUES ('retail', '900', 19019, 'MAIN_HAND', 'Thunderfury', 4, 'PALADIN', 'Human', 'Alliance', 80, false)`)
		}
		for {
			if _, err := foldPack(ctx, d.Pool); err != nil {
				t.Fatalf("step %d: %v", step, err)
			}
			var left int
			if err := d.Pool.QueryRow(ctx, `SELECT count(*) FROM wc.serve_pack_change`).Scan(&left); err != nil {
				t.Fatal(err)
			}
			if left == 0 {
				break
			}
		}
		f.compare(st, editions, fmt.Sprintf("step %d", step))
	}
	var members, rows, modes int
	if err := d.Pool.QueryRow(ctx, `SELECT count(*) FROM wc.serve_pack_member WHERE edition = 'forever' AND seg = 'armory'`).Scan(&members); err != nil || members != armoryPackLimit {
		t.Fatalf("forever armory window %d members (%v)", members, err)
	}
	if err := d.Pool.QueryRow(ctx, `SELECT count(DISTINCT (source_game, page)) FROM wc.serve_pack_row`).Scan(&rows); err != nil || rows < 7 {
		t.Fatalf("pages with rows %d (%v)", rows, err)
	}
	if err := d.Pool.QueryRow(ctx, `SELECT count(*) FROM wc.serve_pack_state WHERE source_game = 'retail'
		AND mode IN ('seen', 'applied')`).Scan(&modes); err != nil || modes != 2 {
		t.Fatalf("retail modes after backfill %d (%v)", modes, err)
	}
}

type packFixture struct {
	t        *testing.T
	d        *testkit.DB
	r        *rand.Rand
	base     time.Time
	retail   []int64
	forever  []int64
	nextChar int64
}

func (f *packFixture) exec(q string, args ...any) {
	f.t.Helper()
	if _, err := f.d.Pool.Exec(context.Background(), q, args...); err != nil {
		f.t.Fatalf("%v\n%s", err, q)
	}
}

func (f *packFixture) when() any {
	if f.r.Intn(8) == 0 {
		return nil
	}
	return f.base.Add(time.Duration(f.r.Intn(10)) * time.Hour)
}

var packItems = []struct {
	id      int
	name    string
	quality string
}{{19019, "Thunderfury", "LEGENDARY"}, {17182, "Sulfuras", "LEGENDARY"}, {18832, "Brutality Blade", "EPIC"}, {2578, "Barbaric Linen Vest", "UNCOMMON"}, {6125, "Brawler's Pants", "COMMON"}}
var packSlots = []string{"HEAD", "CHEST", "MAIN_HAND", "OFF_HAND", "FINGER_1", "FINGER_2", "LEGS", "BOGUS"}

func (f *packFixture) setup() {
	for i, it := range packItems {
		f.exec(`INSERT INTO marketlens_import.armory_item_variants (variant_key, item_id, name, quality, lines) VALUES ($1, $2, $3, $4, '{}')`,
			fmt.Sprintf("v%d", i), it.id, it.name, it.quality)
		// Same item, another name: the page keeps the first one in row order.
		f.exec(`INSERT INTO marketlens_import.armory_item_variants (variant_key, item_id, name, quality, lines) VALUES ($1, $2, $3, 'RARE', '{}')`,
			fmt.Sprintf("w%d", i), it.id, it.name+" (old)")
		f.exec(`INSERT INTO marketlens_import.forever_armory_item_variants (variant_key, item_id, name, quality, lines) VALUES ($1, $2, $3, $4, '{}')`,
			fmt.Sprintf("v%d", i), it.id, it.name, it.quality)
	}
	f.exec(`INSERT INTO wc.serve_item_backfill (edition, last_id, done) VALUES ('classic', 0, true), ('forever', 0, true)`)
	for i := 0; i < 9; i++ {
		f.newRetail()
		f.newForever()
	}
}

func (f *packFixture) newRetail() {
	f.nextChar++
	id := f.nextChar
	f.retail = append(f.retail, id)
	f.exec(`INSERT INTO marketlens_import.character_armory_profiles
		(source_game, public_id, region, character_id, realm_name, realm_slug, name, name_slug,
		 fetched_at, profile_json, class_id, race_name, faction, level, last_login_at)
		VALUES ('retail', $1, $2, $3, 'Area 52', 'area-52', $4, $5, now(), '{}', 2, $6, $7, 80, $8)`,
		fmt.Sprintf("pub%09d", id), []string{"us", "eu"}[f.r.Intn(2)], id, fmt.Sprintf("Char%d", id), fmt.Sprintf("char%d", id),
		[]string{"Human", "Dwarf", "Orc"}[f.r.Intn(3)], []string{"Alliance", "Horde"}[f.r.Intn(2)], f.when())
	f.retailBuild(id)
	f.retailGear(id)
}

func (f *packFixture) region(table string, id int64) string {
	var region string
	q := `SELECT region FROM marketlens_import.` + table + ` WHERE character_id = $1`
	if err := f.d.Pool.QueryRow(context.Background(), q, id).Scan(&region); err != nil {
		f.t.Fatal(err)
	}
	return region
}

func (f *packFixture) retailBuild(id int64) {
	if f.r.Intn(5) == 0 {
		return
	}
	f.exec(`INSERT INTO marketlens_import.character_armory_builds
		(source_game, region, character_id, snapshot_at, active_spec_id, has_spec, has_loadout,
		 trees, entries, refs, ranks, default_points, descriptions)
		VALUES ('retail', $1, $2, $3, $4, true, false, '{}', '{}', '{}', '{}', '{}', '{}')`,
		f.region("character_armory_profiles", id), id, f.base.Add(time.Duration(f.r.Intn(100000))*time.Second), []int{65, 66, 70, 0}[f.r.Intn(4)])
}

func (f *packFixture) retailGear(id int64) {
	region := f.region("character_armory_profiles", id)
	f.exec(`DELETE FROM marketlens_import.character_armory_gear WHERE source_game = 'retail' AND character_id = $1`, id)
	for ord := 0; ord < f.r.Intn(4); ord++ {
		v := fmt.Sprintf("%c%d", "vw"[f.r.Intn(2)], f.r.Intn(len(packItems)))
		f.exec(`INSERT INTO marketlens_import.character_armory_gear (source_game, region, character_id, ord, slot_type, item_id, variant_id, ilvl, enchants)
			SELECT 'retail', $1, $2, $3, $4, item_id, variant_id, 80, $5 FROM marketlens_import.armory_item_variants WHERE variant_key = $6`,
			region, id, ord, packSlots[f.r.Intn(len(packSlots))], []string{}, v)
	}
}

func (f *packFixture) newForever() {
	f.nextChar++
	id := f.nextChar
	f.forever = append(f.forever, id)
	f.exec(`INSERT INTO marketlens_import.forever_armory_profiles
		(region, character_id, name, full_name, slug, fetched_at, run_id, profile_json, class_id, race_name, faction, level, last_login_at)
		VALUES ($1, $2, $3, $3, $4, now(), 1, '{}', $5, 'Human', 'Alliance', 25, $6)`,
		[]string{"us", "eu"}[f.r.Intn(2)], id, fmt.Sprintf("Hero%d", id), fmt.Sprintf("hero%d", id), 1+f.r.Intn(3), f.when())
	f.foreverTalents(id)
}

func (f *packFixture) foreverTalents(id int64) {
	region := f.region("forever_armory_profiles", id)
	at := f.base.Add(time.Duration(f.r.Intn(1000000)) * time.Second)
	for i := 0; i < f.r.Intn(4); i++ {
		f.exec(`INSERT INTO marketlens_import.forever_armory_talents
			(region, character_id, snapshot_at, group_index, specialization_index, is_active, specialization_name,
			 talent_index, talent_name, talent_json)
			VALUES ($1, $2, $3, 0, 0, true, $4, $5, $6, '{}') ON CONFLICT DO NOTHING`,
			region, id, at, []string{"Arms", "Fury"}[f.r.Intn(2)], i, []string{"Cleave", "Rend", "Charge", "Bloodrage"}[f.r.Intn(4)])
	}
}

func (f *packFixture) inspect() {
	ed := []string{"retail", "classic-beta", "forever", "classic"}[f.r.Intn(4)]
	guid := fmt.Sprintf("Player-1-%04d", f.r.Intn(12))
	gear := `[]`
	if f.r.Intn(3) > 0 {
		var parts []string
		for i := 0; i < 1+f.r.Intn(3); i++ {
			it := packItems[f.r.Intn(len(packItems))]
			name := it.name
			if f.r.Intn(3) == 0 {
				name += " (seen)"
			}
			parts = append(parts, fmt.Sprintf(`{"slot":%d,"id":%d,"name":%q,"quality":%d,"enchant":%d}`, 1+f.r.Intn(19), it.id, name, f.r.Intn(5), f.r.Intn(2)))
		}
		gear = "[" + strings.Join(parts, ",") + "]"
	}
	f.exec(`INSERT INTO marketlens_import.character_inspects
		(source_game, guid, captured_at, raw_name, name, class_file, race, faction, game, level,
		 schema_version, match_status, collector, nodes_json, raw_json, gear_json)
		VALUES ($1, $2, $3, 'X', 'X', $4, 'Orc', '', $5, 60, 1, 'matched', 'test', '[]', '{}', $6) ON CONFLICT DO NOTHING`,
		ed, guid, 1775000000+f.r.Intn(8), []string{"WARRIOR", "MAGE"}[f.r.Intn(2)], []string{"x-Horde", "x-Alliance"}[f.r.Intn(2)], gear)
}

func (f *packFixture) step() {
	pick := func(ids []int64) int64 { return ids[f.r.Intn(len(ids))] }
	switch f.r.Intn(12) {
	case 0:
		f.newRetail()
	case 1:
		f.exec(`UPDATE marketlens_import.character_armory_profiles SET last_login_at = $2 WHERE source_game = 'retail' AND character_id = $1`, pick(f.retail), f.when())
	case 2:
		f.exec(`UPDATE marketlens_import.character_armory_profiles SET level = level + 1, race_name = 'Draenei' WHERE source_game = 'retail' AND character_id = $1`, pick(f.retail))
	case 3:
		id := pick(f.retail)
		f.exec(`DELETE FROM marketlens_import.character_armory_gear WHERE source_game = 'retail' AND character_id = $1`, id)
		f.exec(`DELETE FROM marketlens_import.character_armory_builds WHERE source_game = 'retail' AND character_id = $1`, id)
		f.exec(`DELETE FROM marketlens_import.character_armory_profiles WHERE source_game = 'retail' AND character_id = $1`, id)
		for i, v := range f.retail {
			if v == id {
				f.retail = append(f.retail[:i], f.retail[i+1:]...)
				break
			}
		}
		if len(f.retail) == 0 {
			f.newRetail()
		}
	case 4:
		id := pick(f.retail)
		f.retailGear(id)
		f.retailBuild(id)
	case 5, 6:
		f.inspect()
	case 7:
		f.newForever()
	case 8:
		id := pick(f.forever)
		f.exec(`UPDATE marketlens_import.forever_armory_profiles SET last_login_at = $2 WHERE character_id = $1`, id, f.when())
		f.foreverTalents(id)
	case 9:
		key := fmt.Sprint(f.r.Intn(8))
		f.exec(`DELETE FROM wc_serve.profile_seen WHERE edition = 'classic' AND key = $1`, key)
		if f.r.Intn(3) > 0 {
			f.exec(`INSERT INTO wc_serve.profile_seen (edition, key, class_file, race, tree, bucket, provenance, level,
				talent_node, talent_name, talent_icon, talent_branch, talent_rank, talent_max, point_tree, point_spent)
				VALUES ('classic', $1, $2, 'Human', $3, 'b', $4, 60, '{1,2}', $5, '{i,i}', '{A,A}', '{1,1}', '{1,1}', '{A}', '{2}')`,
				key, []string{"WARRIOR", "PRIEST"}[f.r.Intn(2)], []string{"Arms", "Holy", "hybrid"}[f.r.Intn(3)],
				[]string{"inspect", "armory"}[f.r.Intn(2)], []string{[]string{"Cleave", "Smite"}[f.r.Intn(2)], "Renew"})
		}
	case 10, 11:
		ed := []string{"classic", "forever"}[f.r.Intn(2)]
		ident := fmt.Sprint(f.r.Intn(8))
		it := packItems[f.r.Intn(len(packItems))]
		if f.r.Intn(3) == 0 {
			f.exec(`DELETE FROM wc.serve_item_applied WHERE edition = $1 AND identity = $2`, ed, ident)
			return
		}
		f.exec(`INSERT INTO wc.serve_item_applied (edition, identity, item_id, slot, name, quality, class_file, race, faction, level, enchanted)
			VALUES ($1, $2, $3, $4, $5, $6, 'WARRIOR', 'Human', 'Alliance', 60, $7) ON CONFLICT DO NOTHING`,
			ed, ident, it.id, packSlots[f.r.Intn(len(packSlots))], it.name, f.r.Intn(5), f.r.Intn(2) == 0)
	}
}

func (f *packFixture) compare(st *store.Store, editions []string, when string) {
	f.t.Helper()
	ctx := context.Background()
	for _, ed := range editions {
		var refT, refG []string
		var refItems []store.GearItem
		err := pgx.BeginTxFunc(ctx, f.d.Pool, pgx.TxOptions{IsoLevel: pgx.RepeatableRead}, func(tx pgx.Tx) error {
			_, tp, names, err := readTalentBuilds(ctx, tx, ed)
			if err != nil {
				return err
			}
			refT = canonTalents(talentPacked(tp, names))
			_, gp, err := readGearBuilds(ctx, tx, ed, false)
			if err != nil {
				return err
			}
			g := gearPacked(gp)
			refG, refItems = canonGear(g), g.Items
			return nil
		})
		if err != nil {
			f.t.Fatal(err)
		}
		gotT, err := st.TalentPage(ctx, ed)
		if errors.Is(err, store.ErrNotFound) {
			gotT, err = &store.TalentPacked{}, nil
		}
		if err != nil {
			f.t.Fatal(err)
		}
		gotG, err := st.GearPage(ctx, ed)
		if errors.Is(err, store.ErrNotFound) {
			gotG, err = &store.GearPacked{}, nil
		}
		if err != nil {
			f.t.Fatal(err)
		}
		if a, b := strings.Join(refT, "\n"), strings.Join(canonTalents(gotT), "\n"); a != b {
			f.t.Fatalf("%s %s talents differ\nfull build:\n%s\nfold:\n%s", when, ed, a, b)
		}
		if a, b := strings.Join(refG, "\n"), strings.Join(canonGear(gotG), "\n"); a != b {
			f.t.Fatalf("%s %s gear differs\nfull build:\n%s\nfold:\n%s", when, ed, a, b)
		}
		if fmt.Sprint(refItems) != fmt.Sprint(gotG.Items) {
			f.t.Fatalf("%s %s items differ\n%v\n%v", when, ed, refItems, gotG.Items)
		}
	}
}

func talentPacked(p talentPack, names []string) *store.TalentPacked {
	out := &store.TalentPacked{Values: p.values.vals, Names: names}
	out.Sources = map[string]int64{"inspect": p.inspect, "armory": p.armory}
	for _, r := range p.rows {
		out.Rows = append(out.Rows, store.TalentRow{Refs: r.refs, Hybrid: r.hybrid, Talents: r.talents})
	}
	return out
}

func gearPacked(p *gearPack) *store.GearPacked {
	out := &store.GearPacked{Values: p.values.vals}
	out.Sources = map[string]int64{"inspect": p.inspect, "armory": p.armory}
	for _, it := range p.items {
		out.Items = append(out.Items, store.GearItem{ID: int64(it.id), Name: it.name, Quality: it.quality})
	}
	for _, r := range p.rows {
		out.Rows = append(out.Rows, store.GearRow{Refs: r.refs, Slots: r.slots, Items: r.items, Enchants: r.enchants})
	}
	return out
}

func canonVal(values map[string][]string, field string, refs []int32, i int) string {
	if i >= len(refs) || refs[i] < 0 || int(refs[i]) >= len(values[field]) {
		return "-"
	}
	return values[field][refs[i]]
}

func canonTalents(p *store.TalentPacked) []string {
	out := []string{fmt.Sprintf("inspect=%d armory=%d", p.Sources["inspect"], p.Sources["armory"])}
	for _, r := range p.Rows {
		var ts []string
		for _, t := range r.Talents {
			ts = append(ts, fmt.Sprintf("#%d:%s", t, p.Names[t]))
		}
		out = append(out, fmt.Sprintf("%s|%s|%s|%s|%s|%v|%s", canonVal(p.Values, "classFile", r.Refs, 0), canonVal(p.Values, "race", r.Refs, 1),
			canonVal(p.Values, "faction", r.Refs, 3), canonVal(p.Values, "classification", r.Refs, 4), canonVal(p.Values, "provenance", r.Refs, 5),
			r.Hybrid, strings.Join(ts, ",")))
	}
	return out
}

func canonGear(p *store.GearPacked) []string {
	out := []string{fmt.Sprintf("inspect=%d armory=%d", p.Sources["inspect"], p.Sources["armory"])}
	for _, r := range p.Rows {
		var gs []string
		for i, s := range r.Slots {
			it := p.Items[r.Items[i]]
			gs = append(gs, fmt.Sprintf("%d:#%d:%d:%s:%d:%d", s, r.Items[i], it.ID, it.Name, it.Quality, r.Enchants[i]))
		}
		out = append(out, fmt.Sprintf("%s|%s|%s|%s", canonVal(p.Values, "classFile", r.Refs, 0), canonVal(p.Values, "race", r.Refs, 1),
			canonVal(p.Values, "faction", r.Refs, 3), strings.Join(gs, ",")))
	}
	return out
}

func TestPackFoldIdleNoWritesAndTargetedInvalidation(t *testing.T) {
	armoryPackLimit, inspectPackLimit = 3, 3
	t.Cleanup(func() { armoryPackLimit, inspectPackLimit = 20000, 10000 })
	d := testkit.New(t)
	ctx := context.Background()
	f := &packFixture{t: t, d: d, r: rand.New(rand.NewSource(42)), base: time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)}
	f.setup()
	f.exec(`INSERT INTO wc_serve.profile_seen (edition, key, class_file, race, tree, bucket, provenance, level,
		talent_node, talent_name, talent_icon, talent_branch, talent_rank, talent_max, point_tree, point_spent)
		VALUES ('classic', '1', 'WARRIOR', 'Human', 'Arms', 'arms', 'armory', 60, '{1}', '{Mortal Strike}', '{i}', '{Arms}', '{1}', '{1}', '{Arms}', '{31}')`)
	f.exec(`INSERT INTO wc.serve_item_applied (edition, identity, item_id, slot, name, quality, class_file, race, faction, level, enchanted)
		VALUES ('classic', '1', 19019, 'MAIN_HAND', 'Thunderfury', 4, 'WARRIOR', 'Human', 'Alliance', 60, true)`)
	if _, err := foldPack(ctx, d.Pool); err != nil {
		t.Fatal(err)
	}
	f.exec(`UPDATE wc.serve_pack_state SET published = true`)
	f.exec(`DELETE FROM wc.page_invalidation`)

	// 1. Idle run: 0 writes, 0 invalidations.
	wrote, err := foldPack(ctx, d.Pool)
	if err != nil {
		t.Fatal(err)
	}
	if wrote != 0 {
		t.Fatalf("idle fold wrote %d rows, want 0", wrote)
	}
	var inv int
	if err := d.Pool.QueryRow(ctx, `SELECT count(*) FROM wc.page_invalidation`).Scan(&inv); err != nil || inv != 0 {
		t.Fatalf("idle fold emitted %d invalidations (%v), want 0", inv, err)
	}

	// 2. Non-page column update on character_armory_profiles logs nothing.
	f.exec(`UPDATE marketlens_import.character_armory_profiles SET fetched_at = now() + interval '1 hour' WHERE source_game = 'retail'`)
	var pending int
	if err := d.Pool.QueryRow(ctx, `SELECT count(*) FROM wc.serve_pack_change`).Scan(&pending); err != nil || pending != 0 {
		t.Fatalf("non-page profile update logged %d changes (%v), want 0", pending, err)
	}

	// 3. Out-of-window Armory character update writes 0 rows and emits 0 invalidations.
	f.exec(`INSERT INTO marketlens_import.character_armory_profiles
		(source_game, public_id, region, character_id, realm_name, realm_slug, name, name_slug,
		 fetched_at, profile_json, class_id, race_name, faction, level, last_login_at)
		VALUES ('retail', 'pub999999999', 'us', 999999, 'Area 52', 'area-52', 'OldChar', 'oldchar',
		 now(), '{}', 2, 'Human', 'Alliance', 80, '2020-01-01T00:00:00Z')`)
	wrote, err = foldPack(ctx, d.Pool)
	if err != nil {
		t.Fatal(err)
	}
	if wrote != 0 {
		t.Fatalf("out-of-window update wrote %d rows, want 0", wrote)
	}
	if err := d.Pool.QueryRow(ctx, `SELECT count(*) FROM wc.page_invalidation`).Scan(&inv); err != nil || inv != 0 {
		t.Fatalf("out-of-window update emitted %d invalidations (%v), want 0", inv, err)
	}

	// 4. Talent-only change invalidates ONLY skin:talents:classic, not skin:gear:classic.
	f.exec(`UPDATE wc_serve.profile_seen SET tree = 'Fury', bucket = 'fury' WHERE edition = 'classic' AND key = '1'`)
	wrote, err = foldPack(ctx, d.Pool)
	if err != nil {
		t.Fatal(err)
	}
	if wrote != 1 {
		t.Fatalf("talent-only change wrote %d rows, want 1", wrote)
	}
	rows, err := d.Pool.Query(ctx, `SELECT key FROM wc.page_invalidation ORDER BY key`)
	if err != nil {
		t.Fatal(err)
	}
	gotInv, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	if len(gotInv) != 1 || gotInv[0] != "skin:talents:classic" {
		t.Fatalf("talent-only invalidations = %v, want [skin:talents:classic]", gotInv)
	}
	f.exec(`DELETE FROM wc.page_invalidation`)

	// 5. Gear-only change invalidates ONLY skin:gear:classic, not skin:talents:classic.
	f.exec(`UPDATE wc.serve_item_applied SET enchanted = false WHERE edition = 'classic' AND identity = '1'`)
	wrote, err = foldPack(ctx, d.Pool)
	if err != nil {
		t.Fatal(err)
	}
	if wrote != 1 {
		t.Fatalf("gear-only change wrote %d rows, want 1", wrote)
	}
	rows, err = d.Pool.Query(ctx, `SELECT key FROM wc.page_invalidation ORDER BY key`)
	if err != nil {
		t.Fatal(err)
	}
	gotInv, err = pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	if len(gotInv) != 1 || gotInv[0] != "skin:gear:classic" {
		t.Fatalf("gear-only invalidations = %v, want [skin:gear:classic]", gotInv)
	}
}

func TestPackFoldBackfillTriggerAlone(t *testing.T) {
	armoryPackLimit, inspectPackLimit = 5, 5
	t.Cleanup(func() { armoryPackLimit, inspectPackLimit = 20000, 10000 })
	d := testkit.New(t)
	ctx := context.Background()
	st, err := store.Open(ctx, d.URL, "")
	if err != nil {
		t.Fatal(err)
	}
	f := &packFixture{t: t, d: d, r: rand.New(rand.NewSource(99)), base: time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)}
	f.setup()
	f.exec(`INSERT INTO wc.serve_item_backfill (edition, last_id, done) VALUES ('retail', 100, false)`)
	f.exec(`INSERT INTO wc_serve.profile_seen (edition, key, class_file, race, tree, bucket, provenance, level,
		talent_node, talent_name, talent_icon, talent_branch, talent_rank, talent_max, point_tree, point_spent)
		VALUES ('retail', '900', 'PALADIN', 'Human', 'Holy', 'holy', 'armory', 80, '{1}', '{Holy Shock}', '{i}', '{Holy}', '{1}', '{1}', '{Holy}', '{1}')`)
	f.exec(`INSERT INTO wc.serve_item_applied (edition, identity, item_id, slot, name, quality, class_file, race, faction, level, enchanted)
		VALUES ('retail', '900', 19019, 'MAIN_HAND', 'Thunderfury', 4, 'PALADIN', 'Human', 'Alliance', 80, false)`)
	if _, err := foldPack(ctx, d.Pool); err != nil {
		t.Fatal(err)
	}
	f.exec(`UPDATE wc.serve_pack_state SET published = true`)
	f.compare(st, []string{"retail"}, "before backfill done")

	// Flip ONLY wc.serve_item_backfill.done = true with no other writes.
	f.exec(`UPDATE wc.serve_item_backfill SET done = true WHERE edition = 'retail'`)
	if _, err := foldPack(ctx, d.Pool); err != nil {
		t.Fatal(err)
	}
	var modes int
	if err := d.Pool.QueryRow(ctx, `SELECT count(*) FROM wc.serve_pack_state WHERE source_game = 'retail' AND mode IN ('seen', 'applied')`).Scan(&modes); err != nil || modes != 2 {
		t.Fatalf("retail modes after backfill trigger alone = %d (%v), want 2", modes, err)
	}
	f.compare(st, []string{"retail"}, "after backfill done")
}

func TestPackFoldPartialBootstrapResumeAndConcurrentArmory(t *testing.T) {
	armoryPackLimit, inspectPackLimit = 5, 5
	packBootstrapBatch, packInspectBatch = 2, 2
	t.Cleanup(func() {
		armoryPackLimit, inspectPackLimit = 20000, 10000
		packBootstrapBatch, packInspectBatch = 500, 1000
	})
	d := testkit.New(t)
	ctx := context.Background()
	st, err := store.Open(ctx, d.URL, "")
	if err != nil {
		t.Fatal(err)
	}
	f := &packFixture{t: t, d: d, r: rand.New(rand.NewSource(77)), base: time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)}
	f.setup()

	// Advance 'retail' bootstrap by only 3 bounded steps (simulating crash/deferral mid-edition).
	for i := 0; i < 3; i++ {
		if err := pgx.BeginFunc(ctx, d.Pool, func(tx pgx.Tx) error {
			_, _, err := bootstrapPackStep(ctx, tx, "retail")
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}
	var phase string
	if err := d.Pool.QueryRow(ctx, `SELECT phase FROM wc.serve_pack_bootstrap_cursor WHERE edition = 'retail'`).Scan(&phase); err != nil {
		t.Fatalf("expected active cursor for retail mid-bootstrap: %v", err)
	}

	// Concurrent Armory write arrives while retail bootstrap is mid-flight:
	// a brand-new character with the newest login must enter the top-5 window.
	f.exec(`INSERT INTO marketlens_import.character_armory_profiles
		(source_game, public_id, region, character_id, realm_name, realm_slug, name, name_slug,
		 fetched_at, profile_json, class_id, race_name, faction, level, last_login_at)
		VALUES ('retail', 'pub888888888', 'us', 888888, 'Area 52', 'area-52', 'ConcurrentHero', 'concurrenthero',
		 now(), '{}', 2, 'Human', 'Alliance', 80, '2026-12-31T00:00:00Z')`)
	f.exec(`INSERT INTO marketlens_import.character_armory_builds
		(source_game, region, character_id, snapshot_at, active_spec_id, has_spec, has_loadout,
		 trees, entries, refs, ranks, default_points, descriptions)
		VALUES ('retail', 'us', 888888, '2026-12-31T00:00:00Z', 65, true, false, '{}', '{}', '{}', '{}', '{}', '{}')`)
	f.exec(`INSERT INTO marketlens_import.character_armory_gear (source_game, region, character_id, ord, slot_type, item_id, variant_id, ilvl, enchants)
		SELECT 'retail', 'us', 888888, 0, 'MAIN_HAND', item_id, variant_id, 80, '{}' FROM marketlens_import.armory_item_variants WHERE variant_key = 'v0'`)

	// Resume bootstrap + drain concurrent changes.
	for i := 0; i < 10; i++ {
		if _, err := foldPack(ctx, d.Pool); err != nil {
			t.Fatal(err)
		}
		var bootDone bool
		var left int
		if err := d.Pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM wc.serve_pack_bootstrap WHERE name = 'initial'), (SELECT count(*) FROM wc.serve_pack_change)`).Scan(&bootDone, &left); err != nil {
			t.Fatal(err)
		}
		if bootDone && left == 0 {
			break
		}
	}
	f.exec(`UPDATE wc.serve_pack_state SET published = true`)
	f.compare(st, []string{"forever", "retail"}, "after mid-bootstrap resume and concurrent armory write")
}

func TestPackFoldLifecyclePublishRetireRollbackAndIndexPlan(t *testing.T) {
	d := testkit.New(t)
	ctx := context.Background()
	f := &packFixture{t: t, d: d, r: rand.New(rand.NewSource(11)), base: time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)}
	f.setup()

	// 1. After 3013 alone, serve_pack_pages MUST still be enabled.
	var packPagesEnabled bool
	if err := d.Pool.QueryRow(ctx, `SELECT enabled FROM wc.job WHERE name = 'serve_pack_pages'`).Scan(&packPagesEnabled); err != nil || !packPagesEnabled {
		t.Fatalf("serve_pack_pages enabled after 3013 = %v (%v), want true (must not disable before bootstrap+publish)", packPagesEnabled, err)
	}

	// 2. publish-serve-pack.sql MUST refuse before bootstrap finishes.
	publishSQL, err := os.ReadFile(filepath.Join("..", "..", "..", "deploy", "publish-serve-pack.sql"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := d.Pool.Exec(ctx, string(publishSQL)); err == nil {
		t.Fatal("publish-serve-pack.sql succeeded before bootstrap completed")
	}

	// 3. Complete bootstrap, publish, and retire serve_pack_pages.
	if _, err := foldPack(ctx, d.Pool); err != nil {
		t.Fatal(err)
	}
	retireSQL, err := os.ReadFile(filepath.Join("..", "..", "..", "deploy", "retire-serve-pack-pages.sql"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := d.Pool.Exec(ctx, string(retireSQL)); err == nil {
		t.Fatal("retire-serve-pack-pages.sql succeeded before publication")
	}
	if _, err := d.Pool.Exec(ctx, string(publishSQL)); err != nil {
		t.Fatalf("publish-serve-pack.sql failed: %v", err)
	}
	if _, err := d.Pool.Exec(ctx, string(retireSQL)); err != nil {
		t.Fatalf("retire-serve-pack-pages.sql failed: %v", err)
	}
	if err := d.Pool.QueryRow(ctx, `SELECT enabled FROM wc.job WHERE name = 'serve_pack_pages'`).Scan(&packPagesEnabled); err != nil || packPagesEnabled {
		t.Fatalf("serve_pack_pages enabled after retire = %v (%v), want false", packPagesEnabled, err)
	}

	// 4. Rollback restores serve_pack_pages + triggers and 3013 reapplies cleanly.
	rollbackSQL, err := os.ReadFile(filepath.Join("..", "..", "..", "deploy", "rollback-serve-pack.sql"))
	if err != nil {
		t.Fatal(err)
	}
	migSQL, err := os.ReadFile(filepath.Join("..", "..", "..", "db", "migrations", "3013_serve_pack_incremental.sql"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := d.Pool.Exec(ctx, string(rollbackSQL)); err != nil {
		t.Fatalf("rollback-serve-pack.sql failed: %v", err)
	}
	if err := d.Pool.QueryRow(ctx, `SELECT enabled FROM wc.job WHERE name = 'serve_pack_pages'`).Scan(&packPagesEnabled); err != nil || !packPagesEnabled {
		t.Fatalf("serve_pack_pages enabled after rollback = %v (%v), want true", packPagesEnabled, err)
	}
	var foldExists bool
	if err := d.Pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM wc.job WHERE name = 'serve_pack_fold')`).Scan(&foldExists); err != nil || foldExists {
		t.Fatalf("serve_pack_fold still exists after rollback (%v)", err)
	}
	if _, err := d.Pool.Exec(ctx, string(migSQL)); err != nil {
		t.Fatalf("re-applying 3013 failed: %v", err)
	}
	if err := d.Pool.QueryRow(ctx, `SELECT enabled FROM wc.job WHERE name = 'serve_pack_pages'`).Scan(&packPagesEnabled); err != nil || !packPagesEnabled {
		t.Fatalf("serve_pack_pages enabled after re-applying 3013 = %v (%v), want true", packPagesEnabled, err)
	}

	// 5. Verify wc.serve_pack_row read query uses serve_pack_row_order with no Sort node.
	var planLines []string
	err = pgx.BeginFunc(ctx, d.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `SET LOCAL enable_seqscan = off`); err != nil {
			return err
		}
		rows, err := tx.Query(ctx, `EXPLAIN SELECT armory, refs, hybrid, talents FROM wc.serve_pack_row
			WHERE source_game = 'retail' AND page = 'talents' ORDER BY part, ord`)
		if err != nil {
			return err
		}
		planLines, err = pgx.CollectRows(rows, pgx.RowTo[string])
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	plan := strings.Join(planLines, "\n")
	if !strings.Contains(plan, "serve_pack_row_order") || strings.Contains(plan, "Sort") {
		t.Fatalf("unexpected plan (expected index scan on serve_pack_row_order with no Sort):\n%s", plan)
	}
}
