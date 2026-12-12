package census

import (
	"bytes"
	"context"
	"fmt"
	"github.com/jackc/pgx/v5"
	"sort"
	"time"
	"wowcensus.io/go-site/internal/worker/feed"
)

type collectionProgress struct {
	phase      string
	key        *string
	after      int64
	definition []byte
}

// Only eligibility, aliases and realm definitions can invalidate every member.
// Capture timestamps, population samples and sweep counters cannot. Their own
// serving consumers still receive the original collection event.
func collectionDefinition(ctx context.Context, tx pgx.Tx, edition, game string) ([]byte, error) {
	var value []byte
	err := tx.QueryRow(ctx, `SELECT jsonb_build_object(
	 'dataset',(SELECT source_game FROM marketlens_import.datasets WHERE game=$1),
	 'alias',(SELECT alias FROM wc.collection_alias WHERE old_game=$1),
	 'realm',(SELECT to_jsonb(r) FROM marketlens_import.census_collection_realms r WHERE game=$1))`, game).Scan(&value)
	return value, err
}

func collectionSourceQuery(phase string, after bool) string {
	table, id := "wc.legacy_identity", "id"
	if phase == "native" {
		table, id = "marketlens_import.ingest_character_identity", "identity_id"
	}
	query := `SELECT ` + id + `,character_key FROM ` + table + ` WHERE source_game=$1 AND game=$2`
	if after {
		return query + ` AND character_key>$3 ORDER BY character_key LIMIT $4`
	}
	return query + ` ORDER BY character_key LIMIT $3`
}

// Each source walks its existing (source_game,game,character_key) or
// (game,source_game,character_key) index. Never scan the global identity range
// to find one collection's next 200 ids. Reprocessing the same identity in two
// sources is safe because applyIDs diffs current contributions transactionally.
func reconcileCollection(ctx context.Context, tx pgx.Tx, edition, game string) error {
	ctx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	if _, err := tx.Exec(ctx, `SET LOCAL statement_timeout='3500ms'; SET LOCAL lock_timeout='500ms'; SET LOCAL idle_in_transaction_session_timeout='5s'`); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended('census-collection:'||$1||':'||$2,0))`, edition, game); err != nil {
		return err
	}
	var p collectionProgress
	err := tx.QueryRow(ctx, `SELECT phase,after_key,after,definition FROM wc.census_collection_cursor WHERE edition=$1 AND game=$2 FOR UPDATE`, edition, game).Scan(&p.phase, &p.key, &p.after, &p.definition)
	if err == pgx.ErrNoRows {
		current, err := collectionDefinition(ctx, tx, edition, game)
		if err != nil {
			return err
		}
		var prior []byte
		err = tx.QueryRow(ctx, `SELECT definition FROM wc.census_collection_applied WHERE edition=$1 AND game=$2`, edition, game).Scan(&prior)
		if err != nil && err != pgx.ErrNoRows {
			return err
		}
		if bytes.Equal(current, prior) {
			return nil
		}
		p = collectionProgress{phase: "legacy", definition: current}
		if _, err = tx.Exec(ctx, `INSERT INTO wc.census_collection_cursor(edition,game,definition) VALUES($1,$2,$3)`, edition, game, current); err != nil {
			return err
		}
	} else if err != nil {
		return err
	}
	// Cursors that existed before migration 1034 have no captured definition.
	if p.definition == nil {
		p.definition, err = collectionDefinition(ctx, tx, edition, game)
		if err != nil {
			return err
		}
	}
	for {
		var ids []int64
		var n int
		switch p.phase {
		case "legacy", "native":
			if p.phase == "native" {
				var exists bool
				if err = tx.QueryRow(ctx, `SELECT to_regclass('marketlens_import.ingest_character_identity') IS NOT NULL`).Scan(&exists); err != nil {
					return err
				}
				if !exists {
					p.phase = "applied"
					p.key = nil
					continue
				}
			}
			args := []any{edition, game, CollectionChunk}
			if p.key != nil {
				args = []any{edition, game, *p.key, CollectionChunk}
			}
			rows, err := tx.Query(ctx, collectionSourceQuery(p.phase, p.key != nil), args...)
			if err != nil {
				return err
			}
			for rows.Next() {
				var id int64
				var key string
				if err = rows.Scan(&id, &key); err != nil {
					rows.Close()
					return err
				}
				ids = append(ids, id)
				p.key = &key
				n++
			}
			rows.Close()
			if err = rows.Err(); err != nil {
				return err
			}
			if n < CollectionChunk {
				if p.phase == "legacy" {
					p.phase = "native"
				} else {
					p.phase = "applied"
				}
				p.key = nil
				p.after = 0
			}
		case "applied":
			rows, err := tx.Query(ctx, `SELECT DISTINCT m.identity FROM wc.census_member_s m
			 WHERE m.edition=$1 AND m.game=(SELECT id FROM wc.word WHERE w=$2) AND m.identity>$3
			 ORDER BY m.identity LIMIT $4`, edition, game, p.after, CollectionChunk)
			if err != nil {
				return err
			}
			ids, err = pgx.CollectRows(rows, pgx.RowTo[int64])
			if err != nil {
				return err
			}
			n = len(ids)
			if n > 0 {
				p.after = ids[n-1]
			}
			if n < CollectionChunk {
				p.phase = "done"
			}
		default:
			return fmt.Errorf("census: invalid collection phase %s", p.phase)
		}
		if n > 0 {
			sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })
			unique := ids[:0]
			for _, id := range ids {
				if len(unique) == 0 || unique[len(unique)-1] != id {
					unique = append(unique, id)
				}
			}
			if err = applyIDs(ctx, tx, edition, unique); err != nil {
				return fmt.Errorf("reconcile %s: %w", game, err)
			}
			// Share the bounded definition walk. The rolling consumer may be
			// disabled or absent, in which case feed_emit queues nothing.
			if _, err = tx.Exec(ctx, `SELECT wc.feed_emit('rolling_identity',$1,$2::bigint[]::text[])`, edition, unique); err != nil {
				return fmt.Errorf("queue rolling collection %s: %w", game, err)
			}
		}
		if p.phase == "done" {
			if _, err = tx.Exec(ctx, `INSERT INTO wc.census_collection_applied(edition,game,definition) VALUES($1,$2,$3)
			 ON CONFLICT(edition,game) DO UPDATE SET definition=excluded.definition,applied_at=now()
			 WHERE census_collection_applied.definition IS DISTINCT FROM excluded.definition`, edition, game, p.definition); err != nil {
				return err
			}
			if _, err = tx.Exec(ctx, `DELETE FROM wc.census_collection_cursor WHERE edition=$1 AND game=$2`, edition, game); err != nil {
				return err
			}
			latest, err := collectionDefinition(ctx, tx, edition, game)
			if err != nil {
				return err
			}
			if !bytes.Equal(latest, p.definition) {
				return feed.Emit(ctx, tx, "collection", edition, []string{game})
			}
			return nil
		}
		if n == 0 {
			continue
		} // Skip empty sources without creating another job pass.
		if _, err = tx.Exec(ctx, `UPDATE wc.census_collection_cursor SET phase=$3,after_key=$4,after=$5,definition=$6 WHERE edition=$1 AND game=$2`, edition, game, p.phase, p.key, p.after, p.definition); err != nil {
			return err
		}
		// Acknowledgement happens after this re-emission, keeping exactly this
		// collection pending. Other collections are not claimed/re-emitted here.
		return feed.Emit(ctx, tx, "collection", edition, []string{game})
	}
}
