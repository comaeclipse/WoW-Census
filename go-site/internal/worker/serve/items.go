package serve

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"wowcensus.io/go-site/internal/worker/feed"
)

// Item wearer counters. serve_item_applied is the equipped set last applied for
// an identity. Wear, split and slot totals are aggregates of that table, so a
// replayed emit applies a zero difference.

const wearBatch = 400

type worn struct {
	itemID               int
	slot, name           string
	quality              int
	class, race, faction string
	level                int
	enchanted            bool
}

func (w worn) sig() string {
	return fmt.Sprintf("%d\t%s\t%s\t%d\t%s\t%s\t%s\t%d\t%t",
		w.itemID, w.slot, w.name, w.quality, w.class, w.race, w.faction, w.level, w.enchanted)
}

func applyWorn(ctx context.Context, tx pgx.Tx, items []feed.Item) error {
	sort.Slice(items, func(i, j int) bool {
		if items[i].Edition != items[j].Edition {
			return items[i].Edition < items[j].Edition
		}
		return items[i].Key < items[j].Key
	})
	// Shared rows are taken once per transaction, in one global order: each
	// character's advisory lock (sorted keys), then each touched item's lock
	// and totals (sorted ids), then slot counts (sorted). Two batches that
	// share items can then never wait on each other in a cycle, and an item's
	// totals are computed only after its lock is held, so no update is lost.
	var keys []string
	seen := map[string]bool{}
	touched := map[string]map[int]*itemDelta{}
	slots := map[string]map[string]int{}
	for _, it := range items {
		if it.Kind != ArmoryKind || it.Edition == "" || it.Key == "" {
			continue
		}
		id := it.Edition + "\n" + it.Key
		if seen[id] {
			continue
		}
		seen[id] = true
		if touched[it.Edition] == nil {
			touched[it.Edition] = map[int]*itemDelta{}
			slots[it.Edition] = map[string]int{}
		}
		got, err := applyOneWorn(ctx, tx, it.Edition, it.Key, touched[it.Edition], slots[it.Edition])
		if err != nil {
			return err
		}
		keys = append(keys, got...)
	}
	editions := make([]string, 0, len(touched))
	for e := range touched {
		editions = append(editions, e)
	}
	sort.Strings(editions)
	for _, e := range editions {
		got, err := flushWorn(ctx, tx, e, touched[e], slots[e])
		if err != nil {
			return err
		}
		keys = append(keys, got...)
	}
	return feed.Invalidate(ctx, tx, "page", keys)
}

