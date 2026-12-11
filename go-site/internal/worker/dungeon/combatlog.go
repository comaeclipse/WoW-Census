package dungeon

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strconv"

	"github.com/jackc/pgx/v5"

	"wowcensus.io/go-site/internal/worker/feed"
)

// ApplyCombatLogs processes a claimed batch of 'combatlog' feed items.
// Each item identifies one combatlog_files.file_key whose current generation
// (content_sha256) lives in marketlens_import.ingest_combatlog_npc_* (and
// marketlens_import.ingest_combatlog_class_spells when present).
//
// Replaying an already-applied generation is a zero-write no-op; re-uploading
// a log replaces only that file's rows and applies exact deltas to shared
// instance-name and known-spell helper tables.
func ApplyCombatLogs(ctx context.Context, tx pgx.Tx, items []feed.Item) error {
	keys := make([]string, 0, len(items))
	seen := make(map[string]struct{}, len(items))
	for _, it := range items {
		if it.Kind != "combatlog" || it.Key == "" {
			continue
		}
		if _, ok := seen[it.Key]; !ok {
			seen[it.Key] = struct{}{}
			keys = append(keys, it.Key)
		}
	}
	sort.Strings(keys)

	var invalid []string
	for _, fileKey := range keys {
		got, err := applyOneCombatLog(ctx, tx, fileKey)
		if err != nil {
			return fmt.Errorf("dungeon_combatlog %s: %w", fileKey, err)
		}
		invalid = append(invalid, got...)
	}
	return feed.Invalidate(ctx, tx, "page", dedupStrings(invalid))
}

func applyOneCombatLog(ctx context.Context, tx pgx.Tx, fileKey string) ([]string, error) {
	if err := lockCombatLogFile(ctx, tx, fileKey); err != nil {
		return nil, err
	}

	var prevGame, prevSHA string
	err := tx.QueryRow(ctx, `SELECT source_game, content_sha256 FROM wc.combatlog_applied WHERE file_key = $1 FOR UPDATE`, fileKey).
		Scan(&prevGame, &prevSHA)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return nil, err
	}
	hadApplied := err == nil

	var curGame, curSHA string
	err = tx.QueryRow(ctx, `SELECT source_game, content_sha256 FROM marketlens_import.combatlog_files WHERE file_key = $1`, fileKey).
		Scan(&curGame, &curSHA)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return nil, err
	}
	exists := err == nil

	// Unchanged generation: zero writes, zero invalidations.
	if exists && hadApplied && curGame == prevGame && curSHA == prevSHA {
		return nil, nil
	}
	// Legacy Python-imported row with no native generation hash yet, or
	// uncommitted ingest chunks before final pointer flip: leave untouched.
	if exists && curSHA == "" && !hadApplied {
		return nil, nil
	}

	// Snapshot old invalidation targets before modifying this file's rows.
	oldInvalid, err := collectCombatLogInvalidations(ctx, tx, fileKey, prevGame)
	if err != nil {
		return nil, err
	}
	if exists && curGame != prevGame {
		extra, err := collectCombatLogInvalidations(ctx, tx, fileKey, curGame)
		if err != nil {
			return nil, err
		}
		oldInvalid = append(oldInvalid, extra...)
	}

	// File deleted (or generation cleared after previously being applied): subtract everything.
	if !exists || curSHA == "" {
		if !hadApplied {
			return nil, nil
		}
		touchedInst, err := subtractFileBossContrib(ctx, tx, fileKey)
		if err != nil {
			return nil, err
		}
		if err := deleteFileCombatLogRows(ctx, tx, fileKey); err != nil {
			return nil, err
		}
		if err := updateFileSpellClasses(ctx, tx, fileKey, prevGame, nil); err != nil {
			return nil, err
		}
		if _, err := tx.Exec(ctx, `DELETE FROM wc.combatlog_applied WHERE file_key = $1`, fileKey); err != nil {
			return nil, err
		}
		instInvalid, err := refreshInstances(ctx, tx, touchedInst)
		if err != nil {
			return nil, err
		}
		return append(oldInvalid, instInvalid...), nil
	}

	// Replace this file's 6 derived NPC tables from the current generation.
	if err := replaceFileNPCTables(ctx, tx, fileKey, curGame, curSHA); err != nil {
		return nil, err
	}

	// If Codex's ingest_combatlog_class_spells generation table is present,
	// apply this file's class/spell rows incrementally too.
	if err := applyIngestClassSpells(ctx, tx, fileKey, curGame, curSHA); err != nil {
		return nil, err
	}

	// Maintain Forever boss-instance sighting aggregates and -instance_id places.
	var instInvalid []string
	touchedInst, err := subtractFileBossContrib(ctx, tx, fileKey)
	if err != nil {
		return nil, err
	}
	if curGame == ForeverEdition {
		addedInst, err := addFileBossContrib(ctx, tx, fileKey)
		if err != nil {
			return nil, err
		}
		touchedInst = append(touchedInst, addedInst...)
	}
	if len(touchedInst) > 0 {
		instInvalid, err = refreshInstances(ctx, tx, touchedInst)
		if err != nil {
			return nil, err
		}
	}
	if curGame == ForeverEdition {
		if err := syncFileInstancePlaces(ctx, tx, fileKey); err != nil {
			return nil, err
		}
	} else {
		if _, err := tx.Exec(ctx, `DELETE FROM marketlens_import.combatlog_npc_places WHERE file_key = $1 AND ui_map_id < 0`, fileKey); err != nil {
			return nil, err
		}
	}

	if _, err := tx.Exec(ctx, `
		INSERT INTO wc.combatlog_applied (file_key, source_game, content_sha256, applied_at)
		VALUES ($1, $2, $3, now())
		ON CONFLICT (file_key) DO UPDATE
		   SET source_game = EXCLUDED.source_game,
		       content_sha256 = EXCLUDED.content_sha256,
		       applied_at = now()`, fileKey, curGame, curSHA); err != nil {
		return nil, err
	}

	newInvalid, err := collectCombatLogInvalidations(ctx, tx, fileKey, curGame)
	if err != nil {
		return nil, err
	}
	out := append(oldInvalid, newInvalid...)
	out = append(out, instInvalid...)
	return out, nil
}

