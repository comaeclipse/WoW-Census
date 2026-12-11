package dungeon

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"
)

// refreshInstances recomputes the resolved WoW: Forever dungeon name for each
// given instance_id (> 1) from wc.combatlog_instance_run_map (rank 0) and
// wc.combatlog_instance_boss_sightings (rank 1). Only when an instance's
// resolved name changes does it update marketlens_import.combatlog_npc_places
// for ui_map_id = -instance_id.
//
// Returns page cache invalidation keys for any NPCs whose places changed.
func refreshInstances(ctx context.Context, tx pgx.Tx, instanceIDs []int) ([]string, error) {
	ids, err := lockInstances(ctx, tx, instanceIDs)
	if err != nil || len(ids) == 0 {
		return nil, err
	}
	var dirty []string
	for _, inst := range ids {
		var oldName string
		err := tx.QueryRow(ctx, `SELECT map_name FROM wc.combatlog_instance_name WHERE instance_id = $1`, inst).Scan(&oldName)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return nil, err
		}
		hasOld := err == nil

		newName, hasNew, err := resolveInstanceName(ctx, tx, inst)
		if err != nil {
			return nil, err
		}
		if hasOld == hasNew && oldName == newName {
			continue
		}
		if !hasNew {
			if _, err := tx.Exec(ctx, `DELETE FROM wc.combatlog_instance_name WHERE instance_id = $1`, inst); err != nil {
				return nil, err
			}
			keys, err := deleteInstancePlaces(ctx, tx, inst)
			if err != nil {
				return nil, err
			}
			dirty = append(dirty, keys...)
			continue
		}
		if _, err := tx.Exec(ctx, `INSERT INTO wc.combatlog_instance_name (instance_id, map_name) VALUES ($1, $2)
			ON CONFLICT (instance_id) DO UPDATE SET map_name = EXCLUDED.map_name`, inst, newName); err != nil {
			return nil, err
		}
		keys, err := syncInstancePlaces(ctx, tx, inst, newName)
		if err != nil {
			return nil, err
		}
		dirty = append(dirty, keys...)
	}
	return dirty, nil
}

// resolveInstanceName picks the winning dungeon name for instance_id > 1:
// rank 0: dungeon_run_kills (wc.combatlog_instance_run_map, highest kill_count then name)
// rank 1: journal boss sightings (wc.combatlog_instance_boss_sightings joined with forever_dungeons)
func resolveInstanceName(ctx context.Context, tx pgx.Tx, inst int) (string, bool, error) {
	var name string
	err := tx.QueryRow(ctx, `
		SELECT dungeon FROM wc.combatlog_instance_run_map
		 WHERE instance_id = $1 AND kill_count > 0
		 ORDER BY kill_count DESC, dungeon ASC
		 LIMIT 1`, inst).Scan(&name)
	if err == nil {
		return name, true, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return "", false, err
	}
	err = tx.QueryRow(ctx, `
		SELECT d.name
		  FROM wc.combatlog_instance_boss_sightings s
		  JOIN marketlens_import.forever_dungeons d ON d.slug = s.dungeon_slug
		 WHERE s.instance_id = $1 AND s.sightings > 0
		 ORDER BY s.sightings DESC, d.name ASC
		 LIMIT 1`, inst).Scan(&name)
	if err == nil {
		return name, true, nil
	}
	if errors.Is(err, pgx.ErrNoRows) {
		return "", false, nil
	}
	return "", false, err
}

func deleteInstancePlaces(ctx context.Context, tx pgx.Tx, inst int) ([]string, error) {
	rows, err := tx.Query(ctx, `
		DELETE FROM marketlens_import.combatlog_npc_places
		 WHERE source_game = $1 AND ui_map_id = $2
		RETURNING npc_id`, ForeverEdition, -inst)
	if err != nil {
		return nil, err
	}
	npcIDs, err := pgx.CollectRows(rows, pgx.RowTo[int])
	if err != nil {
		return nil, err
	}
	if len(npcIDs) == 0 {
		return nil, nil
	}
	return npcInvalidationKeys(ctx, tx, ForeverEdition, npcIDs)
}

