package serve

import (
	"context"
	"errors"
	"sort"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"wowcensus.io/go-site/internal/worker/sched"
)

// Bounds of one serve_page_fresh run (migration 3012).
const (
	freshReadLimit = 5000             // change-log rows read per round
	freshKeyBatch  = 100              // collections, games or editions per transaction
	freshBudget    = 20 * time.Second // a run starts no new round after this
	zoneWindow     = 2592000          // 30 days, the window store.CensusZones uses
)

// refreshFresh keeps the small tables the homepage, census and auction pages
// read. Freshness values are index probes. Everything else is folded from
// wc.serve_fresh_change, which statement triggers append to: item counts by
// exact deltas, and zone, realm-list, population and recent-inspect rows
// recomputed only for what changed. Rows are written only where they differ.
func refreshFresh(ctx context.Context, pool *pgxpool.Pool) (int64, error) {
	// While another bootstrap holds the slot or the server is under
	// pressure, item deltas wait in the log and everything else still folds.
	n, err := bootstrapItems(ctx, pool)
	if err != nil && !errors.Is(err, sched.ErrDeferred) {
		return n, err
	}
	k, err := probeFreshness(ctx, pool)
	n += k
	if err != nil {
		return n, err
	}
	deadline := time.Now().Add(freshBudget)
	for time.Now().Before(deadline) {
		k, more, err := foldFresh(ctx, pool)
		n += k
		if err != nil || !more {
			return n, err
		}
	}
	return n, nil
}

// probeFreshness reads the newest Armory fetch per edition (one probe of the
// freshness index each) and the newest roster snapshot.
func probeFreshness(ctx context.Context, pool *pgxpool.Pool) (int64, error) {
	var n int64
	stmts := []string{
		`INSERT INTO wc.serve_source_fresh AS t (edition, armory_at)
		 WITH RECURSIVE e AS (
		     (SELECT source_game FROM marketlens_import.character_armory_profiles ORDER BY source_game LIMIT 1)
		     UNION ALL
		     SELECT (SELECT p.source_game FROM marketlens_import.character_armory_profiles p
		              WHERE p.source_game > e.source_game ORDER BY p.source_game LIMIT 1)
		       FROM e WHERE e.source_game IS NOT NULL
		 )
		 SELECT e.source_game, (SELECT floor(extract(epoch FROM p.fetched_at))::bigint
		                          FROM marketlens_import.character_armory_profiles p
		                         WHERE p.source_game = e.source_game
		                         ORDER BY p.fetched_at DESC NULLS LAST LIMIT 1)
		   FROM e WHERE e.source_game IS NOT NULL
		 ON CONFLICT (edition) DO UPDATE SET armory_at = EXCLUDED.armory_at
		  WHERE t.armory_at IS DISTINCT FROM EXCLUDED.armory_at`,
		`INSERT INTO wc.serve_source_fresh AS t (edition, armory_at)
		 SELECT 'forever', floor(extract(epoch FROM fetched_at))::bigint
		   FROM marketlens_import.forever_armory_profiles
		  ORDER BY fetched_at DESC NULLS LAST LIMIT 1
		 ON CONFLICT (edition) DO UPDATE SET armory_at = EXCLUDED.armory_at
		  WHERE t.armory_at IS DISTINCT FROM EXCLUDED.armory_at`,
		// A handful of rows; the payloads are TOASTed and not read.
		`INSERT INTO wc.serve_source_fresh AS t (edition, roster_at)
		 SELECT source_game, floor(extract(epoch FROM max(stored_at)))::bigint
		   FROM marketlens_import.guild_roster_snapshots
		  GROUP BY source_game
		 ON CONFLICT (edition) DO UPDATE SET roster_at = EXCLUDED.roster_at
		  WHERE t.roster_at IS DISTINCT FROM EXCLUDED.roster_at`,
	}
	for _, q := range stmts {
		tag, err := pool.Exec(ctx, q)
		if err != nil {
			if missingRelation(err) {
				continue
			}
			return n, err
		}
		n += tag.RowsAffected()
	}
	return n, nil
}

