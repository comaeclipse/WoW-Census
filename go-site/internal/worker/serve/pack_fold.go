package serve

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"wowcensus.io/go-site/internal/worker/feed"
	"wowcensus.io/go-site/internal/worker/sched"
)

// serve_pack_fold keeps the talent and gear pages (migration 3013). Statement
// triggers log changed source keys to wc.serve_pack_change; each round reads
// a bounded slice of the log and, per edition in one transaction, moves the
// windows and recomputes only the affected keys with the full build's
// readers. Rows and dictionary entries are written only where they differ.
// An edition with no state, or whose page mode must change, is rebuilt once
// from one snapshot (a bootstrap, admitted by the budget).

const (
	packReadLimit = 500              // change-log rows per round (keeps each tx well under 5 s)
	packBudget    = 40 * time.Second // no new round after this
)

// errPackRebuild signals that foldPackEdition rolled back so the edition can
// be rebuilt cleanly from a snapshot (no state yet, or a mode transition).
var errPackRebuild = errors.New("pack edition needs bootstrap")

var talentFields = []string{"classFile", "race", "", "faction", "classification", "provenance"}
var gearFields = []string{"classFile", "race", "", "faction"}

func foldPack(ctx context.Context, pool *pgxpool.Pool) (int64, error) {
	var n int64
	var bootDone bool
	if err := pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM wc.serve_pack_bootstrap WHERE name = 'initial')`).Scan(&bootDone); err != nil {
		return 0, err
	}
	if !bootDone {
		return bootstrapPackAll(ctx, pool)
	}
	deadline := time.Now().Add(packBudget)
	for time.Now().Before(deadline) {
		k, more, err := foldPackRound(ctx, pool)
		n += k
		if err != nil || !more {
			return n, err
		}
		if err := sched.Yield(ctx); err != nil {
			return n, err
		}
	}
	return n, nil
}

// bootstrapPackAll bootstraps every edition not yet in wc.serve_pack_state,
// yielding between editions on pressure or time budget so partial progress is
// durable and resumable across runs.
func bootstrapPackAll(ctx context.Context, pool *pgxpool.Pool) (int64, error) {
	eds, err := packEditions(ctx, pool)
	if err != nil {
		return 0, err
	}
	rows, err := pool.Query(ctx, `SELECT source_game FROM wc.serve_pack_state GROUP BY source_game HAVING count(*) = 2`)
	if err != nil {
		return 0, err
	}
	doneList, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return 0, err
	}
	done := make(map[string]bool, len(doneList))
	for _, ed := range doneList {
		done[ed] = true
	}
	var n int64
	deadline := time.Now().Add(packBudget)
	for _, ed := range eds {
		if done[ed] {
			continue
		}
		if n > 0 {
			if err := sched.Yield(ctx); err != nil {
				return n, err
			}
			if !time.Now().Before(deadline) {
				return n, nil
			}
		}
		k, err := bootstrapPackEdition(ctx, pool, ed)
		n += k
		if err != nil {
			return n, err
		}
	}
	if _, err := pool.Exec(ctx, `INSERT INTO wc.serve_pack_bootstrap (name) VALUES ('initial') ON CONFLICT DO NOTHING`); err != nil {
		return n, err
	}
	return n, nil
}

// packEditions is every edition with page input (the full build's list).
func packEditions(ctx context.Context, pool *pgxpool.Pool) ([]string, error) {
	rows, err := pool.Query(ctx, `SELECT edition FROM (
		SELECT edition FROM wc_serve.profile_seen
		UNION SELECT edition FROM wc.serve_item_applied
		UNION SELECT source_game FROM marketlens_import.character_armory_builds
		UNION SELECT source_game FROM marketlens_import.character_inspects
		UNION SELECT 'forever' WHERE EXISTS (SELECT 1 FROM marketlens_import.forever_armory_profiles)
	) e ORDER BY edition`)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

type packChange struct {
	id       int64
	src, key string
}

func foldPackRound(ctx context.Context, pool *pgxpool.Pool) (int64, bool, error) {
	rows, err := pool.Query(ctx, `SELECT id, src, edition, key FROM wc.serve_pack_change ORDER BY id LIMIT $1`, packReadLimit)
	if err != nil {
		return 0, false, err
	}
	byEd := map[string][]packChange{}
	read := 0
	for rows.Next() {
		var c packChange
		var ed string
		if err := rows.Scan(&c.id, &c.src, &ed, &c.key); err != nil {
			rows.Close()
			return 0, false, err
		}
		byEd[ed] = append(byEd[ed], c)
		read++
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return 0, false, err
	}
	eds := make([]string, 0, len(byEd))
	for ed := range byEd {
		eds = append(eds, ed)
	}
	sort.Strings(eds)
	var n int64
	for _, ed := range eds {
		var k int64
		err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
			var err error
			k, err = foldPackEdition(ctx, tx, ed, byEd[ed])
			return err
		})
		if errors.Is(err, errPackRebuild) {
			k, err = bootstrapPackEdition(ctx, pool, ed)
			n += k
			if err != nil {
				return n, false, err
			}
			continue
		}
		if err != nil {
			return n, false, fmt.Errorf("serve_pack_fold %s: %w", ed, err)
		}
		n += k
	}
	return n, read == packReadLimit, nil
}

type packState struct {
	talents, gear string
	ok            bool
}

func loadPackState(ctx context.Context, tx pgx.Tx, edition string) (packState, error) {
	var st packState
	rows, err := tx.Query(ctx, `SELECT page, mode FROM wc.serve_pack_state WHERE source_game = $1`, edition)
	if err != nil {
		return st, err
	}
	defer rows.Close()
	for rows.Next() {
		var page, mode string
		if err := rows.Scan(&page, &mode); err != nil {
			return st, err
		}
		if page == "talents" {
			st.talents = mode
		} else {
			st.gear = mode
		}
	}
	st.ok = st.talents != "" && st.gear != ""
	return st, rows.Err()
}

// foldPackEdition applies one edition's slice of the log. It returns
// errPackRebuild (rolling back the tx) when the edition needs a bootstrap
// instead (no state, or a mode change).
func foldPackEdition(ctx context.Context, tx pgx.Tx, edition string, changes []packChange) (int64, error) {
	st, err := loadPackState(ctx, tx, edition)
	if err != nil {
		return 0, err
	}
	if !st.ok {
		return 0, errPackRebuild
	}
	keys := map[string][]string{}
	ids := make([]int64, 0, len(changes))
	dup := map[string]bool{}
	for _, c := range changes {
		ids = append(ids, c.id)
		if !dup[c.src+"\x00"+c.key] {
			dup[c.src+"\x00"+c.key] = true
			keys[c.src] = append(keys[c.src], c.key)
		}
	}
	for _, ks := range keys {
		sort.Strings(ks)
	}
	change, err := packModeChange(ctx, tx, edition, st, keys)
	if err != nil {
		return 0, err
	}
	if change {
		return 0, errPackRebuild
	}
	var n int64
	pages := map[string]bool{}
	note := func(page string, k int64, err error) error {
		n += k
		if k > 0 {
			pages[page] = true
		}
		return err
	}
	if g := keys["inspect"]; len(g) > 0 {
		if err := refreshInspectRanks(ctx, tx, edition, g); err != nil {
			return n, err
		}
		aff, err := moveWindow(ctx, tx, edition, "inspect_gear", inspectPackLimit, g)
		if err != nil {
			return n, err
		}
		k, err := recomputeGear(ctx, tx, edition, 1, aff, "inspect_gear")
		if err := note("gear", k, err); err != nil {
			return n, err
		}
		if st.talents == modeRaw {
			aff, err := moveWindow(ctx, tx, edition, "inspect_all", inspectPackLimit, g)
			if err != nil {
				return n, err
			}
			k, err := recomputeTalents(ctx, tx, edition, 1, aff, "inspect_all")
			if err := note("talents", k, err); err != nil {
				return n, err
			}
		}
	}
	if a := keys["armory"]; len(a) > 0 && (st.talents == modeRaw || st.gear == modeArmory) {
		aff, err := moveWindow(ctx, tx, edition, "armory", armoryPackLimit, a)
		if err != nil {
			return n, err
		}
		if st.talents == modeRaw {
			k, err := recomputeTalents(ctx, tx, edition, 0, aff, "armory")
			if err := note("talents", k, err); err != nil {
				return n, err
			}
		}
		if st.gear == modeArmory {
			k, err := recomputeGear(ctx, tx, edition, 0, aff, "armory")
			if err := note("gear", k, err); err != nil {
				return n, err
			}
		}
	}
	if s := keys["seen"]; len(s) > 0 && st.talents == modeSeen {
		k, err := recomputeTalents(ctx, tx, edition, 0, s, "")
		if err := note("talents", k, err); err != nil {
			return n, err
		}
	}
	if p := keys["applied"]; len(p) > 0 && st.gear == modeApplied {
		k, err := recomputeGear(ctx, tx, edition, 0, p, "")
		if err := note("gear", k, err); err != nil {
			return n, err
		}
	}
	// If deletions emptied a raw/armory part while fallback rows exist, rebuild
	// so the edition transitions to seen/applied cleanly.
	if pages["talents"] && st.talents == modeRaw {
		var rawAny, seenAny bool
		if err := tx.QueryRow(ctx, `SELECT
			EXISTS (SELECT 1 FROM wc.serve_pack_row WHERE source_game = $1 AND page = 'talents'),
			EXISTS (SELECT 1 FROM wc_serve.profile_seen WHERE edition = $1)`, edition).Scan(&rawAny, &seenAny); err != nil {
			return n, err
		}
		if !rawAny && seenAny {
			return 0, errPackRebuild
		}
	}
	if pages["gear"] && st.gear == modeArmory {
		var armoryAny, appliedAny bool
		if err := tx.QueryRow(ctx, `SELECT
			EXISTS (SELECT 1 FROM wc.serve_pack_row WHERE source_game = $1 AND page = 'gear' AND part = 0),
			EXISTS (SELECT 1 FROM wc.serve_item_applied WHERE edition = $1)`, edition).Scan(&armoryAny, &appliedAny); err != nil {
			return n, err
		}
		if !armoryAny && appliedAny {
			return 0, errPackRebuild
		}
	}
	if _, err := tx.Exec(ctx, `DELETE FROM wc.serve_pack_change WHERE id = ANY($1)`, ids); err != nil {
		return n, err
	}
	var inval []string
	for _, page := range []string{"talents", "gear"} {
		if !pages[page] {
			continue
		}
		if _, err := tx.Exec(ctx, `UPDATE wc.serve_pack_state SET last_t = $3 WHERE source_game = $1 AND page = $2`,
			edition, page, time.Now().Unix()); err != nil {
			return n, err
		}
		inval = append(inval, "skin:"+page+":"+edition)
	}
	return n, feed.Invalidate(ctx, tx, "page", inval)
}

// packModeChange reports whether the full build would now pick another mode
// for either page. Where that depends on whether the other mode's rows would
// be empty, and its inputs changed, the bootstrap decides.
func packModeChange(ctx context.Context, tx pgx.Tx, edition string, st packState, keys map[string][]string) (bool, error) {
	var done, seenAny, appliedAny bool
	err := tx.QueryRow(ctx, `SELECT
			coalesce((SELECT done FROM wc.serve_item_backfill WHERE edition = $1), false),
			EXISTS (SELECT 1 FROM wc_serve.profile_seen WHERE edition = $1),
			EXISTS (SELECT 1 FROM wc.serve_item_applied WHERE edition = $1)`, edition).Scan(&done, &seenAny, &appliedAny)
	if err != nil {
		return false, err
	}
	rawInput := len(keys["armory"]) > 0 || len(keys["inspect"]) > 0
	if done {
		if (st.talents == modeSeen) != seenAny || (st.gear == modeApplied) != appliedAny {
			return true, nil
		}
		return false, nil
	}
	if st.talents == modeSeen && rawInput {
		return true, nil
	}
	if st.gear == modeApplied && len(keys["armory"]) > 0 {
		return true, nil
	}
	if st.talents == modeRaw && seenAny && len(keys["seen"]) > 0 {
		var rawAny bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM wc.serve_pack_row WHERE source_game = $1 AND page = 'talents')`,
			edition).Scan(&rawAny); err != nil {
			return false, err
		}
		if !rawAny {
			return true, nil
		}
	}
	if st.gear == modeArmory && appliedAny && len(keys["applied"]) > 0 {
		var armoryAny bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM wc.serve_pack_row WHERE source_game = $1 AND page = 'gear' AND part = 0)`,
			edition).Scan(&armoryAny); err != nil {
			return false, err
		}
		if !armoryAny {
			return true, nil
		}
	}
	return false, nil
}

// refreshInspectRanks recomputes the given guids' window ranks.
func refreshInspectRanks(ctx context.Context, tx pgx.Tx, edition string, guids []string) error {
	if _, err := tx.Exec(ctx, `INSERT INTO wc.serve_pack_inspect AS t (edition, guid, rank_all, rank_gear)
		SELECT $1, guid, max(wc.serve_pack_rank(inspected_at, true)),
		       CASE WHEN bool_or(`+inspectHasGear+`) THEN max(wc.serve_pack_rank(inspected_at, false)) FILTER (WHERE `+inspectHasGear+`) END
		  FROM marketlens_import.character_inspects
		 WHERE source_game = $1 AND guid = ANY($2)
		 GROUP BY guid
		ON CONFLICT (edition, guid) DO UPDATE SET rank_all = excluded.rank_all, rank_gear = excluded.rank_gear
		 WHERE (t.rank_all, t.rank_gear) IS DISTINCT FROM (excluded.rank_all, excluded.rank_gear)`, edition, guids); err != nil {
		return err
	}
	_, err := tx.Exec(ctx, `DELETE FROM wc.serve_pack_inspect p WHERE p.edition = $1 AND p.guid = ANY($2)
		AND NOT EXISTS (SELECT 1 FROM marketlens_import.character_inspects i WHERE i.source_game = $1 AND i.guid = p.guid)`, edition, guids)
	return err
}

type member struct {
	key  string
	rank int64
}

// better is the window order: rank descending, then key ascending (bytes).
func better(a, b member) bool {
	return a.rank > b.rank || (a.rank == b.rank && a.key < b.key)
}

// windowRanks reads the current rank of each key from its source; keys
// absent from the result are not in the source.
func windowRanks(ctx context.Context, tx pgx.Tx, edition, seg string, keys []string) (map[string]int64, error) {
	var rows pgx.Rows
	var err error
	switch seg {
	case "inspect_all":
		rows, err = tx.Query(ctx, `SELECT guid, rank_all FROM wc.serve_pack_inspect WHERE edition = $1 AND guid = ANY($2)`, edition, keys)
	case "inspect_gear":
		rows, err = tx.Query(ctx, `SELECT guid, rank_gear FROM wc.serve_pack_inspect
			WHERE edition = $1 AND guid = ANY($2) AND rank_gear IS NOT NULL`, edition, keys)
	default:
		r, ids := splitCharKeys(keys)
		if edition == "forever" {
			rows, err = tx.Query(ctx, `SELECT region || ':' || character_id, wc.serve_pack_rank(last_login_at, false)
				FROM marketlens_import.forever_armory_profiles
				WHERE (region, character_id) IN (SELECT r, c FROM unnest($1::text[], $2::bigint[]) u(r, c))`, r, ids)
		} else {
			rows, err = tx.Query(ctx, `SELECT region || ':' || character_id, wc.serve_pack_rank(last_login_at, false)
				FROM marketlens_import.character_armory_profiles
				WHERE source_game = $1 AND (region, character_id) IN (SELECT r, c FROM unnest($2::text[], $3::bigint[]) u(r, c))`,
				edition, r, ids)
		}
	}
	if err != nil {
		return nil, err
	}
	out := map[string]int64{}
	for rows.Next() {
		var m member
		if err := rows.Scan(&m.key, &m.rank); err != nil {
			rows.Close()
			return nil, err
		}
		out[m.key] = m.rank
	}
	rows.Close()
	return out, rows.Err()
}

// windowTop is the window computed from scratch, best first.
func windowTop(ctx context.Context, tx pgx.Tx, edition, seg string, n int) ([]member, error) {
	var rows pgx.Rows
	var err error
	switch seg {
	case "inspect_all":
		rows, err = tx.Query(ctx, `SELECT guid, rank_all FROM wc.serve_pack_inspect WHERE edition = $1
			ORDER BY rank_all DESC, guid LIMIT $2`, edition, n)
	case "inspect_gear":
		rows, err = tx.Query(ctx, `SELECT guid, rank_gear FROM wc.serve_pack_inspect WHERE edition = $1 AND rank_gear IS NOT NULL
			ORDER BY rank_gear DESC, guid LIMIT $2`, edition, n)
	default:
		from, args := profileWindow(edition, nil)
		rows, err = tx.Query(ctx, `SELECT s.region || ':' || s.character_id, s.rank FROM `+from, args...)
	}
	if err != nil {
		if missingRelation(err) {
			return nil, nil
		}
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (member, error) {
		var m member
		err := r.Scan(&m.key, &m.rank)
		return m, err
	})
}

// moveWindow brings one window up to date for changed keys and returns every
// key whose rows may differ: the changed keys and any that entered or left.
// Members stay the exact top n: a changed non-member enters only by beating
// the worst member, and the excess worst leave. A member that fell or
// disappeared may be passed by a non-member that did not change, so then the
// window is recomputed from its source.
func moveWindow(ctx context.Context, tx pgx.Tx, edition, seg string, n int, changed []string) ([]string, error) {
	ranks, err := windowRanks(ctx, tx, edition, seg, changed)
	if err != nil {
		return nil, err
	}
	rows, err := tx.Query(ctx, `SELECT key, rank FROM wc.serve_pack_member WHERE edition = $1 AND seg = $2 AND key = ANY($3)`,
		edition, seg, changed)
	if err != nil {
		return nil, err
	}
	old := map[string]int64{}
	for rows.Next() {
		var m member
		if err := rows.Scan(&m.key, &m.rank); err != nil {
			rows.Close()
			return nil, err
		}
		old[m.key] = m.rank
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	fell := false
	for k, r := range old {
		if nr, ok := ranks[k]; !ok || nr < r {
			fell = true
			break
		}
	}
	affected := append([]string(nil), changed...)
	if fell {
		left, entered, err := rebuildWindow(ctx, tx, edition, seg, n)
		if err != nil {
			return nil, err
		}
		return unionKeys(affected, left, entered), nil
	}
	var upKeys []string
	var upRanks []int64
	var cand []member
	for _, k := range changed {
		r, ok := ranks[k]
		if !ok {
			continue
		}
		if o, isMember := old[k]; isMember {
			if r != o {
				upKeys, upRanks = append(upKeys, k), append(upRanks, r)
			}
		} else {
			cand = append(cand, member{k, r})
		}
	}
	if len(upKeys) > 0 {
		if _, err := tx.Exec(ctx, `UPDATE wc.serve_pack_member m SET rank = u.r
			FROM unnest($3::text[], $4::bigint[]) u(k, r)
			WHERE m.edition = $1 AND m.seg = $2 AND m.key = u.k`, edition, seg, upKeys, upRanks); err != nil {
			return nil, err
		}
	}
	if len(cand) == 0 {
		return affected, nil
	}
	var count int
	if err := tx.QueryRow(ctx, `SELECT count(*) FROM wc.serve_pack_member WHERE edition = $1 AND seg = $2`, edition, seg).Scan(&count); err != nil {
		return nil, err
	}
	var in []member
	if count < n {
		in = cand
	} else {
		var worst member
		if err := tx.QueryRow(ctx, `SELECT key, rank FROM wc.serve_pack_member WHERE edition = $1 AND seg = $2
			ORDER BY rank, key DESC LIMIT 1`, edition, seg).Scan(&worst.key, &worst.rank); err != nil {
			return nil, err
		}
		for _, c := range cand {
			if better(c, worst) {
				in = append(in, c)
			}
		}
	}
	if len(in) == 0 {
		return affected, nil
	}
	inKeys, inRanks := make([]string, len(in)), make([]int64, len(in))
	for i, m := range in {
		inKeys[i], inRanks[i] = m.key, m.rank
	}
	if _, err := tx.Exec(ctx, `INSERT INTO wc.serve_pack_member (edition, seg, key, rank)
		SELECT $1, $2, k, r FROM unnest($3::text[], $4::bigint[]) u(k, r)`, edition, seg, inKeys, inRanks); err != nil {
		return nil, err
	}
	if excess := count + len(in) - n; excess > 0 {
		rows, err := tx.Query(ctx, `DELETE FROM wc.serve_pack_member m USING (
				SELECT key FROM wc.serve_pack_member WHERE edition = $1 AND seg = $2 ORDER BY rank, key DESC LIMIT $3
			) w WHERE m.edition = $1 AND m.seg = $2 AND m.key = w.key RETURNING m.key`, edition, seg, excess)
		if err != nil {
			return nil, err
		}
		gone, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			return nil, err
		}
		affected = unionKeys(affected, gone)
	}
	return affected, nil
}

// rebuildWindow sets the window from its source and returns who left and
// who entered.
func rebuildWindow(ctx context.Context, tx pgx.Tx, edition, seg string, n int) (left, entered []string, err error) {
	top, err := windowTop(ctx, tx, edition, seg, n)
	if err != nil {
		return nil, nil, err
	}
	keys, ranks := make([]string, len(top)), make([]int64, len(top))
	for i, m := range top {
		keys[i], ranks[i] = m.key, m.rank
	}
	rows, err := tx.Query(ctx, `DELETE FROM wc.serve_pack_member m WHERE m.edition = $1 AND m.seg = $2 AND m.key <> ALL($3) RETURNING m.key`,
		edition, seg, keys)
	if err != nil {
		return nil, nil, err
	}
	if left, err = pgx.CollectRows(rows, pgx.RowTo[string]); err != nil {
		return nil, nil, err
	}
	rows, err = tx.Query(ctx, `INSERT INTO wc.serve_pack_member AS m (edition, seg, key, rank)
		SELECT $1, $2, k, r FROM unnest($3::text[], $4::bigint[]) u(k, r)
		ON CONFLICT (edition, seg, key) DO UPDATE SET rank = excluded.rank WHERE m.rank IS DISTINCT FROM excluded.rank
		RETURNING m.key`, edition, seg, keys, ranks)
	if err != nil {
		return nil, nil, err
	}
	entered, err = pgx.CollectRows(rows, pgx.RowTo[string])
	return left, entered, err
}

func unionKeys(lists ...[]string) []string {
	seen := map[string]bool{}
	var out []string
	for _, l := range lists {
		for _, k := range l {
			if !seen[k] {
				seen[k] = true
				out = append(out, k)
			}
		}
	}
	sort.Strings(out)
	return out
}

// windowMembers keeps the keys that are in the window.
func windowMembers(ctx context.Context, tx pgx.Tx, edition, seg string, keys []string) ([]string, error) {
	rows, err := tx.Query(ctx, `SELECT key FROM wc.serve_pack_member WHERE edition = $1 AND seg = $2 AND key = ANY($3) ORDER BY key`,
		edition, seg, keys)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

// packRow is one stored page row, its dictionary references as content.
type packRow struct {
	part      int16
	key, ord  string
	armory    bool
	refs      []string // field values; "" is no value
	hybrid    bool
	talents   []string
	slots     []int32
	items     []string // itemKey
	enchants  []int32
	refs32    []int32
	talents32 []int32
	items32   []int32
}

func itemKey(it gearItem) string {
	return strconv.Itoa(it.id) + "\t" + strconv.Itoa(it.quality) + "\t" + it.name
}

func talentRows(pack talentPack, names []string) []packRow {
	out := make([]packRow, 0, len(pack.rows))
	for _, b := range pack.rows {
		r := packRow{part: b.part, key: b.key, ord: b.ord, armory: b.armory, hybrid: b.hybrid, refs: refStrings(pack.values, talentFields, b.refs)}
		r.talents = make([]string, len(b.talents))
		for i, t := range b.talents {
			r.talents[i] = names[t]
		}
		out = append(out, r)
	}
	return out
}

func gearRows(pack *gearPack) []packRow {
	out := make([]packRow, 0, len(pack.rows))
	for _, b := range pack.rows {
		r := packRow{part: b.part, key: b.key, ord: b.ord, armory: b.part == 0, refs: refStrings(pack.values, gearFields, b.refs),
			slots: b.slots, enchants: b.enchants}
		r.items = make([]string, len(b.items))
		for i, it := range b.items {
			r.items[i] = itemKey(pack.items[it])
		}
		out = append(out, r)
	}
	return out
}

func refStrings(d *dict, fields []string, refs []int32) []string {
	out := make([]string, len(fields))
	for i, f := range fields {
		if f == "" || i >= len(refs) || refs[i] < 0 {
			continue
		}
		out[i] = d.vals[f][refs[i]]
	}
	return out
}

// resolveDict numbers every value the rows use, adding new entries after the
// edition page's highest index.
func resolveDict(ctx context.Context, tx pgx.Tx, edition, page string, fields []string, rows []packRow) error {
	need := map[string]map[string]int32{}
	add := func(kind, k string) {
		if need[kind] == nil {
			need[kind] = map[string]int32{}
		}
		need[kind][k] = -1
	}
	for _, r := range rows {
		for i, f := range fields {
			if f != "" && r.refs[i] != "" {
				add(f, r.refs[i])
			}
		}
		for _, t := range r.talents {
			add("name", t)
		}
		for _, it := range r.items {
			add("item", it)
		}
	}
	var kinds, ks []string
	for kind, m := range need {
		for k := range m {
			kinds, ks = append(kinds, kind), append(ks, k)
		}
	}
	if len(ks) > 0 {
		q, err := tx.Query(ctx, `SELECT d.kind, d.k, d.idx FROM wc.serve_pack_dict d
			JOIN unnest($3::text[], $4::text[]) u(kind, k) ON d.kind = u.kind AND d.k = u.k
			WHERE d.source_game = $1 AND d.page = $2`, edition, page, kinds, ks)
		if err != nil {
			return err
		}
		for q.Next() {
			var kind, k string
			var idx int32
			if err := q.Scan(&kind, &k, &idx); err != nil {
				q.Close()
				return err
			}
			need[kind][k] = idx
		}
		q.Close()
		if err := q.Err(); err != nil {
			return err
		}
	}
	for kind, m := range need {
		var missing []string
		for k, idx := range m {
			if idx < 0 {
				missing = append(missing, k)
			}
		}
		if len(missing) == 0 {
			continue
		}
		sort.Strings(missing)
		var next int32
		if err := tx.QueryRow(ctx, `SELECT coalesce(max(idx) + 1, 0) FROM wc.serve_pack_dict
			WHERE source_game = $1 AND page = $2 AND kind = $3`, edition, page, kind).Scan(&next); err != nil {
			return err
		}
		idxs := make([]int32, len(missing))
		for i, k := range missing {
			idxs[i] = next + int32(i)
			m[k] = idxs[i]
		}
		if _, err := tx.Exec(ctx, `INSERT INTO wc.serve_pack_dict (source_game, page, kind, idx, k)
			SELECT $1, $2, $3, i, k FROM unnest($4::int[], $5::text[]) u(i, k)`, edition, page, kind, idxs, missing); err != nil {
			return err
		}
	}
	for i := range rows {
		r := &rows[i]
		r.refs32 = make([]int32, len(fields))
		for j, f := range fields {
			r.refs32[j] = -1
			if f != "" && r.refs[j] != "" {
				r.refs32[j] = need[f][r.refs[j]]
			}
		}
		r.talents32 = make([]int32, len(r.talents))
		for j, t := range r.talents {
			r.talents32[j] = need["name"][t]
		}
		r.items32 = make([]int32, len(r.items))
		for j, it := range r.items {
			r.items32[j] = need["item"][it]
		}
		if r.slots == nil {
			r.slots = []int32{}
		}
		if r.enchants == nil {
			r.enchants = []int32{}
		}
	}
	return nil
}

// writeKeyed sets the rows of these keys in one part: rows that differ are
// written, keys without a row lose theirs. It returns rows changed.
func writeKeyed(ctx context.Context, tx pgx.Tx, edition, page string, part int16, keys []string, rows []packRow) (int64, error) {
	fields := talentFields
	if page == "gear" {
		fields = gearFields
	}
	if err := resolveDict(ctx, tx, edition, page, fields, rows); err != nil {
		return 0, err
	}
	var n int64
	kept := make([]string, 0, len(rows))
	b := &pgx.Batch{}
	for _, r := range rows {
		kept = append(kept, r.key)
		b.Queue(`INSERT INTO wc.serve_pack_row AS t (source_game, page, part, src_key, ord, armory, refs, hybrid, talents, slots, items, enchants)
			VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12)
			ON CONFLICT (source_game, page, part, src_key) DO UPDATE SET
				ord = excluded.ord, armory = excluded.armory, refs = excluded.refs, hybrid = excluded.hybrid,
				talents = excluded.talents, slots = excluded.slots, items = excluded.items, enchants = excluded.enchants
			WHERE (t.ord, t.armory, t.refs, t.hybrid, t.talents, t.slots, t.items, t.enchants)
			      IS DISTINCT FROM (excluded.ord, excluded.armory, excluded.refs, excluded.hybrid,
			                        excluded.talents, excluded.slots, excluded.items, excluded.enchants)`,
			edition, page, part, r.key, r.ord, r.armory, r.refs32, r.hybrid, r.talents32, r.slots, r.items32, r.enchants)
	}
	if b.Len() > 0 {
		res := tx.SendBatch(ctx, b)
		for i := 0; i < b.Len(); i++ {
			tag, err := res.Exec()
			if err != nil {
				res.Close()
				return n, err
			}
			n += tag.RowsAffected()
		}
		if err := res.Close(); err != nil {
			return n, err
		}
	}
	tag, err := tx.Exec(ctx, `DELETE FROM wc.serve_pack_row WHERE source_game = $1 AND page = $2 AND part = $3
		AND src_key = ANY($4) AND src_key <> ALL($5)`, edition, page, part, keys, kept)
	if err != nil {
		return n, err
	}
	return n + tag.RowsAffected(), nil
}

// recomputeTalents rereads these keys of one part; seg limits them to a
// window's members (others lose their rows).
func recomputeTalents(ctx context.Context, tx pgx.Tx, edition string, part int16, keys []string, seg string) (int64, error) {
	if len(keys) == 0 {
		return 0, nil
	}
	read := keys
	if seg != "" {
		var err error
		if read, err = windowMembers(ctx, tx, edition, seg, keys); err != nil {
			return 0, err
		}
	}
	out := talentPack{values: newDict()}
	var names []string
	nameAt := map[string]int32{}
	if len(read) > 0 {
		var err error
		switch {
		case part == 1:
			err = readInspectTalents(ctx, tx, edition, read, &out, &names, nameAt)
		case seg == "armory":
			err = readRawTalents(ctx, tx, edition, read, &out, &names, nameAt)
		default:
			err = readSeenTalents(ctx, tx, edition, read, &out, &names, nameAt)
		}
		if err != nil {
			return 0, err
		}
	}
	return writeKeyed(ctx, tx, edition, "talents", part, keys, talentRows(out, names))
}

func recomputeGear(ctx context.Context, tx pgx.Tx, edition string, part int16, keys []string, seg string) (int64, error) {
	if len(keys) == 0 {
		return 0, nil
	}
	read := keys
	if seg != "" {
		var err error
		if read, err = windowMembers(ctx, tx, edition, seg, keys); err != nil {
			return 0, err
		}
	}
	pack := newGearPack(true)
	if len(read) > 0 {
		var err error
		switch {
		case part == 1:
			err = readInspectGear(ctx, tx, edition, read, pack)
		case seg == "armory":
			err = readArmoryGear(ctx, tx, edition, read, pack)
		default:
			err = readAppliedGear(ctx, tx, edition, read, pack)
		}
		if err != nil {
			return 0, err
		}
	}
	return writeKeyed(ctx, tx, edition, "gear", part, keys, gearRows(pack))
}

// bootstrapPackEdition rebuilds one edition's pages, windows and dictionaries
// from one snapshot. Log rows that snapshot sees are covered and deleted;
// later ones stay for the fold. The edition is watched for Armory changes
// before the snapshot, so none is missed.
func bootstrapPackEdition(ctx context.Context, pool *pgxpool.Pool, edition string) (int64, error) {
	release, err := sched.HoldBootstrap(ctx)
	if err != nil {
		return 0, err
	}
	defer release()
	if _, err := pool.Exec(ctx, `INSERT INTO wc.serve_pack_watch (edition) VALUES ($1) ON CONFLICT DO NOTHING`, edition); err != nil {
		return 0, err
	}
	var n int64
	err = pgx.BeginTxFunc(ctx, pool, pgx.TxOptions{IsoLevel: pgx.RepeatableRead}, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `SET LOCAL statement_timeout = '10min'`); err != nil {
			return err
		}
		for _, table := range []string{"wc.serve_pack_change", "wc.serve_pack_member", "wc.serve_pack_inspect"} {
			if _, err := tx.Exec(ctx, `DELETE FROM `+table+` WHERE edition = $1`, edition); err != nil {
				return err
			}
		}
		for _, table := range []string{"wc.serve_pack_row", "wc.serve_pack_dict", "wc.serve_pack_state"} {
			if _, err := tx.Exec(ctx, `DELETE FROM `+table+` WHERE source_game = $1`, edition); err != nil {
				return err
			}
		}
		if _, err := tx.Exec(ctx, `INSERT INTO wc.serve_pack_inspect (edition, guid, rank_all, rank_gear)
			SELECT $1, guid, max(wc.serve_pack_rank(inspected_at, true)),
			       CASE WHEN bool_or(`+inspectHasGear+`) THEN max(wc.serve_pack_rank(inspected_at, false)) FILTER (WHERE `+inspectHasGear+`) END
			  FROM marketlens_import.character_inspects WHERE source_game = $1 GROUP BY guid`, edition); err != nil && !missingRelation(err) {
			return err
		}
		tmode, talents, names, err := readTalentBuilds(ctx, tx, edition)
		if err != nil {
			return err
		}
		gmode, gear, err := readGearBuilds(ctx, tx, edition, true)
		if err != nil {
			return err
		}
		segs := []string{"inspect_gear"}
		if tmode == modeRaw {
			segs = append(segs, "inspect_all")
		}
		if tmode == modeRaw || gmode == modeArmory {
			segs = append(segs, "armory")
		}
		for _, seg := range segs {
			lim := inspectPackLimit
			if seg == "armory" {
				lim = armoryPackLimit
			}
			if _, _, err := rebuildWindow(ctx, tx, edition, seg, lim); err != nil {
				return err
			}
		}
		now := time.Now().Unix()
		for _, p := range []struct {
			page, mode string
			fields     []string
			rows       []packRow
		}{
			{"talents", tmode, talentFields, talentRows(talents, names)},
			{"gear", gmode, gearFields, gearRows(gear)},
		} {
			if err := checkOrder(p.page, p.rows); err != nil {
				return err
			}
			k, err := copyPackRows(ctx, tx, edition, p.page, p.fields, p.rows)
			if err != nil {
				return err
			}
			n += k
			if _, err := tx.Exec(ctx, `INSERT INTO wc.serve_pack_state (source_game, page, mode, last_t) VALUES ($1,$2,$3,$4)`,
				edition, p.page, p.mode, now); err != nil {
				return err
			}
		}
		done := backfillDone(ctx, tx, edition)
		if done && tmode != modeRaw && gmode != modeArmory {
			if _, err := tx.Exec(ctx, `DELETE FROM wc.serve_pack_watch WHERE edition = $1`, edition); err != nil {
				return err
			}
		}
		return feed.Invalidate(ctx, tx, "page", []string{"skin:talents:" + edition, "skin:gear:" + edition})
	})
	if err != nil {
		return n, fmt.Errorf("serve_pack_fold bootstrap %s: %w", edition, err)
	}
	return n, nil
}

// checkOrder verifies that the full build's row order is (part, ord) order
// and that each part has one row per key, which the keyed rows rely on.
func checkOrder(page string, rows []packRow) error {
	seen := map[string]bool{}
	for i, r := range rows {
		id := strconv.Itoa(int(r.part)) + "\x00" + r.key
		if seen[id] {
			return fmt.Errorf("%s: key %q twice in part %d", page, r.key, r.part)
		}
		seen[id] = true
		if i > 0 {
			p := rows[i-1]
			if p.part > r.part || (p.part == r.part && p.ord >= r.ord) {
				return fmt.Errorf("%s: row %d (%d %q) not after (%d %q)", page, i, r.part, r.ord, p.part, p.ord)
			}
		}
	}
	return nil
}

func copyPackRows(ctx context.Context, tx pgx.Tx, edition, page string, fields []string, rows []packRow) (int64, error) {
	if err := resolveDict(ctx, tx, edition, page, fields, rows); err != nil {
		return 0, err
	}
	src := make([][]any, len(rows))
	for i, r := range rows {
		src[i] = []any{edition, page, r.part, r.key, r.ord, r.armory, r.refs32, r.hybrid, r.talents32, r.slots, r.items32, r.enchants}
	}
	return tx.CopyFrom(ctx, pgx.Identifier{"wc", "serve_pack_row"},
		[]string{"source_game", "page", "part", "src_key", "ord", "armory", "refs", "hybrid", "talents", "slots", "items", "enchants"},
		pgx.CopyFromRows(src))
}
