package serve

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

// refreshFresh fills the small tables the homepage and the auction list read.
// The scans run here, not on the request.
func refreshFresh(ctx context.Context, pool *pgxpool.Pool) (int64, error) {
	tag, err := pool.Exec(ctx, `INSERT INTO wc.serve_source_fresh (edition, armory_at)
		SELECT source_game, floor(extract(epoch FROM max(fetched_at)))::bigint
		  FROM marketlens_import.character_armory_profiles
		 GROUP BY source_game
		ON CONFLICT (edition) DO UPDATE SET armory_at = EXCLUDED.armory_at`)
	if err != nil {
		return 0, err
	}
	n := tag.RowsAffected()
	if _, err := pool.Exec(ctx, `INSERT INTO wc.serve_source_fresh (edition, armory_at)
		SELECT 'forever', floor(extract(epoch FROM max(fetched_at)))::bigint
		  FROM marketlens_import.forever_armory_profiles
		ON CONFLICT (edition) DO UPDATE SET armory_at = EXCLUDED.armory_at`); err != nil && !missingRelation(err) {
		return n, err
	}
	if _, err := pool.Exec(ctx, `INSERT INTO wc.serve_source_fresh (edition, roster_at)
		SELECT source_game, floor(extract(epoch FROM max(stored_at)))::bigint
		  FROM marketlens_import.guild_roster_snapshots
		 GROUP BY source_game
		ON CONFLICT (edition) DO UPDATE SET roster_at = EXCLUDED.roster_at`); err != nil && !missingRelation(err) {
		return n, err
	}
	if _, err := pool.Exec(ctx, `INSERT INTO wc.serve_source_fresh (edition, recent_inspects)
		WITH mx AS (
			SELECT source_game, max(captured_at) AS max_t
			  FROM marketlens_import.character_inspects
			 GROUP BY source_game
		)
		SELECT i.source_game, count(DISTINCT i.guid)::bigint
		  FROM marketlens_import.character_inspects i
		  JOIN mx ON mx.source_game = i.source_game
		 WHERE i.captured_at >= mx.max_t - 14 * 86400
		 GROUP BY i.source_game
		ON CONFLICT (edition) DO UPDATE SET recent_inspects = EXCLUDED.recent_inspects`); err != nil && !missingRelation(err) {
		return n, err
	}
	if _, err := pool.Exec(ctx, `DELETE FROM wc.serve_pop_game`); err != nil {
		return n, err
	}
	if _, err := pool.Exec(ctx, `INSERT INTO wc.serve_pop_game (edition, game, last_t)
		SELECT d.source_game, p.game, max(p.t)::bigint
		  FROM marketlens_import.pop_samples p
		  JOIN marketlens_import.datasets d ON d.game = p.game
		 GROUP BY d.source_game, p.game`); err != nil && !missingRelation(err) {
		return n, err
	}
	if _, err := pool.Exec(ctx, `DELETE FROM wc.serve_item_game`); err != nil {
		return n, err
	}
	tag, err = pool.Exec(ctx, `INSERT INTO wc.serve_item_game (game, updated_at, n)
		SELECT game, coalesce(max(updated_at), ''), count(*)::int
		  FROM marketlens_import.items
		 GROUP BY game`)
	if err != nil {
		if missingRelation(err) {
			return n, nil
		}
		return n, err
	}
	n += tag.RowsAffected()
	// 30 days, the same window as store.CensusZones.
	if tag, err = pool.Exec(ctx, `SELECT wc.serve_refresh_realm_games()`); err != nil {
		if missingObject(err) {
			return n, nil
		}
		return n, err
	}
	n += tag.RowsAffected()
	if tag, err = pool.Exec(ctx, `SELECT wc.serve_refresh_zones(2592000)`); err != nil {
		if missingObject(err) {
			return n, nil
		}
		return n, err
	}
	return n + tag.RowsAffected(), nil
}

func missingObject(err error) bool {
	var pe *pgconn.PgError
	return missingRelation(err) || (errors.As(err, &pe) && pe.Code == "42883")
}
