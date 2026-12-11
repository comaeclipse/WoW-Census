package dungeon

import (
	"context"
	"errors"
	"fmt"
	"sort"

	"github.com/jackc/pgx/v5"

	"wowcensus.io/go-site/internal/worker/feed"
)

const duplicateRunWindowSeconds = 30

// ApplyRuns processes a claimed batch of 'dungeon_run' feed items.
// For each run_key, it:
//  1. Incrementally updates cross-uploader group_key on marketlens_import.dungeon_runs
//     using only the local +-30s boss-kill neighborhood of that run's dungeon.
//  2. Applies exact kill_count deltas to wc.combatlog_instance_run_map and refreshes
//     combatlog_npc_places (ui_map_id = -map_id) only if an instance's resolved name changed.
//  3. Emits targeted page invalidations for the touched dungeon, bosses, items, and NPCs.
func ApplyRuns(ctx context.Context, tx pgx.Tx, items []feed.Item) error {
	keys := make([]string, 0, len(items))
	seen := make(map[string]struct{}, len(items))
	for _, it := range items {
		if it.Kind != "dungeon_run" || it.Key == "" {
			continue
		}
		if _, ok := seen[it.Key]; !ok {
			seen[it.Key] = struct{}{}
			keys = append(keys, it.Key)
		}
	}
	sort.Strings(keys)

	var invalid []string
	for _, runKey := range keys {
		got, err := applyOneRun(ctx, tx, runKey)
		if err != nil {
			return fmt.Errorf("dungeon_run %s: %w", runKey, err)
		}
		invalid = append(invalid, got...)
	}
	return feed.Invalidate(ctx, tx, "page", dedupStrings(invalid))
}

type mapContribKey struct {
	inst    int
	dungeon string
}

