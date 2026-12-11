package census

import (
	"context"
	"fmt"
	"sort"
	"strconv"

	"github.com/jackc/pgx/v5"

	"wowcensus.io/go-site/internal/worker/feed"
)

// ArmoryConsumer keeps the Armory spec and talent totals
// (wc.feed_consumer 'armory_spec', kind armory_profile; migration 1009).
const ArmoryConsumer = "armory_spec"

// ApplyArmory diffs the spec contribution of each changed profile identity.
func ApplyArmory(ctx context.Context, tx pgx.Tx, items []feed.Item) error {
	byEdition := map[string][]int64{}
	for _, it := range items {
		if it.Kind != "armory_profile" {
			return fmt.Errorf("armory_spec: unexpected kind %q", it.Kind)
		}
		id, err := strconv.ParseInt(it.Key, 10, 64)
		if err != nil {
			return fmt.Errorf("armory_spec: key %q is not an identity id", it.Key)
		}
		byEdition[it.Edition] = append(byEdition[it.Edition], id)
	}
	editions := make([]string, 0, len(byEdition))
	for e := range byEdition {
		editions = append(editions, e)
	}
	sort.Strings(editions)
	for _, e := range editions {
		ids := byEdition[e]
		sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })
		if _, err := tx.Exec(ctx, `SELECT wc.armory_spec_apply($1, $2)`, e, ids); err != nil {
			return fmt.Errorf("armory_spec %s: %w", e, err)
		}
	}
	return nil
}