// bootstrapItems sets wc.serve_item_game once, one game per short
// REPEATABLE READ transaction: the game's count and newest updated_at come
// from its (game, id) and (game, updated_at) indexes, and the transaction
// deletes exactly the 'items' change-log rows of that game its snapshot sees
// (they are already in the count). Rows committed later stay for the fold.
// Finished games are recorded ('items:<game>'), so a paused or interrupted
// bootstrap resumes where it stopped; it holds the server-wide bootstrap slot
// while it runs and yields to budget pressure between games.
func bootstrapItems(ctx context.Context, pool *pgxpool.Pool) (int64, error) {
	var done, exists bool
	if err := pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM wc.serve_fresh_state WHERE name = 'items'),
		to_regclass('marketlens_import.items') IS NOT NULL`).Scan(&done, &exists); err != nil || done {
		return 0, err
	}
	release, err := sched.HoldBootstrap(ctx)
	if err != nil {
		return 0, err
	}
	defer release()
	var n int64
	deadline := time.Now().Add(freshBudget)
	// Every game, by skip scan of (game, id); a game created after this
	// snapshot has only post-trigger rows, which the change log counts.
	var games []string
	if exists {
		rows, err := pool.Query(ctx, `WITH RECURSIVE g AS (
			  (SELECT game FROM marketlens_import.items ORDER BY game LIMIT 1)
			  UNION ALL
			  SELECT (SELECT i.game FROM marketlens_import.items i WHERE i.game > g.game ORDER BY i.game LIMIT 1)
			    FROM g WHERE g.game IS NOT NULL)
			SELECT g.game FROM g WHERE g.game IS NOT NULL
			   AND NOT EXISTS (SELECT 1 FROM wc.serve_fresh_state s WHERE s.name = 'items:' || g.game)`)
		if err != nil {
			return 0, err
		}
		games, err = pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			return 0, err
		}
	}
	for _, game := range games {
		if time.Now().After(deadline) {
			return n, nil
		}
		if err := sched.Yield(ctx); err != nil {
			return n, err
		}
		err := pgx.BeginTxFunc(ctx, pool, pgx.TxOptions{IsoLevel: pgx.RepeatableRead}, func(tx pgx.Tx) error {
			if _, err := tx.Exec(ctx, `SET LOCAL statement_timeout = '10s'`); err != nil {
				return err
			}
			tag, err := tx.Exec(ctx, `INSERT INTO wc.serve_item_game AS t (game, updated_at, n)
				SELECT $1, coalesce((SELECT i.updated_at FROM marketlens_import.items i
				                      WHERE i.game = $1 AND i.updated_at IS NOT NULL
				                      ORDER BY i.updated_at DESC LIMIT 1), ''),
				       (SELECT count(*)::int FROM marketlens_import.items i WHERE i.game = $1)
				ON CONFLICT (game) DO UPDATE SET n = EXCLUDED.n, updated_at = EXCLUDED.updated_at
				 WHERE (t.n, t.updated_at) IS DISTINCT FROM (EXCLUDED.n, EXCLUDED.updated_at)`, game)
			if err != nil {
				return err
			}
			n += tag.RowsAffected()
			if _, err := tx.Exec(ctx, `DELETE FROM wc.serve_fresh_change WHERE kind = 'items' AND game = $1`, game); err != nil {
				return err
			}
			_, err = tx.Exec(ctx, `INSERT INTO wc.serve_fresh_state (name) VALUES ('items:' || $1)`, game)
			return err
		})
		if err != nil {
			return n, err
		}
	}
	// Every game with items is counted. Rows for games that have none left
	// are removed, and so are their pending deltas; then the fold takes over.
	err = pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `DELETE FROM wc.serve_item_game t
			 WHERE NOT EXISTS (SELECT 1 FROM wc.serve_fresh_state s WHERE s.name = 'items:' || t.game)`)
		if err != nil {
			return err
		}
		n += tag.RowsAffected()
		gone := `DELETE FROM wc.serve_fresh_change c WHERE c.kind = 'items'
			   AND NOT EXISTS (SELECT 1 FROM wc.serve_fresh_state s WHERE s.name = 'items:' || c.game)`
		if exists {
			gone += ` AND NOT EXISTS (SELECT 1 FROM marketlens_import.items i WHERE i.game = c.game)`
		}
		if _, err := tx.Exec(ctx, gone); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `DELETE FROM wc.serve_fresh_state WHERE name LIKE 'items:%'`); err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `INSERT INTO wc.serve_fresh_state (name) VALUES ('items')`)
		return err
	})
	return n, err
}

type freshKey struct{ kind, edition, game string }

// foldFresh reads one round of the change log and applies it in transactions
// of at most freshKeyBatch keys of one kind and edition, each deleting
// exactly the log rows it applied. Rows committed later, even with lower ids,
// are read by a later round.
func foldFresh(ctx context.Context, pool *pgxpool.Pool) (n int64, more bool, err error) {
	// Item deltas wait until the bootstrap has counted every game.
	rows, err := pool.Query(ctx, `SELECT id, kind, edition, game, dn FROM wc.serve_fresh_change
		 WHERE kind <> 'items' OR EXISTS (SELECT 1 FROM wc.serve_fresh_state WHERE name = 'items')
		 ORDER BY id LIMIT $1`, freshReadLimit)
	if err != nil {
		return 0, false, err
	}
	ids := map[freshKey][]int64{}
	delta := map[freshKey]int64{}
	read := 0
	for rows.Next() {
		var id, dn int64
		var k freshKey
		if err := rows.Scan(&id, &k.kind, &k.edition, &k.game, &dn); err != nil {
			rows.Close()
			return 0, false, err
		}
		ids[k] = append(ids[k], id)
		delta[k] += dn
		read++
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return 0, false, err
	}
	keys := make([]freshKey, 0, len(ids))
	for k := range ids {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool {
		a, b := keys[i], keys[j]
		if a.kind != b.kind {
			return a.kind < b.kind
		}
		if a.edition != b.edition {
			return a.edition < b.edition
		}
		return a.game < b.game
	})
	for len(keys) > 0 {
		end := 1
		for end < len(keys) && end < freshKeyBatch && keys[end].kind == keys[0].kind && keys[end].edition == keys[0].edition {
			end++
		}
		k, err := applyFresh(ctx, pool, keys[:end], ids, delta)
		n += k
		if err != nil {
			return n, false, err
		}
		keys = keys[end:]
	}
	return n, read > 0, nil
}

func applyFresh(ctx context.Context, pool *pgxpool.Pool, batch []freshKey, ids map[freshKey][]int64, delta map[freshKey]int64) (int64, error) {
	var n int64
	err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		kind, edition := batch[0].kind, batch[0].edition
		names := make([]string, len(batch))
		dns := make([]int64, len(batch))
		var done []int64
		for i, k := range batch {
			names[i] = k.game
			if kind == "inspects" {
				names[i] = k.edition
			}
			dns[i] = delta[k]
			done = append(done, ids[k]...)
		}
		switch kind {
		case "zone":
			if err := tx.QueryRow(ctx, `SELECT wc.serve_zone_apply($1, $2, $3)`, edition, names, int64(zoneWindow)).Scan(&n); err != nil {
				return err
			}
		case "realm":
			if err := tx.QueryRow(ctx, `SELECT wc.serve_realm_apply($1, $2)`, edition, names).Scan(&n); err != nil {
				return err
			}
		case "pop":
			if err := tx.QueryRow(ctx, `SELECT wc.serve_pop_apply($1)`, names).Scan(&n); err != nil {
				return err
			}
		case "inspects":
			if err := tx.QueryRow(ctx, `SELECT wc.serve_inspects_apply($1)`, names).Scan(&n); err != nil {
				return err
			}
		case "items":
			tag, err := tx.Exec(ctx, `INSERT INTO wc.serve_item_game AS t (game, updated_at, n)
				SELECT d.game, coalesce((SELECT i.updated_at FROM marketlens_import.items i
				                          WHERE i.game = d.game AND i.updated_at IS NOT NULL
				                          ORDER BY i.updated_at DESC LIMIT 1), ''), d.dn
				  FROM unnest($1::text[], $2::bigint[]) d(game, dn)
				ON CONFLICT (game) DO UPDATE SET n = t.n + EXCLUDED.n, updated_at = EXCLUDED.updated_at
				 WHERE EXCLUDED.n <> 0 OR t.updated_at IS DISTINCT FROM EXCLUDED.updated_at`, names, dns)
			if err != nil {
				return err
			}
			n = tag.RowsAffected()
			if _, err := tx.Exec(ctx, `DELETE FROM wc.serve_item_game WHERE game = ANY ($1) AND n <= 0`, names); err != nil {
				return err
			}
		}
		_, err := tx.Exec(ctx, `DELETE FROM wc.serve_fresh_change WHERE id = ANY ($1)`, done)
		return err
	})
	return n, err
}

func missingObject(err error) bool {
	var pe *pgconn.PgError
	return missingRelation(err) || (errors.As(err, &pe) && pe.Code == "42883")
}
