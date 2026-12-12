package census

import (
	"context"
	"fmt"
	"sort"
	"strconv"

	"github.com/jackc/pgx/v5"

	"wowcensus.io/go-site/internal/worker/feed"
)

// Consumer is the census feed consumer (wc.feed_consumer 'census',
// kinds character and collection). Schema: db/migrations/1004_census_member.sql.
const Consumer = "census"

// CollectionChunk bounds the identities one collection reconcile recomputes
// per pass; a larger collection keeps its item pending and continues.
const CollectionChunk = 200

// Apply recomputes the census members of a claimed batch inside the feed
// transaction (wc.census_apply), and reconciles collection-level changes in
// bounded chunks.
func Apply(ctx context.Context, tx pgx.Tx, items []feed.Item) error {
	byEdition := map[string][]int64{}
	var collections []feed.Item
	for _, it := range items {
		switch it.Kind {
		case "character":
			id, err := strconv.ParseInt(it.Key, 10, 64)
			if err != nil {
				return fmt.Errorf("census: character key %q is not an identity id", it.Key)
			}
			byEdition[it.Edition] = append(byEdition[it.Edition], id)
		case "collection":
			collections = append(collections, it)
		default:
			return fmt.Errorf("census: unexpected kind %q", it.Kind)
		}
	}
	editions := make([]string, 0, len(byEdition))
	for e := range byEdition {
		editions = append(editions, e)
	}
	sort.Strings(editions)
	for _, e := range editions {
		ids := byEdition[e]
		sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })
		if err := applyIDs(ctx, tx, e, ids); err != nil {
			return err
		}
	}
	// Re-emitting a collection locks its feed_pending row. Do it after the
	// character work, so ingestion cannot wait on that row throughout a census
	// batch (production blocker: census PID 88550, transaction 585925).
	for i, it := range collections {
		if i == 0 {
			if err := reconcileCollection(ctx, tx, it.Edition, it.Key); err != nil {
				return err
			}
		} else if err := feed.Emit(ctx, tx, "collection", it.Edition, []string{it.Key}); err != nil {
			return err
		}
	}
	return nil
}

// reconcileCollection recomputes every identity with rows in one raw
// collection (its datasets membership, alias or sweep facts changed), at most
// CollectionChunk per pass. While identities remain it re-emits its own item,
// which keeps it pending (its version moves on) for the next pass.
func reconcileCollection(ctx context.Context, tx pgx.Tx, edition, game string) error {
	var after int64
	if err := tx.QueryRow(ctx, `INSERT INTO wc.census_collection_cursor (edition, game) VALUES ($1, $2)
		ON CONFLICT (edition, game) DO UPDATE SET after = wc.census_collection_cursor.after RETURNING after`,
		edition, game).Scan(&after); err != nil {
		return err
	}
	var hasIngest bool
	if err := tx.QueryRow(ctx, `SELECT to_regclass('marketlens_import.ingest_character_identity') IS NOT NULL`).Scan(&hasIngest); err != nil {
		return err
	}
	rows, err := tx.Query(ctx, collectionQuery(hasIngest), edition, game, after, CollectionChunk)
	if err != nil {
		return err
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[int64])
	if err != nil {
		return err
	}
	if len(ids) > 0 {
		if err := applyIDs(ctx, tx, edition, ids); err != nil {
			return fmt.Errorf("reconcile %s: %w", game, err)
		}
	}
	if len(ids) < CollectionChunk {
		_, err := tx.Exec(ctx, `DELETE FROM wc.census_collection_cursor WHERE edition = $1 AND game = $2`, edition, game)
		return err
	}
	if _, err := tx.Exec(ctx, `UPDATE wc.census_collection_cursor SET after = $3 WHERE edition = $1 AND game = $2`,
		edition, game, ids[len(ids)-1]); err != nil {
		return err
	}
	return feed.Emit(ctx, tx, "collection", edition, []string{game})
}

func collectionQuery(hasIngest bool) string {
	// Bound every union input, not just its final output. A global LIMIT after
	// UNION otherwise materializes/deduplicates the entire remaining collection
	// on every 200-identity page. Each branch's first K unique ids contains every
	// id that could appear in the union's first K unique ids.
	src := `(SELECT DISTINCT id FROM wc.legacy_identity WHERE source_game = $1 AND game = $2 AND id > $3 ORDER BY id LIMIT $4)
	 UNION (SELECT DISTINCT identity FROM wc.census_member WHERE edition = $1 AND game = $2 AND identity > $3 ORDER BY identity LIMIT $4)`
	if hasIngest {
		src += ` UNION (SELECT DISTINCT identity_id FROM marketlens_import.ingest_character_identity
		 WHERE source_game = $1 AND game = $2 AND identity_id > $3 ORDER BY identity_id LIMIT $4)`
	}
	return `SELECT id FROM (` + src + `) x ORDER BY id LIMIT $4`
}

// applyIDs recomputes the census members of ids (wc.census_apply), then the
// state derived from them: realm winners, guild activity and sighting days
// (wc.census_apply_derived, migration 1007), and the homepage activity of
// those rows (wc.census_apply_activity, migration 1008).
func applyIDs(ctx context.Context, tx pgx.Tx, edition string, ids []int64) error {
	if _, err := tx.Exec(ctx, `SELECT wc.census_apply($1, $2)`, edition, ids); err != nil {
		return fmt.Errorf("census: apply %s: %w", edition, err)
	}
	if _, err := tx.Exec(ctx, `SELECT wc.census_apply_derived($1, $2)`, edition, ids); err != nil {
		return fmt.Errorf("census: derived %s: %w", edition, err)
	}
	// WoW: Forever guilds merged across collector realms (migration 1011).
	if _, err := tx.Exec(ctx, `SELECT wc.census_apply_guild_scope($1, $2)`, edition, ids); err != nil {
		return fmt.Errorf("census: guild scope %s: %w", edition, err)
	}
	// Each raw collection's newest row, for the realm-list windows (migration 1010).
	if _, err := tx.Exec(ctx, `SELECT wc.census_apply_game_latest($1, $2)`, edition, ids); err != nil {
		return fmt.Errorf("census: game latest %s: %w", edition, err)
	}
	// Homepage activity from the same source rows (migration 1008).
	if _, err := tx.Exec(ctx, `SELECT wc.census_apply_activity($1)`, edition); err != nil {
		return fmt.Errorf("census: activity %s: %w", edition, err)
	}
	// Pages that read the counters this batch just wrote. Guild roster keys are
	// invalidated by the trigger on wc.census_cnt_guild (migration 3004).
	return feed.Invalidate(ctx, tx, "page", []string{
		"skin:census3:" + edition,
		"skin:realms2:" + edition,
		"skin:combos:" + edition,
		"skin:geography:" + edition,
		"skin:guildsindex:" + edition,
		"censusjson:" + edition,
		"skin:home",
	})
}