func applyOneRun(ctx context.Context, tx pgx.Tx, runKey string) ([]string, error) {
	// Peek old applied state and current source row so we lock affected dungeons
	// in canonical order before mutating anything.
	var oldGame, oldDungeon, oldGroup string
	err := tx.QueryRow(ctx, `SELECT source_game, dungeon, group_key FROM wc.dungeon_run_applied WHERE run_key = $1`, runKey).
		Scan(&oldGame, &oldDungeon, &oldGroup)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return nil, err
	}
	hadApplied := err == nil

	var curGame, curDungeon, curStoredGroup string
	err = tx.QueryRow(ctx, `SELECT source_game, dungeon, group_key FROM marketlens_import.dungeon_runs WHERE run_key = $1`, runKey).
		Scan(&curGame, &curDungeon, &curStoredGroup)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return nil, err
	}
	exists := err == nil

	if !hadApplied && !exists {
		return nil, nil
	}

	var lockScopes [][2]string
	if hadApplied {
		lockScopes = append(lockScopes, [2]string{oldGame, oldDungeon})
	}
	if exists {
		lockScopes = append(lockScopes, [2]string{curGame, curDungeon})
	}
	if err := lockRunGroups(ctx, tx, lockScopes); err != nil {
		return nil, err
	}

	// Re-read under lock.
	err = tx.QueryRow(ctx, `SELECT source_game, dungeon, group_key FROM wc.dungeon_run_applied WHERE run_key = $1 FOR UPDATE`, runKey).
		Scan(&oldGame, &oldDungeon, &oldGroup)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return nil, err
	}
	hadApplied = err == nil

	err = tx.QueryRow(ctx, `SELECT source_game, dungeon, group_key FROM marketlens_import.dungeon_runs WHERE run_key = $1`, runKey).
		Scan(&curGame, &curDungeon, &curStoredGroup)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return nil, err
	}
	exists = err == nil

	// Current boss times (max killed_at per boss, matching Python run_summary) and map_id counts.
	curBossTimes := map[string]int64{}
	curMaps := map[mapContribKey]int{}
	var curItemIDs []int
	if exists {
		rows, err := tx.Query(ctx, `
			SELECT boss, max(killed_at)::bigint
			  FROM marketlens_import.dungeon_run_kills
			 WHERE run_key = $1
			 GROUP BY boss`, runKey)
		if err != nil {
			return nil, err
		}
		var b string
		var t int64
		if _, err := pgx.ForEachRow(rows, []any{&b, &t}, func() error {
			curBossTimes[b] = t
			return nil
		}); err != nil {
			return nil, err
		}

		if curGame == ForeverEdition {
			rows, err = tx.Query(ctx, `
				SELECT map_id, dungeon, count(*)::int
				  FROM marketlens_import.dungeon_run_kills
				 WHERE run_key = $1 AND map_id IS NOT NULL AND map_id > 1
				 GROUP BY map_id, dungeon`, runKey)
			if err != nil {
				return nil, err
			}
			var inst, cnt int
			var dg string
			if _, err := pgx.ForEachRow(rows, []any{&inst, &dg, &cnt}, func() error {
				curMaps[mapContribKey{inst: inst, dungeon: dg}] = cnt
				return nil
			}); err != nil {
				return nil, err
			}

			rows, err = tx.Query(ctx, `
				SELECT DISTINCT l.item_id
				  FROM marketlens_import.dungeon_run_kills k
				  JOIN marketlens_import.dungeon_run_loot l ON l.kill_key = k.kill_key
				 WHERE k.run_key = $1`, runKey)
			if err != nil {
				return nil, err
			}
			curItemIDs, err = pgx.CollectRows(rows, pgx.RowTo[int])
			if err != nil {
				return nil, err
			}
		}
	}

	// Read old boss times and old map contributions for diffing.
	oldBossTimes := map[string]int64{}
	rows, err := tx.Query(ctx, `SELECT boss, killed_at FROM wc.dungeon_run_boss_time WHERE run_key = $1`, runKey)
	if err != nil {
		return nil, err
	}
	var ob string
	var ot int64
	if _, err := pgx.ForEachRow(rows, []any{&ob, &ot}, func() error {
		oldBossTimes[ob] = ot
		return nil
	}); err != nil {
		return nil, err
	}

	oldMaps := map[mapContribKey]int{}
	rows, err = tx.Query(ctx, `SELECT instance_id, dungeon, kill_count FROM wc.dungeon_run_map_contrib WHERE run_key = $1`, runKey)
	if err != nil {
		return nil, err
	}
	var oi, oc int
	var od string
	if _, err := pgx.ForEachRow(rows, []any{&oi, &od, &oc}, func() error {
		oldMaps[mapContribKey{inst: oi, dungeon: od}] = oc
		return nil
	}); err != nil {
		return nil, err
	}

	bossTimesEqual := mapsEqualInt64(oldBossTimes, curBossTimes)
	mapContribsEqual := mapsEqualContrib(oldMaps, curMaps)

	// Pure replay fast path: run metadata, boss times, map contribs and stored group_key all match.
	if exists && hadApplied && oldGame == curGame && oldDungeon == curDungeon &&
		oldGroup == curStoredGroup && bossTimesEqual && mapContribsEqual {
		return nil, nil
	}

	// Collect old group siblings BEFORE replacing boss_time rows, so a split or
	// deletion re-computes every member of the former group.
	var oldSeeds []string
	if hadApplied {
		rows, err := tx.Query(ctx, `
			SELECT run_key FROM wc.dungeon_run_applied
			 WHERE source_game = $1 AND dungeon = $2 AND group_key = $3`, oldGame, oldDungeon, oldGroup)
		if err != nil {
			return nil, err
		}
		oldSeeds, err = pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			return nil, err
		}
	}

	// Update wc.dungeon_run_boss_time for runKey.
	if !bossTimesEqual || (hadApplied && (!exists || oldGame != curGame || oldDungeon != curDungeon)) {
		if _, err := tx.Exec(ctx, `DELETE FROM wc.dungeon_run_boss_time WHERE run_key = $1`, runKey); err != nil {
			return nil, err
		}
		if exists && len(curBossTimes) > 0 {
			bosses := make([]string, 0, len(curBossTimes))
			for b := range curBossTimes {
				bosses = append(bosses, b)
			}
			sort.Strings(bosses)
			for _, b := range bosses {
				if _, err := tx.Exec(ctx, `
					INSERT INTO wc.dungeon_run_boss_time (run_key, source_game, dungeon, boss, killed_at)
					VALUES ($1, $2, $3, $4, $5)`, runKey, curGame, curDungeon, b, curBossTimes[b]); err != nil {
					return nil, err
				}
			}
		}
	}

	// Delete or seed wc.dungeon_run_applied before recomputing local components.
	if !exists {
		if _, err := tx.Exec(ctx, `DELETE FROM wc.dungeon_run_applied WHERE run_key = $1`, runKey); err != nil {
			return nil, err
		}
	}

	// Recompute local connected components for the affected dungeon(s).
	if hadApplied && (!exists || oldGame != curGame || oldDungeon != curDungeon) {
		var remaining []string
		for _, k := range oldSeeds {
			if k != runKey {
				remaining = append(remaining, k)
			}
		}
		if err := regroupLocal(ctx, tx, oldGame, oldDungeon, remaining); err != nil {
			return nil, err
		}
	}
	if exists {
		seeds := []string{runKey}
		if hadApplied && oldGame == curGame && oldDungeon == curDungeon {
			seeds = append(seeds, oldSeeds...)
		}
		if err := regroupLocal(ctx, tx, curGame, curDungeon, seeds); err != nil {
			return nil, err
		}
	}

	// Apply exact deltas to wc.combatlog_instance_run_map and refresh touched instances.
	var instInvalid []string
	if !mapContribsEqual {
		touchedInst, err := updateRunMapContrib(ctx, tx, runKey, oldMaps, curMaps)
		if err != nil {
			return nil, err
		}
		if len(touchedInst) > 0 {
			instInvalid, err = refreshInstances(ctx, tx, touchedInst)
			if err != nil {
				return nil, err
			}
		}
	}

	// Collect page invalidation keys.
	var invalid []string
	invalid = append(invalid, instInvalid...)
	addDungeonKeys := func(game, dg string, bosses map[string]int64) {
		if game != ForeverEdition || dg == "" {
			return
		}
		invalid = append(invalid, "skin:dungeon:")
		if s := slugify(dg); s != "" {
			invalid = append(invalid, "skin:dungeon:"+s)
		}
		for b := range bosses {
			if s := slugify(b); s != "" {
				invalid = append(invalid, "skin:npc:"+s)
			}
		}
	}
	if hadApplied {
		addDungeonKeys(oldGame, oldDungeon, oldBossTimes)
	}
	if exists {
		addDungeonKeys(curGame, curDungeon, curBossTimes)
		if curGame == ForeverEdition {
			for _, id := range curItemIDs {
				invalid = append(invalid, fmt.Sprintf("skin:itempage:forever:%d", id))
			}
		}
	}
	return invalid, nil
}