func deleteFileCombatLogRows(ctx context.Context, tx pgx.Tx, fileKey string) error {
	for _, tbl := range []string{
		"combatlog_npc_names",
		"combatlog_npc_levels",
		"combatlog_npc_abilities",
		"combatlog_npc_places",
		"combatlog_npc_instances",
		"combatlog_npc_mechanics",
		"combatlog_class_spells",
	} {
		if _, err := tx.Exec(ctx, `DELETE FROM marketlens_import.`+tbl+` WHERE file_key = $1`, fileKey); err != nil {
			return err
		}
	}
	return nil
}

func replaceFileNPCTables(ctx context.Context, tx pgx.Tx, fileKey, sourceGame, sha string) error {
	stmts := []struct {
		del string
		ins string
	}{
		{
			del: `DELETE FROM marketlens_import.combatlog_npc_names WHERE file_key = $1`,
			ins: `INSERT INTO marketlens_import.combatlog_npc_names
				(file_key, source_game, npc_id, name, deaths, first_seen, last_seen)
				SELECT file_key, $2, npc_id, name, deaths, first_seen, last_seen
				  FROM marketlens_import.ingest_combatlog_npc_names
				 WHERE file_key = $1 AND content_sha256 = $3`,
		},
		{
			del: `DELETE FROM marketlens_import.combatlog_npc_levels WHERE file_key = $1`,
			ins: `INSERT INTO marketlens_import.combatlog_npc_levels
				(file_key, source_game, npc_id, level, sightings, min_hp, max_hp, armor)
				SELECT file_key, $2, npc_id, level, sightings, min_hp, max_hp, armor
				  FROM marketlens_import.ingest_combatlog_npc_levels
				 WHERE file_key = $1 AND content_sha256 = $3`,
		},
		{
			del: `DELETE FROM marketlens_import.combatlog_npc_abilities WHERE file_key = $1`,
			ins: `INSERT INTO marketlens_import.combatlog_npc_abilities
				(file_key, source_game, npc_id, spell_id, ability, school, casts, hits, crits, misses, min_dmg, max_dmg, total_dmg)
				SELECT file_key, $2, npc_id, spell_id, ability, school, casts, hits, crits, misses, min_dmg, max_dmg, total_dmg
				  FROM marketlens_import.ingest_combatlog_npc_abilities
				 WHERE file_key = $1 AND content_sha256 = $3`,
		},
		{
			// Only replace direct map observations (ui_map_id >= 0); negative dungeon place
			// rows are reconciled separately by syncFileInstancePlaces.
			del: `DELETE FROM marketlens_import.combatlog_npc_places WHERE file_key = $1 AND ui_map_id >= 0`,
			ins: `INSERT INTO marketlens_import.combatlog_npc_places
				(file_key, source_game, npc_id, ui_map_id, map_name, sightings)
				SELECT file_key, $2, npc_id, ui_map_id, map_name, sightings
				  FROM marketlens_import.ingest_combatlog_npc_places
				 WHERE file_key = $1 AND content_sha256 = $3`,
		},
		{
			del: `DELETE FROM marketlens_import.combatlog_npc_instances WHERE file_key = $1`,
			ins: `INSERT INTO marketlens_import.combatlog_npc_instances
				(file_key, source_game, npc_id, instance_id, sightings)
				SELECT file_key, $2, npc_id, instance_id, sightings
				  FROM marketlens_import.ingest_combatlog_npc_instances
				 WHERE file_key = $1 AND content_sha256 = $3`,
		},
		{
			del: `DELETE FROM marketlens_import.combatlog_npc_mechanics WHERE file_key = $1`,
			ins: `INSERT INTO marketlens_import.combatlog_npc_mechanics
				(file_key, source_game, npc_id, spell_id, ability, starts, interrupted, summons, summon_name,
				 gap_sum_ms, gap_n, debuffs, debuff_max_stack, debuff_ms_sum, debuff_n, debuff_max_ms, volleys, volley_hits)
				SELECT file_key, $2, npc_id, spell_id, ability, starts, interrupted, summons, summon_name,
				       gap_sum_ms, gap_n, debuffs, debuff_max_stack, debuff_ms_sum, debuff_n, debuff_max_ms, volleys, volley_hits
				  FROM marketlens_import.ingest_combatlog_npc_mechanics
				 WHERE file_key = $1 AND content_sha256 = $3`,
		},
	}
	for _, st := range stmts {
		if _, err := tx.Exec(ctx, st.del, fileKey); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, st.ins, fileKey, sourceGame, sha); err != nil {
			return err
		}
	}
	return nil
}

