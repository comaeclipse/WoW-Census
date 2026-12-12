package binding

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"wowcensus.io/go-site/internal/worker/sched"
)

type Result struct {
	Source, Lane                                     string
	Examined, Bound, Existing, Ambiguous, Unresolved int
}

func Step(ctx context.Context, p *pgxpool.Pool, limit int, history bool) (Result, error) {
	if limit < 1 || limit > 128 {
		return Result{}, fmt.Errorf("invalid binding page size")
	}
	if err := sched.Yield(ctx); err != nil {
		return Result{}, err
	}
	release, err := sched.HoldBootstrap(ctx)
	if err != nil {
		return Result{}, err
	}
	defer release()
	ctx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	var res Result
	err = pgx.BeginFunc(ctx, p, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `SET LOCAL lock_timeout='250ms'; SET LOCAL statement_timeout='2500ms'; SET LOCAL idle_in_transaction_session_timeout='5s'; SET LOCAL work_mem='4MB'; SET LOCAL max_parallel_workers_per_gather=0`); err != nil {
			return err
		}
		var pos, high []string
		err := tx.QueryRow(ctx, `SELECT src,k FROM wc.binding_review WHERE reason='pending' ORDER BY queued_at,src LIMIT 1`).Scan(&res.Source, &high)
		live := err == nil
		if err != nil && err != pgx.ErrNoRows {
			return err
		}
		if live {
			limit = 1
			res.Lane = "change"
		} else {
			if !history {
				return nil
			}
			var busy bool
			if err = tx.QueryRow(ctx, `SELECT EXISTS(SELECT FROM wc.census_collection_cursor)`).Scan(&busy); err != nil {
				return err
			}
			if busy {
				return fmt.Errorf("%w: collection bootstrap", sched.ErrDeferred)
			}
			res.Lane = "history"
			err = tx.QueryRow(ctx, `SELECT src,pos,high_key FROM wc.binding_walk WHERE NOT done ORDER BY priority LIMIT 1 FOR UPDATE`).Scan(&res.Source, &pos, &high)
			if err == pgx.ErrNoRows {
				return nil
			}
			if err != nil {
				return err
			}
		}
		src := res.Source
		s, ok := sources[src]
		if !ok {
			return fmt.Errorf("unregistered source %q", src)
		}
		if high == nil {
			err = tx.QueryRow(ctx, "SELECT "+s.key()+" FROM marketlens_import."+src+" ORDER BY "+s.order()+" LIMIT 1").Scan(&high)
			if err == pgx.ErrNoRows {
				_, err = tx.Exec(ctx, "UPDATE wc.binding_walk SET done=true,touched=now() WHERE src=$1", src)
				return err
			}
			if err != nil {
				return err
			}
		}
		args := []any{high, limit}
		if pos != nil {
			args = append(args, pos)
		}
		rows, err := tx.Query(ctx, s.page(src, pos != nil, live), args...)
		if err != nil {
			return err
		}
		rr, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (record, error) {
			var r record
			err := row.Scan(&r.key, &r.bound, &r.region, &r.name, &r.realm, &r.class, &r.race, &r.stamp, &r.game, &r.raw, &r.strong)
			return r, err
		})
		if err != nil {
			return err
		}
		if live && len(rr) == 0 {
			// A concurrent delete clears its own ticket. Never acknowledge a
			// replacement that may have arrived between the two reads.
			return nil
		}
		stats := map[string]*Result{}
		for _, r := range rr {
			pos = r.key
			ed := edition(src, pos)
			if stats[ed] == nil {
				stats[ed] = &Result{}
			}
			a := stats[ed]
			a.Examined++
			if r.bound != nil {
				a.Existing++
				continue
			}
			id, reason, err := resolve(ctx, tx, src, r)
			if err != nil {
				return err
			}
			if id == 0 {
				if reason == "ambiguous" {
					a.Ambiguous++
				} else {
					a.Unresolved++
				}
				_, err = tx.Exec(ctx, `INSERT INTO wc.binding_review AS q(src,k,edition,reason) VALUES($1,$2,$3,$4)
     ON CONFLICT(src,k) DO UPDATE SET reason=excluded.reason WHERE q.reason<>excluded.reason`, src, pos, ed, reason)
				if err != nil {
					return err
				}
				continue
			}
			tag, err := tx.Exec(ctx, "UPDATE marketlens_import."+src+" SET identity_id=$2 WHERE ("+s.keys+")="+s.tuple("$1")+" AND identity_id IS NULL", pos, id)
			if err != nil {
				return err
			}
			if tag.RowsAffected() != 1 {
				return fmt.Errorf("source changed during binding")
			}
			proof := "dated_census"
			if r.strong != nil {
				proof = "source_id"
			}
			if _, err = tx.Exec(ctx, `INSERT INTO wc.binding_applied(src,k,identity_id,evidence) VALUES($1,$2,$3,$4)
			 ON CONFLICT(src,k) DO UPDATE SET identity_id=excluded.identity_id,evidence=excluded.evidence,applied_at=excluded.applied_at`, src, pos, id, proof); err != nil {
				return err
			}
			a.Bound++
		}
		for ed, a := range stats {
			res.Examined += a.Examined
			res.Existing += a.Existing
			res.Bound += a.Bound
			res.Ambiguous += a.Ambiguous
			res.Unresolved += a.Unresolved
			_, err = tx.Exec(ctx, `INSERT INTO wc.binding_stat AS b VALUES($1,$2,$3,$4,$5,$6,$7,$8)
   ON CONFLICT(src,edition,lane) DO UPDATE SET examined=b.examined+excluded.examined,
   already_bound=b.already_bound+excluded.already_bound,newly_bound=b.newly_bound+excluded.newly_bound,
   ambiguous=b.ambiguous+excluded.ambiguous,unresolved=b.unresolved+excluded.unresolved`, src, ed, res.Lane, a.Examined, a.Existing, a.Bound, a.Ambiguous, a.Unresolved)
			if err != nil {
				return err
			}
		}
		if !live {
			_, err = tx.Exec(ctx, `UPDATE wc.binding_walk SET pos=$2,high_key=$3,scanned=scanned+$4,done=$5,touched=clock_timestamp() WHERE src=$1`, src, pos, high, len(rr), len(rr) < limit)
		}
		return err
	})
	if err != nil {
		return Result{}, err
	}
	return res, nil
}