// regroupLocal finds the closed connected component(s) of runs reachable from
// seeds within (sourceGame, dungeon) via shared boss kills within +-30 seconds,
// assigns each component group_key = min(run_key), and updates only changed rows.
func regroupLocal(ctx context.Context, tx pgx.Tx, sourceGame, dungeon string, seeds []string) error {
	if len(seeds) == 0 {
		return nil
	}
	visited := make(map[string]map[string]int64, len(seeds))
	queue := make([]string, 0, len(seeds))
	enqueue := func(rk string) {
		if _, ok := visited[rk]; !ok {
			visited[rk] = nil
			queue = append(queue, rk)
		}
	}
	for _, rk := range seeds {
		enqueue(rk)
	}

	for len(queue) > 0 {
		u := queue[0]
		queue = queue[1:]

		rows, err := tx.Query(ctx, `
			SELECT boss, killed_at FROM wc.dungeon_run_boss_time
			 WHERE run_key = $1 AND source_game = $2 AND dungeon = $3`, u, sourceGame, dungeon)
		if err != nil {
			return err
		}
		bt := map[string]int64{}
		var b string
		var t int64
		if _, err := pgx.ForEachRow(rows, []any{&b, &t}, func() error {
			bt[b] = t
			return nil
		}); err != nil {
			return err
		}
		visited[u] = bt

		for boss, ts := range bt {
			nrows, err := tx.Query(ctx, `
				SELECT run_key FROM wc.dungeon_run_boss_time
				 WHERE source_game = $1 AND dungeon = $2 AND boss = $3
				   AND killed_at BETWEEN $4 AND $5`,
				sourceGame, dungeon, boss, ts-duplicateRunWindowSeconds, ts+duplicateRunWindowSeconds)
			if err != nil {
				return err
			}
			neighbors, err := pgx.CollectRows(nrows, pgx.RowTo[string])
			if err != nil {
				return err
			}
			for _, v := range neighbors {
				enqueue(v)
			}
		}
	}

	// Deterministic Union-Find over only the visited neighborhood; root is min(run_key).
	keys := make([]string, 0, len(visited))
	for k := range visited {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	parent := make(map[string]string, len(keys))
	for _, k := range keys {
		parent[k] = k
	}
	var find func(string) string
	find = func(x string) string {
		for parent[x] != x {
			parent[x] = parent[parent[x]]
			x = parent[x]
		}
		return x
	}
	union := func(a, b string) {
		ra, rb := find(a), find(b)
		if ra == rb {
			return
		}
		if ra < rb {
			parent[rb] = ra
		} else {
			parent[ra] = rb
		}
	}

	for i, a := range keys {
		ta := visited[a]
		if len(ta) == 0 {
			continue
		}
		for _, b := range keys[i+1:] {
			tb := visited[b]
			for boss, t1 := range ta {
				if t2, ok := tb[boss]; ok {
					d := t1 - t2
					if d < 0 {
						d = -d
					}
					if d <= duplicateRunWindowSeconds {
						union(a, b)
						break
					}
				}
			}
		}
	}

	for _, rk := range keys {
		gk := find(rk)
		if _, err := tx.Exec(ctx, `
			UPDATE marketlens_import.dungeon_runs
			   SET group_key = $2
			 WHERE run_key = $1 AND group_key IS DISTINCT FROM $2`, rk, gk); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `
			INSERT INTO wc.dungeon_run_applied (run_key, source_game, dungeon, group_key, applied_at)
			VALUES ($1, $2, $3, $4, now())
			ON CONFLICT (run_key) DO UPDATE
			   SET source_game = EXCLUDED.source_game,
			       dungeon = EXCLUDED.dungeon,
			       group_key = EXCLUDED.group_key,
			       applied_at = now()
			 WHERE (wc.dungeon_run_applied.source_game, wc.dungeon_run_applied.dungeon, wc.dungeon_run_applied.group_key)
			       IS DISTINCT FROM (EXCLUDED.source_game, EXCLUDED.dungeon, EXCLUDED.group_key)`,
			rk, sourceGame, dungeon, gk); err != nil {
			return err
		}
	}
	return nil
}