// applyOneWorn replaces one character's applied equipment and records which
// items and slots changed; flushWorn applies those to the shared totals.
func applyOneWorn(ctx context.Context, tx pgx.Tx, edition, key string, touched map[int]*itemDelta, slots map[string]int) ([]string, error) {
	ident, err := identityID(key)
	if err != nil {
		return nil, err
	}
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1, 0))`, edition+"\n"+key); err != nil {
		return nil, err
	}
	old, err := lockedWorn(ctx, tx, edition, key)
	if err != nil {
		return nil, err
	}
	cur, publicID, err := currentWorn(ctx, tx, edition, ident)
	if err != nil {
		return nil, err
	}
	if sameWorn(old, cur) {
		return nil, nil
	}
	if _, err := tx.Exec(ctx, `DELETE FROM wc.serve_item_applied WHERE edition = $1 AND identity = $2`, edition, key); err != nil {
		return nil, err
	}
	for _, w := range cur {
		if _, err := tx.Exec(ctx, `INSERT INTO wc.serve_item_applied
			(edition, identity, item_id, slot, name, quality, class_file, race, faction, level, enchanted)
			VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11)`,
			edition, key, w.itemID, w.slot, w.name, w.quality, w.class, w.race, w.faction, w.level, w.enchanted); err != nil {
			return nil, err
		}
	}
	for _, w := range old {
		deltaOf(touched, w.itemID).add(w, -1)
	}
	for _, w := range cur {
		deltaOf(touched, w.itemID).add(w, 1)
	}
	oldSlots, curSlots := slotSet(old), slotSet(cur)
	for slot := range oldSlots {
		if _, ok := curSlots[slot]; !ok {
			slots[slot]--
		}
	}
	for slot := range curSlots {
		if _, ok := oldSlots[slot]; !ok {
			slots[slot]++
		}
	}
	if publicID != "" {
		return []string{"armory-char:" + edition + ":" + publicID}, nil
	}
	return nil, nil
}

// flushWorn applies every touched item's net change in id order (the item's
// wear row is its lock), then the net slot changes in slot order.
func flushWorn(ctx context.Context, tx pgx.Tx, edition string, touched map[int]*itemDelta, slots map[string]int) ([]string, error) {
	ids := make([]int, 0, len(touched))
	for id := range touched {
		ids = append(ids, id)
	}
	sort.Ints(ids)
	keys := make([]string, 0, len(ids))
	for _, id := range ids {
		if touched[id].zero() {
			continue
		}
		if err := applyItemDelta(ctx, tx, edition, id, touched[id]); err != nil {
			return nil, err
		}
		keys = append(keys, fmt.Sprintf("skin:itempage:%s:%d", edition, id))
	}
	names := make([]string, 0, len(slots))
	for slot, d := range slots {
		if d != 0 {
			names = append(names, slot)
		}
	}
	sort.Strings(names)
	for _, slot := range names {
		if err := addSlot(ctx, tx, edition, slot, slots[slot]); err != nil {
			return nil, err
		}
	}
	if len(names) > 0 {
		if _, err := tx.Exec(ctx, `DELETE FROM wc.serve_item_slot_n WHERE edition = $1 AND n <= 0`, edition); err != nil {
			return nil, err
		}
	}
	return keys, nil
}

func sameWorn(a, b []worn) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i].sig() != b[i].sig() {
			return false
		}
	}
	return true
}

func slotSet(rows []worn) map[string]struct{} {
	out := map[string]struct{}{}
	for _, w := range rows {
		if w.slot != "" {
			out[w.slot] = struct{}{}
		}
	}
	return out
}

func lockedWorn(ctx context.Context, tx pgx.Tx, edition, key string) ([]worn, error) {
	rows, err := tx.Query(ctx, `SELECT item_id, slot, name, quality, class_file, race, faction, level, enchanted
		FROM wc.serve_item_applied WHERE edition = $1 AND identity = $2 ORDER BY item_id FOR UPDATE`, edition, key)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []worn
	for rows.Next() {
		var w worn
		if err := rows.Scan(&w.itemID, &w.slot, &w.name, &w.quality, &w.class, &w.race, &w.faction, &w.level, &w.enchanted); err != nil {
			return nil, err
		}
		out = append(out, w)
	}
	return out, rows.Err()
}

func currentWorn(ctx context.Context, tx pgx.Tx, edition string, ident int64) ([]worn, string, error) {
	var publicID string
	var classID, level *int
	var race, faction *string
	var err error
	if edition == "forever" {
		var pub *string
		err = tx.QueryRow(ctx, `SELECT public_id, class_id, race_name, faction, level
			FROM marketlens_import.forever_armory_profiles
			WHERE identity_id = $1
			ORDER BY region COLLATE "C", character_id
			LIMIT 1`, ident).Scan(&pub, &classID, &race, &faction, &level)
		if pub != nil {
			publicID = strings.TrimSpace(*pub)
		}
	} else {
		err = tx.QueryRow(ctx, `SELECT public_id, class_id, race_name, faction, level
			FROM marketlens_import.character_armory_profiles
			WHERE source_game = $1 AND identity_id = $2
			ORDER BY region COLLATE "C", character_id
			LIMIT 1`, edition, ident).Scan(&publicID, &classID, &race, &faction, &level)
		publicID = strings.TrimSpace(publicID)
	}
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, "", nil
	}
	if err != nil {
		if missingRelation(err) {
			return nil, "", nil
		}
		return nil, "", err
	}
	q := `SELECT g.item_id, coalesce(nullif(g.slot_type, ''), nullif(g.slot_name, ''), ''),
			coalesce(v.name, ''), coalesce(v.quality, ''), coalesce(cardinality(g.enchants), 0) > 0
		FROM marketlens_import.character_armory_profiles p
		JOIN marketlens_import.character_armory_gear g
		  ON g.source_game = p.source_game AND g.region = p.region AND g.character_id = p.character_id
		LEFT JOIN marketlens_import.armory_item_variants v ON v.variant_id = g.variant_id
		WHERE p.source_game = $1 AND p.identity_id = $2
		  AND p.region = (SELECT region FROM marketlens_import.character_armory_profiles
			WHERE source_game = $1 AND identity_id = $2 ORDER BY region COLLATE "C", character_id LIMIT 1)
		  AND p.character_id = (SELECT character_id FROM marketlens_import.character_armory_profiles
			WHERE source_game = $1 AND identity_id = $2 ORDER BY region COLLATE "C", character_id LIMIT 1)
		ORDER BY g.item_id, g.ord`
	args := []any{edition, ident}
	if edition == "forever" {
		q = `SELECT g.item_id, coalesce(nullif(g.slot_type, ''), nullif(g.slot_name, ''), ''),
				coalesce(v.name, ''), coalesce(v.quality, ''), coalesce(cardinality(g.enchants), 0) > 0
			FROM marketlens_import.forever_armory_profiles p
			JOIN marketlens_import.forever_armory_gear g USING (region, character_id)
			LEFT JOIN marketlens_import.forever_armory_item_variants v ON v.variant_id = g.variant_id
			WHERE p.identity_id = $1
			  AND (p.region, p.character_id) = (
				SELECT region, character_id FROM marketlens_import.forever_armory_profiles
				WHERE identity_id = $1 ORDER BY region COLLATE "C", character_id LIMIT 1)
			ORDER BY g.item_id, g.ord`
		args = []any{ident}
	}
	rows, err := tx.Query(ctx, q, args...)
	if err != nil {
		if missingRelation(err) {
			return nil, publicID, nil
		}
		return nil, "", err
	}
	defer rows.Close()
	cf := classOf(classID)
	rc, fac := textOf(race), textOf(faction)
	lv := intOf(level)
	seen := map[int]bool{}
	var out []worn
	for rows.Next() {
		var id int
		var slot, name, quality string
		var ench bool
		if err := rows.Scan(&id, &slot, &name, &quality, &ench); err != nil {
			return nil, "", err
		}
		if id == 0 || seen[id] {
			continue
		}
		seen[id] = true
		if name == "" {
			name = "item:" + strconv.Itoa(id)
		}
		out = append(out, worn{itemID: id, slot: slot, name: name, quality: qualityOf(quality),
			class: cf, race: rc, faction: fac, level: lv, enchanted: ench})
	}
	return out, publicID, rows.Err()
}

func qualityOf(s string) int {
	if n, err := strconv.Atoi(strings.TrimSpace(s)); err == nil {
		return n
	}
	switch strings.ToUpper(strings.TrimSpace(s)) {
	case "POOR":
		return 0
	case "COMMON":
		return 1
	case "UNCOMMON":
		return 2
	case "RARE":
		return 3
	case "EPIC":
		return 4
	case "LEGENDARY":
		return 5
	case "ARTIFACT":
		return 6
	case "HEIRLOOM":
		return 7
	default:
		return 1
	}
}

// itemDelta is one item's net change within a transaction: -1 for each row a
// character no longer wears, +1 for each row it now wears.
type itemDelta struct {
	players, enchanted int
	levelSum           int64
	tally              map[tallyKey]int
	split              map[[2]string]int
}

type tallyKey struct {
	kind, label string
	quality     int
}

func deltaOf(m map[int]*itemDelta, id int) *itemDelta {
	d := m[id]
	if d == nil {
		d = &itemDelta{tally: map[tallyKey]int{}, split: map[[2]string]int{}}
		m[id] = d
	}
	return d
}

func (d *itemDelta) add(w worn, sign int) {
	d.players += sign
	if w.enchanted {
		d.enchanted += sign
	}
	d.levelSum += int64(sign * w.level)
	d.tally[tallyKey{"level", strconv.Itoa(w.level), 0}] += sign
	if w.slot != "" {
		d.tally[tallyKey{"slot", w.slot, 0}] += sign
	}
	if w.name != "" {
		d.tally[tallyKey{"name", w.name, w.quality}] += sign
	}
	for _, kl := range [][2]string{{"class", w.class}, {"race", w.race}, {"faction", w.faction}} {
		if kl[1] != "" {
			d.split[kl] += sign
		}
	}
}

func (d *itemDelta) zero() bool {
	if d.players != 0 || d.enchanted != 0 || d.levelSum != 0 {
		return false
	}
	for _, n := range d.tally {
		if n != 0 {
			return false
		}
	}
	for _, n := range d.split {
		if n != 0 {
			return false
		}
	}
	return true
}

var classColor = map[string]string{
	"WARRIOR": "#C79C6E", "PALADIN": "#F58CBA", "HUNTER": "#ABD473", "ROGUE": "#FFF569", "PRIEST": "#FFFFFF",
	"DEATHKNIGHT": "#C41E3A", "SHAMAN": "#0070DE", "MAGE": "#69CCF0", "WARLOCK": "#9482C9", "MONK": "#00FF96",
	"DRUID": "#FF7D0A", "DEMONHUNTER": "#A330C9", "EVOKER": "#33937F",
}

// applyItemDelta adds one item's net change to its wear row, tallies and
// splits, then reads the level range, slot and name back from the tallies. The
// cost depends on the change, not on how many characters wear the item.
func applyItemDelta(ctx context.Context, tx pgx.Tx, edition string, itemID int, d *itemDelta) error {
	// The wear row is written first: its row lock holds back any other
	// transaction touching this item until commit, so the tallies read below
	// include every committed change and no lock-table slot is used.
	var players int
	err := tx.QueryRow(ctx, `INSERT INTO wc.serve_item_wear
		(edition, item_id, name, quality, players, inspected, enchanted, slot, level_min, level_max, level_sum)
		VALUES ($1,$2,'',0,$3,$3,$4,'',NULL,NULL,$5)
		ON CONFLICT (edition, item_id) DO UPDATE SET
		  players = wc.serve_item_wear.players + EXCLUDED.players,
		  inspected = wc.serve_item_wear.players + EXCLUDED.players,
		  enchanted = wc.serve_item_wear.enchanted + EXCLUDED.enchanted,
		  level_sum = wc.serve_item_wear.level_sum + EXCLUDED.level_sum
		RETURNING players`, edition, itemID, d.players, d.enchanted, d.levelSum).Scan(&players)
	if err != nil {
		return err
	}
	tk := make([]tallyKey, 0, len(d.tally))
	for k, n := range d.tally {
		if n != 0 {
			tk = append(tk, k)
		}
	}
	sort.Slice(tk, func(i, j int) bool {
		if tk[i].kind != tk[j].kind {
			return tk[i].kind < tk[j].kind
		}
		return tk[i].label < tk[j].label
	})
	for _, k := range tk {
		if _, err := tx.Exec(ctx, `INSERT INTO wc.serve_item_tally (edition, item_id, kind, label, quality, n)
			VALUES ($1,$2,$3,$4,$5,$6)
			ON CONFLICT (edition, item_id, kind, label) DO UPDATE SET n = wc.serve_item_tally.n + EXCLUDED.n,
			  quality = CASE WHEN EXCLUDED.n > 0 THEN EXCLUDED.quality ELSE wc.serve_item_tally.quality END`,
			edition, itemID, k.kind, k.label, k.quality, d.tally[k]); err != nil {
			return err
		}
	}
	sk := make([][2]string, 0, len(d.split))
	for k, n := range d.split {
		if n != 0 {
			sk = append(sk, k)
		}
	}
	sort.Slice(sk, func(i, j int) bool {
		if sk[i][0] != sk[j][0] {
			return sk[i][0] < sk[j][0]
		}
		return sk[i][1] < sk[j][1]
	})
	for _, k := range sk {
		var color *string
		if c, ok := classColor[k[1]]; ok && k[0] == "class" {
			color = &c
		}
		if _, err := tx.Exec(ctx, `INSERT INTO wc.serve_item_split (edition, item_id, kind, label, color, n)
			VALUES ($1,$2,$3,$4,$5,$6)
			ON CONFLICT (edition, item_id, kind, label) DO UPDATE SET n = wc.serve_item_split.n + EXCLUDED.n`,
			edition, itemID, k[0], k[1], color, d.split[k]); err != nil {
			return err
		}
	}
	if len(tk) > 0 {
		if _, err := tx.Exec(ctx, `DELETE FROM wc.serve_item_tally WHERE edition = $1 AND item_id = $2 AND n <= 0`, edition, itemID); err != nil {
			return err
		}
	}
	if len(sk) > 0 {
		if _, err := tx.Exec(ctx, `DELETE FROM wc.serve_item_split WHERE edition = $1 AND item_id = $2 AND n <= 0`, edition, itemID); err != nil {
			return err
		}
	}
	if players <= 0 {
		if _, err := tx.Exec(ctx, `DELETE FROM wc.serve_item_wear WHERE edition = $1 AND item_id = $2`, edition, itemID); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `DELETE FROM wc.serve_item_tally WHERE edition = $1 AND item_id = $2`, edition, itemID); err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `DELETE FROM wc.serve_item_split WHERE edition = $1 AND item_id = $2`, edition, itemID)
		return err
	}
	_, err = tx.Exec(ctx, `UPDATE wc.serve_item_wear w SET
		  level_min = l.lo, level_max = l.hi,
		  slot = coalesce((SELECT label FROM wc.serve_item_tally
		    WHERE edition = $1 AND item_id = $2 AND kind = 'slot' ORDER BY n DESC, label LIMIT 1), ''),
		  name = coalesce(nm.label, ''), quality = coalesce(nm.quality, 0)
		FROM (SELECT min(label::int) lo, max(label::int) hi FROM wc.serve_item_tally
		      WHERE edition = $1 AND item_id = $2 AND kind = 'level') l
		LEFT JOIN LATERAL (SELECT label, quality FROM wc.serve_item_tally
		      WHERE edition = $1 AND item_id = $2 AND kind = 'name' ORDER BY label LIMIT 1) nm ON true
		WHERE w.edition = $1 AND w.item_id = $2`, edition, itemID)
	return err
}

func addSlot(ctx context.Context, tx pgx.Tx, edition, slot string, d int) error {
	_, err := tx.Exec(ctx, `INSERT INTO wc.serve_item_slot_n (edition, slot, n) VALUES ($1,$2,$3)
		ON CONFLICT (edition, slot) DO UPDATE SET n = wc.serve_item_slot_n.n + EXCLUDED.n`, edition, slot, d)
	return err
}

func missingRelation(err error) bool {
	var pe *pgconn.PgError
	return errors.As(err, &pe) && (pe.Code == "42P01" || pe.Code == "42703")
}

// backfillWorn applies current equipment for profiles the feed has not folded
// in yet. Each pass is one transaction of wearBatch identities. A finished
// edition is marked done; later equips arrive as armory_profile emits.
func backfillWorn(ctx context.Context, pool *pgxpool.Pool) (int64, error) {
	var edition string
	var last int64
	err := pool.QueryRow(ctx, backfillEditionSQL).Scan(&edition, &last)
	if errors.Is(err, pgx.ErrNoRows) || missingRelation(err) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	q := `SELECT identity_id FROM marketlens_import.character_armory_profiles
		WHERE source_game = $1 AND identity_id IS NOT NULL AND identity_id > $2
		GROUP BY identity_id ORDER BY identity_id LIMIT $3`
	args := []any{edition, last, wearBatch * 5}
	if edition == "forever" {
		q = `SELECT identity_id FROM marketlens_import.forever_armory_profiles
			WHERE identity_id IS NOT NULL AND identity_id > $1
			GROUP BY identity_id ORDER BY identity_id LIMIT $2`
		args = []any{last, wearBatch * 5}
	}
	rows, err := pool.Query(ctx, q, args...)
	if err != nil {
		if missingRelation(err) {
			return 0, nil
		}
		return 0, err
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[int64])
	if err != nil {
		return 0, err
	}
	if len(ids) == 0 {
		_, err = pool.Exec(ctx, `INSERT INTO wc.serve_item_backfill (edition, last_id, done) VALUES ($1,$2,true)
			ON CONFLICT (edition) DO UPDATE SET done = true`, edition, last)
		return 0, err
	}
	var done int64
	for start := 0; start < len(ids); start += wearBatch {
		end := start + wearBatch
		if end > len(ids) {
			end = len(ids)
		}
		chunk := ids[start:end]
		lastID := chunk[len(chunk)-1]
		finished := end == len(ids) && len(ids) < wearBatch*5
		err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
			items := make([]feed.Item, len(chunk))
			for i, id := range chunk {
				items[i] = feed.Item{Kind: ArmoryKind, Edition: edition, Key: strconv.FormatInt(id, 10)}
			}
			if err := applyWorn(ctx, tx, items); err != nil {
				return err
			}
			_, err := tx.Exec(ctx, `INSERT INTO wc.serve_item_backfill (edition, last_id, done) VALUES ($1,$2,$3)
				ON CONFLICT (edition) DO UPDATE SET last_id = EXCLUDED.last_id, done = EXCLUDED.done`,
				edition, lastID, finished)
			return err
		})
		if err != nil {
			return done, err
		}
		done += int64(len(chunk))
	}
	return done, nil
}

// Enumerate distinct source prefixes by indexed probes, not by scanning every
// profile again for each small backfill batch. This also discovers new editions.
const backfillEditionSQL = `WITH RECURSIVE sources(source_game) AS (
	 (SELECT source_game FROM marketlens_import.character_armory_profiles
	  WHERE identity_id IS NOT NULL ORDER BY source_game LIMIT 1)
	 UNION ALL
	 SELECT n.source_game FROM sources s CROSS JOIN LATERAL (
	  SELECT source_game FROM marketlens_import.character_armory_profiles
	  WHERE identity_id IS NOT NULL AND source_game>s.source_game
	  ORDER BY source_game LIMIT 1) n
	)
	SELECT p.source_game, coalesce(b.last_id, 0)
		FROM (
			SELECT source_game FROM sources
			UNION
			SELECT 'forever' WHERE EXISTS (
				SELECT 1 FROM marketlens_import.forever_armory_profiles WHERE identity_id IS NOT NULL)
		) p
		LEFT JOIN wc.serve_item_backfill b ON b.edition = p.source_game
		WHERE NOT coalesce(b.done, false)
		ORDER BY p.source_game
		LIMIT 1`