// subtractFileBossContrib subtracts fileKey's previously recorded Forever boss
// sightings from wc.combatlog_instance_boss_sightings and returns touched instance_ids.
func subtractFileBossContrib(ctx context.Context, tx pgx.Tx, fileKey string) ([]int, error) {
	rows, err := tx.Query(ctx, `
		DELETE FROM wc.combatlog_file_boss_contrib
		 WHERE file_key = $1
		RETURNING instance_id, dungeon_slug, sightings`, fileKey)
	if err != nil {
		return nil, err
	}
	type contrib struct {
		inst      int
		slug      string
		sightings int64
	}
	old, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (contrib, error) {
		var c contrib
		return c, r.Scan(&c.inst, &c.slug, &c.sightings)
	})
	if err != nil || len(old) == 0 {
		return nil, err
	}
	sort.Slice(old, func(i, j int) bool {
		if old[i].inst != old[j].inst {
			return old[i].inst < old[j].inst
		}
		return old[i].slug < old[j].slug
	})
	insts := make([]int, 0, len(old))
	for _, c := range old {
		insts = append(insts, c.inst)
		if _, err := tx.Exec(ctx, `
			UPDATE wc.combatlog_instance_boss_sightings
			   SET sightings = sightings - $3
			 WHERE instance_id = $1 AND dungeon_slug = $2`, c.inst, c.slug, c.sightings); err != nil {
			return nil, err
		}
		if _, err := tx.Exec(ctx, `
			DELETE FROM wc.combatlog_instance_boss_sightings
			 WHERE instance_id = $1 AND dungeon_slug = $2 AND sightings <= 0`, c.inst, c.slug); err != nil {
			return nil, err
		}
	}
	return insts, nil
}

