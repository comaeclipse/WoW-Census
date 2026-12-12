package serve

import (
	"context"
	"errors"
	"sort"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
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
	n, err := bootstrapItems(ctx, pool)
	if err != nil {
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

// bootstrapItems sets wc.serve_item_game from one snapshot of items, once.
// Change-log rows the snapshot sees are already in those counts and are
// deleted; rows from transactions it does not see stay for the fold, so the
// counts are exact without blocking writers.
func bootstrapItems(ctx context.Context, pool *pgxpool.Pool) (int64, error) {
	var done bool
	if err := pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM wc.serve_fresh_state WHERE name = 'items')`).Scan(&done); err != nil || done {
		return 0, err
	}
	var n int64
	err := pgx.BeginTxFunc(ctx, pool, pgx.TxOptions{IsoLevel: pgx.RepeatableRead}, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `SET LOCAL statement_timeout = '10min'`); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `DELETE FROM wc.serve_item_game`); err != nil {
			return err
		}
		var exists bool
		if err := tx.QueryRow(ctx, `SELECT to_regclass('marketlens_import.items') IS NOT NULL`).Scan(&exists); err != nil {
			return err
		}
		if exists {
			tag, err := tx.Exec(ctx, `INSERT INTO wc.serve_item_game (game, updated_at, n)
				SELECT game, coalesce(max(updated_at), ''), count(*)::int
				  FROM marketlens_import.items GROUP BY game`)
			if err != nil {
				return err
			}
			n = tag.RowsAffected()
		}
		if _, err := tx.Exec(ctx, `DELETE FROM wc.serve_fresh_change WHERE kind = 'items'`); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `INSERT INTO wc.serve_fresh_state (name) VALUES ('items')`)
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
	rows, err := pool.Query(ctx, `SELECT id, kind, edition, game, dn FROM wc.serve_fresh_change ORDER BY id LIMIT $1`, freshReadLimit)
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