func updateRunMapContrib(ctx context.Context, tx pgx.Tx, runKey string, oldMaps, curMaps map[mapContribKey]int) ([]int, error) {
	if _, err := tx.Exec(ctx, `DELETE FROM wc.dungeon_run_map_contrib WHERE run_key = $1`, runKey); err != nil {
		return nil, err
	}

	curKeys := make([]mapContribKey, 0, len(curMaps))
	for k := range curMaps {
		curKeys = append(curKeys, k)
	}
	sort.Slice(curKeys, func(i, j int) bool {
		if curKeys[i].inst != curKeys[j].inst {
			return curKeys[i].inst < curKeys[j].inst
		}
		return curKeys[i].dungeon < curKeys[j].dungeon
	})
	for _, k := range curKeys {
		if _, err := tx.Exec(ctx, `
			INSERT INTO wc.dungeon_run_map_contrib (run_key, instance_id, dungeon, kill_count)
			VALUES ($1, $2, $3, $4)`, runKey, k.inst, k.dungeon, curMaps[k]); err != nil {
			return nil, err
		}
	}

	deltas := map[mapContribKey]int{}
	for k, n := range oldMaps {
		deltas[k] -= n
	}
	for k, n := range curMaps {
		deltas[k] += n
	}
	changed := make([]mapContribKey, 0, len(deltas))
	for k, d := range deltas {
		if d != 0 {
			changed = append(changed, k)
		}
	}
	sort.Slice(changed, func(i, j int) bool {
		if changed[i].inst != changed[j].inst {
			return changed[i].inst < changed[j].inst
		}
		return changed[i].dungeon < changed[j].dungeon
	})

	touched := make([]int, 0, len(changed))
	for _, k := range changed {
		d := deltas[k]
		touched = append(touched, k.inst)
		if d > 0 {
			if _, err := tx.Exec(ctx, `
				INSERT INTO wc.combatlog_instance_run_map (instance_id, dungeon, kill_count)
				VALUES ($1, $2, $3)
				ON CONFLICT (instance_id, dungeon) DO UPDATE
				   SET kill_count = wc.combatlog_instance_run_map.kill_count + EXCLUDED.kill_count`,
				k.inst, k.dungeon, d); err != nil {
				return nil, err
			}
		} else {
			if _, err := tx.Exec(ctx, `
				UPDATE wc.combatlog_instance_run_map
				   SET kill_count = kill_count + $3
				 WHERE instance_id = $1 AND dungeon = $2`, k.inst, k.dungeon, d); err != nil {
				return nil, err
			}
			if _, err := tx.Exec(ctx, `
				DELETE FROM wc.combatlog_instance_run_map
				 WHERE instance_id = $1 AND dungeon = $2 AND kill_count <= 0`, k.inst, k.dungeon); err != nil {
				return nil, err
			}
		}
	}
	return touched, nil
}

func mapsEqualInt64(a, b map[string]int64) bool {
	if len(a) != len(b) {
		return false
	}
	for k, v := range a {
		if bv, ok := b[k]; !ok || bv != v {
			return false
		}
	}
	return true
}

func mapsEqualContrib(a, b map[mapContribKey]int) bool {
	if len(a) != len(b) {
		return false
	}
	for k, v := range a {
		if bv, ok := b[k]; !ok || bv != v {
			return false
		}
	}
	return true
}