// addFileBossContrib computes fileKey's Forever boss sightings per
// (instance_id, dungeon_slug), stores them in wc.combatlog_file_boss_contrib,
// adds them to wc.combatlog_instance_boss_sightings, and returns touched instance_ids.
func addFileBossContrib(ctx context.Context, tx pgx.Tx, fileKey string) ([]int, error) {
	rows, err := tx.Query(ctx, `
		SELECT i.instance_id, b.dungeon_slug, sum(i.sightings)::bigint
		  FROM marketlens_import.combatlog_npc_instances i
		  JOIN marketlens_import.forever_dungeon_bosses b ON b.npc_id = i.npc_id
		 WHERE i.file_key = $1 AND i.source_game = $2 AND i.instance_id > 1
		 GROUP BY i.instance_id, b.dungeon_slug
		 ORDER BY i.instance_id, b.dungeon_slug`, fileKey, ForeverEdition)
	if err != nil {
		return nil, err
	}
	type contrib struct {
		inst      int
		slug      string
		sightings int64
	}
	cur, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (contrib, error) {
		var c contrib
		return c, r.Scan(&c.inst, &c.slug, &c.sightings)
	})
	if err != nil || len(cur) == 0 {
		return nil, err
	}
	insts := make([]int, 0, len(cur))
	for _, c := range cur {
		insts = append(insts, c.inst)
		if _, err := tx.Exec(ctx, `
			INSERT INTO wc.combatlog_file_boss_contrib (file_key, instance_id, dungeon_slug, sightings)
			VALUES ($1, $2, $3, $4)`, fileKey, c.inst, c.slug, c.sightings); err != nil {
			return nil, err
		}
		if _, err := tx.Exec(ctx, `
			INSERT INTO wc.combatlog_instance_boss_sightings (instance_id, dungeon_slug, sightings)
			VALUES ($1, $2, $3)
			ON CONFLICT (instance_id, dungeon_slug) DO UPDATE
			   SET sightings = wc.combatlog_instance_boss_sightings.sightings + EXCLUDED.sightings`,
			c.inst, c.slug, c.sightings); err != nil {
			return nil, err
		}
	}
	return insts, nil
}

// applyIngestClassSpells copies per-generation class/spell facts from
// marketlens_import.ingest_combatlog_class_spells (when that table exists) into
// marketlens_import.combatlog_class_spells for fileKey, resolving any
// unattributed (class_file = '') rows against wc.combatlog_known_spell.
func applyIngestClassSpells(ctx context.Context, tx pgx.Tx, fileKey, sourceGame, sha string) error {
	var hasTable bool
	if err := tx.QueryRow(ctx, `SELECT to_regclass('marketlens_import.ingest_combatlog_class_spells') IS NOT NULL`).Scan(&hasTable); err != nil {
		return err
	}
	if !hasTable {
		return nil
	}
	rows, err := tx.Query(ctx, `
		SELECT class_file, level, mode, spell_id, name, periodic, events, amount, crits, low, high, overheal
		  FROM marketlens_import.ingest_combatlog_class_spells
		 WHERE file_key = $1 AND content_sha256 = $2`, fileKey, sha)
	if err != nil {
		return err
	}
	type rawRow struct {
		key ClassSpellKey
		val ClassSpellTotals
	}
	list, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (rawRow, error) {
		var x rawRow
		err := r.Scan(&x.key.ClassFile, &x.key.Level, &x.key.Mode, &x.key.SpellID, &x.key.Name, &x.key.Periodic,
			&x.val.Events, &x.val.Amount, &x.val.Crits, &x.val.Low, &x.val.High, &x.val.Overheal)
		return x, err
	})
	if err != nil {
		return err
	}

	// Clear this file's prior known-spell contribution before resolving
	// unattributed spells so a re-upload never self-bootstraps from its old generation.
	if err := updateFileSpellClasses(ctx, tx, fileKey, sourceGame, nil); err != nil {
		return err
	}

	// Resolve any unattributed spells (class_file == '') via wc.combatlog_known_spell.
	needLookup := map[int]struct{}{}
	for _, r := range list {
		if r.key.ClassFile == "" && r.key.SpellID != 0 {
			needLookup[r.key.SpellID] = struct{}{}
		}
	}
	known := map[int]string{}
	if len(needLookup) > 0 {
		ids := make([]int, 0, len(needLookup))
		for id := range needLookup {
			ids = append(ids, id)
		}
		known, err = lookupKnownSpells(ctx, tx, sourceGame, ids)
		if err != nil {
			return err
		}
	}

	merged := make(map[ClassSpellKey]ClassSpellTotals, len(list))
	for _, r := range list {
		if r.key.ClassFile == "" {
			cls, ok := known[r.key.SpellID]
			if !ok {
				continue
			}
			r.key.ClassFile = cls
		}
		if prev, ok := merged[r.key]; ok {
			prev.Events += r.val.Events
			prev.Amount += r.val.Amount
			prev.Crits += r.val.Crits
			if r.val.Low < prev.Low {
				prev.Low = r.val.Low
			}
			if r.val.High > prev.High {
				prev.High = r.val.High
			}
			prev.Overheal += r.val.Overheal
			merged[r.key] = prev
		} else {
			merged[r.key] = r.val
		}
	}
	return storeFileClassSpells(ctx, tx, fileKey, sourceGame, merged)
}

