package source

import (
	"context"
	"github.com/jackc/pgx/v5"
	"sort"
	"time"
)

// Activity records incoming evidence atomically with authoritative source rows.
// The database function owns future and expiry filtering.
type Activity struct{ ids, stamps []int64 }

func (a *Activity) Add(id, stamp int64) {
	if id > 0 && stamp > 0 {
		a.ids = append(a.ids, id)
		a.stamps = append(a.stamps, stamp)
	}
}
func (a *Activity) Time(id int64, stamp *time.Time) {
	if stamp != nil {
		a.Add(id, stamp.Unix())
	}
}
func (a *Activity) Record(ctx context.Context, tx pgx.Tx, edition string, active bool) error {
	if len(a.ids) == 0 {
		return nil
	}
	order := make([]int, len(a.ids))
	for i := range order {
		order[i] = i
	}
	sort.Slice(order, func(i, j int) bool {
		if a.ids[order[i]] == a.ids[order[j]] {
			return a.stamps[order[i]] < a.stamps[order[j]]
		}
		return a.ids[order[i]] < a.ids[order[j]]
	})
	ids, stamps := make([]int64, len(order)), make([]int64, len(order))
	for i, j := range order {
		ids[i], stamps[i] = a.ids[j], a.stamps[j]
	}
	_, err := tx.Exec(ctx, `SELECT wc.record_activity($1,$2::bigint[],$3::bigint[],$4)`, edition, ids, stamps, active)
	return err
}
