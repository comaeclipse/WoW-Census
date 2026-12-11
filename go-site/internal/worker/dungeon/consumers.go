// Package dungeon implements incremental feed consumers for combat logs
// (kind combatlog), dungeon runs (kind dungeon_run) and the WoW: Forever
// Dungeon Journal catalog and player saves (kind dungeon_catalog).
//
// Each consumer maintains typed applied-state tables in wc.* and updates only
// the rows in marketlens_import.* affected by the claimed feed items, then
// queues targeted page cache invalidations via wc.invalidate.
package dungeon

import (
	"context"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"

	"wowcensus.io/go-site/internal/worker/sched"
)

const (
	// CombatLogConsumer drains kind 'combatlog' (edition = source_game, key = file_key).
	CombatLogConsumer = "dungeon_combatlog"
	// RunConsumer drains kind 'dungeon_run' (edition = forever, key = run_key).
	RunConsumer = "dungeon_run"
	// CatalogConsumer drains kind 'dungeon_catalog' (edition = forever, key = scope).
	CatalogConsumer = "dungeon_catalog"

	// ForeverEdition is the source_game key for WoW: Forever.
	ForeverEdition = "forever"
)

// Consumers returns the three dungeon and combat-log feed consumers for wcworker.
func Consumers() []sched.Consumer {
	return []sched.Consumer{
		{Name: CombatLogConsumer, Batch: 20, Apply: ApplyCombatLogs},
		{Name: RunConsumer, Batch: 50, Apply: ApplyRuns},
		{Name: CatalogConsumer, Batch: 20, Apply: ApplyCatalog},
	}
}

var reSlug = regexp.MustCompile(`[^a-z0-9]+`)

// slugify matches build-forever-dungeons.py slugify() and web.npcSlug().
func slugify(name string) string {
	s := strings.ToLower(strings.ReplaceAll(name, "'", ""))
	return strings.Trim(reSlug.ReplaceAllString(s, "-"), "-")
}

// Lock hierarchy (strictly acyclic across all three consumers):
//  1. wc:dg_cat
//  2. wc:dg_grp:<edition>:<dungeon> (sorted)
//  3. wc:cl_file:<file_key>         (sorted)
//  4. wc:cl_inst:<instance_id>      (ascending)

func lockCatalog(ctx context.Context, tx pgx.Tx) error {
	_, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended('wc:dg_cat', 0))`)
	return err
}

func lockRunGroups(ctx context.Context, tx pgx.Tx, groups [][2]string) error {
	if len(groups) == 0 {
		return nil
	}
	keys := make([]string, 0, len(groups))
	seen := make(map[string]struct{}, len(groups))
	for _, g := range groups {
		k := "wc:dg_grp:" + g[0] + ":" + g[1]
		if _, ok := seen[k]; !ok {
			seen[k] = struct{}{}
			keys = append(keys, k)
		}
	}
	sort.Strings(keys)
	for _, k := range keys {
		if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1, 0))`, k); err != nil {
			return err
		}
	}
	return nil
}

func lockCombatLogFile(ctx context.Context, tx pgx.Tx, fileKey string) error {
	_, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1, 0))`, "wc:cl_file:"+fileKey)
	return err
}

func lockInstances(ctx context.Context, tx pgx.Tx, ids []int) ([]int, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	uniq := make([]int, 0, len(ids))
	seen := make(map[int]struct{}, len(ids))
	for _, id := range ids {
		if id <= 1 {
			continue
		}
		if _, ok := seen[id]; !ok {
			seen[id] = struct{}{}
			uniq = append(uniq, id)
		}
	}
	sort.Ints(uniq)
	for _, id := range uniq {
		if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1, 0))`, "wc:cl_inst:"+strconv.Itoa(id)); err != nil {
			return nil, err
		}
	}
	return uniq, nil
}

func dedupStrings(in []string) []string {
	if len(in) == 0 {
		return nil
	}
	seen := make(map[string]struct{}, len(in))
	out := make([]string, 0, len(in))
	for _, s := range in {
		if s == "" {
			continue
		}
		if _, ok := seen[s]; !ok {
			seen[s] = struct{}{}
			out = append(out, s)
		}
	}
	sort.Strings(out)
	return out
}