func syncInstancePlaces(ctx context.Context, tx pgx.Tx, inst int, mapName string) ([]string, error) {
	neg := -inst
	var touched []int

	// Remove any stale -inst rows whose instance or level row no longer exists.
	rows, err := tx.Query(ctx, `
		DELETE FROM marketlens_import.combatlog_npc_places p
		 WHERE p.source_game = $1 AND p.ui_map_id = $2
		   AND NOT EXISTS (
		       SELECT 1 FROM marketlens_import.combatlog_npc_instances i
		        WHERE i.file_key = p.file_key AND i.npc_id = p.npc_id
		          AND i.source_game = $1 AND i.instance_id = $3
		          AND EXISTS (SELECT 1 FROM marketlens_import.combatlog_npc_levels l
		                       WHERE l.file_key = i.file_key AND l.npc_id = i.npc_id)
		   )
		RETURNING p.npc_id`, ForeverEdition, neg, inst)
	if err != nil {
		return nil, err
	}
	delIDs, err := pgx.CollectRows(rows, pgx.RowTo[int])
	if err != nil {
		return nil, err
	}
	touched = append(touched, delIDs...)

	// Upsert current rows for this single instance_id.
	rows, err = tx.Query(ctx, `
		INSERT INTO marketlens_import.combatlog_npc_places
			(file_key, source_game, npc_id, ui_map_id, map_name, sightings)
		SELECT i.file_key, i.source_game, i.npc_id, $2, $3, i.sightings
		  FROM marketlens_import.combatlog_npc_instances i
		 WHERE i.source_game = $1 AND i.instance_id = $4
		   AND EXISTS (SELECT 1 FROM marketlens_import.combatlog_npc_levels l
		                WHERE l.file_key = i.file_key AND l.npc_id = i.npc_id)
		ON CONFLICT (file_key, npc_id, ui_map_id) DO UPDATE
		   SET map_name = EXCLUDED.map_name, sightings = EXCLUDED.sightings
		 WHERE (combatlog_npc_places.map_name, combatlog_npc_places.sightings)
		       IS DISTINCT FROM (EXCLUDED.map_name, EXCLUDED.sightings)
		RETURNING npc_id`, ForeverEdition, neg, mapName, inst)
	if err != nil {
		return nil, err
	}
	upIDs, err := pgx.CollectRows(rows, pgx.RowTo[int])
	if err != nil {
		return nil, err
	}
	touched = append(touched, upIDs...)
	if len(touched) == 0 {
		return nil, nil
	}
	return npcInvalidationKeys(ctx, tx, ForeverEdition, touched)
}

// syncFileInstancePlaces refreshes ONLY one Forever file's negative ui_map_id
// rows in combatlog_npc_places against wc.combatlog_instance_name.
func syncFileInstancePlaces(ctx context.Context, tx pgx.Tx, fileKey string) error {
	if _, err := tx.Exec(ctx, `
		DELETE FROM marketlens_import.combatlog_npc_places
		 WHERE file_key = $1 AND source_game = $2 AND ui_map_id < 0`, fileKey, ForeverEdition); err != nil {
		return err
	}
	_, err := tx.Exec(ctx, `
		INSERT INTO marketlens_import.combatlog_npc_places
			(file_key, source_game, npc_id, ui_map_id, map_name, sightings)
		SELECT i.file_key, i.source_game, i.npc_id, -i.instance_id, n.map_name, i.sightings
		  FROM marketlens_import.combatlog_npc_instances i
		  JOIN wc.combatlog_instance_name n ON n.instance_id = i.instance_id
		 WHERE i.file_key = $1 AND i.source_game = $2 AND i.instance_id > 1
		   AND EXISTS (SELECT 1 FROM marketlens_import.combatlog_npc_levels l
		                WHERE l.file_key = i.file_key AND l.npc_id = i.npc_id)
		ON CONFLICT (file_key, npc_id, ui_map_id) DO UPDATE
		   SET map_name = EXCLUDED.map_name, sightings = EXCLUDED.sightings`, fileKey, ForeverEdition)
	return err
}

func npcInvalidationKeys(ctx context.Context, tx pgx.Tx, sourceGame string, npcIDs []int) ([]string, error) {
	if sourceGame != ForeverEdition || len(npcIDs) == 0 {
		return nil, nil
	}
	rows, err := tx.Query(ctx, `
		SELECT DISTINCT name FROM marketlens_import.combatlog_npc_names
		 WHERE source_game = $1 AND npc_id = ANY($2)`, sourceGame, npcIDs)
	if err != nil {
		return nil, err
	}
	names, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, err
	}
	keys := make([]string, 0, len(names)+2)
	keys = append(keys, "skin:npc:", "skin:combatlogs")
	for _, name := range names {
		if s := slugify(name); s != "" {
			keys = append(keys, "skin:npc:"+s)
		}
	}
	return keys, nil
}