func collectCombatLogInvalidations(ctx context.Context, tx pgx.Tx, fileKey, sourceGame string) ([]string, error) {
	if sourceGame != ForeverEdition {
		return nil, nil
	}
	var keys []string

	// NPC pages touched by this file.
	rows, err := tx.Query(ctx, `SELECT name FROM marketlens_import.combatlog_npc_names WHERE file_key = $1`, fileKey)
	if err != nil {
		return nil, err
	}
	names, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, err
	}
	if len(names) > 0 {
		keys = append(keys, "skin:npc:", "skin:combatlogs")
		for _, n := range names {
			if s := slugify(n); s != "" {
				keys = append(keys, "skin:npc:"+s)
			}
		}
	}

	// Spell pages touched by NPC abilities.
	rows, err = tx.Query(ctx, `SELECT DISTINCT spell_id FROM marketlens_import.combatlog_npc_abilities WHERE file_key = $1 AND spell_id > 0`, fileKey)
	if err != nil {
		return nil, err
	}
	spells, err := pgx.CollectRows(rows, pgx.RowTo[int])
	if err != nil {
		return nil, err
	}
	for _, sp := range spells {
		keys = append(keys, fmt.Sprintf("skin:spell:%d", sp))
	}

	// Dungeon pages whose bosses or named instances appeared in this file.
	rows, err = tx.Query(ctx, `
		SELECT DISTINCT d.slug
		  FROM marketlens_import.combatlog_npc_names n
		  JOIN marketlens_import.forever_dungeon_bosses b ON b.npc_id = n.npc_id
		  JOIN marketlens_import.forever_dungeons d ON d.slug = b.dungeon_slug
		 WHERE n.file_key = $1
		UNION
		SELECT DISTINCT d.slug
		  FROM marketlens_import.combatlog_npc_places p
		  JOIN marketlens_import.forever_dungeons d ON d.name = p.map_name
		 WHERE p.file_key = $1 AND p.ui_map_id < 0`, fileKey)
	if err != nil {
		return nil, err
	}
	dSlugs, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, err
	}
	for _, ds := range dSlugs {
		keys = append(keys, "skin:dungeon:"+ds)
	}

	// Class combat tables and spell pages touched by combatlog_class_spells.
	rows, err = tx.Query(ctx, `
		SELECT DISTINCT class_file, mode, level, spell_id
		  FROM marketlens_import.combatlog_class_spells
		 WHERE file_key = $1 AND source_game = $2`, fileKey, sourceGame)
	if err != nil {
		return nil, err
	}
	type cs struct {
		cf, mode string
		lv, sp   int
	}
	csRows, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (cs, error) {
		var x cs
		return x, r.Scan(&x.cf, &x.mode, &x.lv, &x.sp)
	})
	if err != nil {
		return nil, err
	}
	if len(csRows) > 0 {
		keys = append(keys, "skin:combatlogs")
		for _, r := range csRows {
			keys = append(keys, "skin:classcombat:"+r.cf+":"+r.mode+":0")
			if r.lv != 0 {
				keys = append(keys, "skin:classcombat:"+r.cf+":"+r.mode+":"+strconv.Itoa(r.lv))
			}
			if r.sp > 0 {
				keys = append(keys, fmt.Sprintf("skin:spell:%d", r.sp))
			}
		}
	}
	return keys, nil
}
