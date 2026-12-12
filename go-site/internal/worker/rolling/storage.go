package rolling

import (
	"context"
	"github.com/jackc/pgx/v5"
	"sort"
	"wowcensus.io/go-site/internal/worker/feed"
)

func transactionLimits(ctx context.Context, tx pgx.Tx) error {
	_, err := tx.Exec(ctx, `SET LOCAL statement_timeout='3500ms'; SET LOCAL lock_timeout='500ms'; SET LOCAL idle_in_transaction_session_timeout='5s'`)
	return err
}

// Save once per changed identity, even when several scope contributions change.
// Counter deltas, payload and feed acknowledgement share the same transaction.
func saveRoots(ctx context.Context, tx pgx.Tx, next map[memberKey]stored, changed map[Key]bool) error {
	roots := make(map[Key]map[int32]*State, len(changed))
	keys := make([]Key, 0, len(changed))
	for key := range changed {
		roots[key] = map[int32]*State{}
		keys = append(keys, key)
	}
	for k, r := range next {
		key := Key{r.scope.Edition, k.identity}
		if states, ok := roots[key]; ok && r.state != nil {
			states[k.scope] = r.state
		}
	}
	for _, key := range sortedKeys(keys) {
		states := roots[key]
		if len(states) == 0 {
			if _, err := tx.Exec(ctx, `DELETE FROM wc.rolling_member WHERE edition=$1 AND identity=$2`, key.Edition, key.Identity); err != nil {
				return err
			}
			continue
		}
		payload, deadline, err := encodeStates(states)
		if err != nil {
			return err
		}
		if _, err = tx.Exec(ctx, `INSERT INTO wc.rolling_member(edition,identity,payload,next_day) VALUES($1,$2,$3,$4)
			ON CONFLICT(identity) DO UPDATE SET payload=excluded.payload,next_day=excluded.next_day
   WHERE (rolling_member.payload,rolling_member.next_day) IS DISTINCT FROM (excluded.payload,excluded.next_day)`, key.Edition, key.Identity, payload, deadline); err != nil {
			return err
		}
	}
	return nil
}

func pruneDayCohorts(ctx context.Context, tx pgx.Tx, today, limit int) (int64, error) {
	rows, err := tx.Query(ctx, `WITH due AS (
  SELECT scope,span,day,shard FROM wc.rolling_cohort WHERE span='day' AND day<$1
  ORDER BY day,scope,shard LIMIT $2 FOR UPDATE SKIP LOCKED
 ), removed AS (
  DELETE FROM wc.rolling_cohort c USING due d
  WHERE (c.scope,c.span,c.day,c.shard)=(d.scope,d.span,d.day,d.shard) RETURNING c.scope
 ) SELECT s.edition FROM removed r JOIN wc.rolling_scope s ON s.id=r.scope`, today-59, limit)
	if err != nil {
		return 0, err
	}
	var n int64
	editions := map[string]bool{}
	for rows.Next() {
		var edition string
		if err = rows.Scan(&edition); err != nil {
			rows.Close()
			return 0, err
		}
		editions[edition] = true
		n++
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return 0, err
	}
	keys := []string{}
	for edition := range editions {
		keys = append(keys, "skin:census3:"+edition, "censusjson:"+edition)
	}
	if n > 0 {
		keys = append(keys, "skin:home")
	}
	sort.Strings(keys)
	return n, feed.Invalidate(ctx, tx, "page", keys)
}
