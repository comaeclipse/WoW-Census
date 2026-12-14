package rolling

import (
	"context"
	"fmt"
	"sort"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"wowcensus.io/go-site/internal/worker/feed"
)

type Key struct {
	Edition  string
	Identity int64
}

// Reader returns current authoritative facts, not an append-only observation
// cache. A missing identity has no contribution. A merged-away key returns no
// facts and queues its canonical survivor, preserving the original source IDs.
type Reader func(context.Context, pgx.Tx, []Key, int) (map[Key][]Evidence, error)
type Engine struct {
	facets bool
	Read   Reader
	// Expand includes canonical survivors for merged-away deliveries. It runs
	// before identity locks; readers return no contribution for the old key.
	Expand func(context.Context, pgx.Tx, []Key) ([]Key, error)
	Now    func() time.Time
}
type memberKey struct {
	scope    int32
	identity int64
}
type stored struct {
	key   memberKey
	scope Scope
	state *State
}
type counterKey struct {
	scope int32
	shard int16
}
type cohortKey struct {
	counterKey
	span string
	day  int
}
type deltas struct {
	counts  map[counterKey]Counts
	cohorts map[cohortKey]int64
}

func (e *Engine) today() int {
	if e.Now != nil {
		return Day(e.Now())
	}
	return Day(time.Now())
}
func sortedKeys(in []Key) []Key {
	seen := map[Key]bool{}
	out := []Key{}
	for _, k := range in {
		if !seen[k] {
			seen[k] = true
			out = append(out, k)
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Edition != out[j].Edition {
			return out[i].Edition < out[j].Edition
		}
		return out[i].Identity < out[j].Identity
	})
	return out
}

func lock(ctx context.Context, tx pgx.Tx, keys []Key) error {
	names := make([]string, len(keys))
	for i, k := range keys {
		names[i] = "rolling:" + k.Edition + ":" + strconv.FormatInt(k.Identity, 10)
	}
	_, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(h) FROM (SELECT DISTINCT hashtextextended(k,0) h FROM unnest($1::text[]) k) s ORDER BY h`, names)
	return err
}

func (e *Engine) Apply(ctx context.Context, tx pgx.Tx, items []feed.Item) error {
	ctx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	if err := transactionLimits(ctx, tx); err != nil {
		return err
	}
	keys := make([]Key, 0, len(items))
	var editions, profiles []string
	for _, it := range items {
		if it.Kind == "rolling_snapshot" {
			editions = append(editions, it.Edition)
			profiles = append(profiles, it.Key)
			continue
		}
		if it.Kind != "character" && it.Kind != "armory_profile" && it.Kind != "inspect" && it.Kind != "rolling_identity" {
			return fmt.Errorf("rolling: unsupported kind %s", it.Kind)
		}
		id, err := strconv.ParseInt(it.Key, 10, 64)
		if err != nil || id <= 0 {
			return fmt.Errorf("rolling: invalid identity key %q", it.Key)
		}
		keys = append(keys, Key{it.Edition, id})
	}
	if len(profiles) > 0 {
		if len(items) > 256 {
			return fmt.Errorf("rolling: profile budget exceeded")
		}
		rows, err := tx.Query(ctx, `SELECT p.source_game,p.identity_id FROM unnest($1::text[],$2::text[]) k(ed,profile)
		 JOIN marketlens_import.character_armory_profiles p ON p.source_game=k.ed
		 AND p.character_id=split_part(k.profile,':',1)::bigint AND p.region=substr(k.profile,strpos(k.profile,':')+1)
		 WHERE p.identity_id IS NOT NULL`, editions, profiles)
		if err != nil {
			return err
		}
		resolved, err := pgx.CollectRows(rows, pgx.RowToStructByPos[Key])
		if err != nil {
			return err
		}
		keys = append(keys, resolved...)
		// A still-unbound profile contributes no verified activity. The
		// binding trigger queues its identity when evidence becomes available.
		if len(keys) == 0 {
			return nil
		}
	}
	keys = sortedKeys(keys)
	if len(keys) > 256 {
		return fmt.Errorf("rolling: transaction identity budget exceeded")
	}
	if e.Expand != nil {
		var err error
		keys, err = e.Expand(ctx, tx, keys)
		if err != nil {
			return err
		}
		keys = sortedKeys(keys)
		if len(keys) > 512 {
			return fmt.Errorf("rolling: canonical identity budget exceeded")
		}
	}
	if err := lock(ctx, tx, keys); err != nil {
		return err
	}
	if e.Read == nil {
		return fmt.Errorf("rolling: authoritative reader missing")
	}
	today := e.today()
	facts, err := e.Read(ctx, tx, keys, today)
	if err != nil {
		return err
	}
	var scopes []Scope
	desired := map[Key][]Evidence{}
	for _, k := range keys {
		desired[k] = mergeEvidence(facts[k], today)
		for _, f := range desired[k] {
			if f.Scope.Edition != k.Edition {
				return fmt.Errorf("rolling: cross-edition evidence")
			}
			scopes = append(scopes, f.Scope)
			if len(scopes) > 16384 {
				return fmt.Errorf("rolling: desired batch state budget exceeded")
			}
		}
	}
	ids, err := ensureScopes(ctx, tx, scopes)
	if err != nil {
		return err
	}
	old, err := load(ctx, tx, keys)
	if err != nil {
		return err
	}
	next := map[memberKey]stored{}
	for k, entries := range desired {
		for _, f := range entries {
			state := Build(f, today)
			if state == nil {
				continue
			}
			mk := memberKey{ids[f.Scope], k.Identity}
			next[mk] = stored{mk, f.Scope, state}
		}
	}
	if e.facets {
		if err := foldFacets(ctx, tx, keys); err != nil {
			return err
		}
	}
	return applyStates(ctx, tx, old, next, today)
}

func ensureScopes(ctx context.Context, tx pgx.Tx, in []Scope) (map[Scope]int32, error) {
	seen := map[Scope]bool{}
	unique := []Scope{}
	for _, s := range in {
		if !seen[s] {
			seen[s] = true
			unique = append(unique, s)
		}
	}
	sort.Slice(unique, func(i, j int) bool { return scopeLess(unique[i], unique[j]) })
	out := map[Scope]int32{}
	if len(unique) == 0 {
		return out, nil
	}
	ed, kind, key := []string{}, []string{}, []string{}
	for _, s := range unique {
		ed = append(ed, s.Edition)
		kind = append(kind, s.Kind)
		key = append(key, s.Key)
	}
	rows, err := tx.Query(ctx, `SELECT s.edition,s.kind,s.key,s.id FROM wc.rolling_scope s JOIN unnest($1::text[],$2::text[],$3::text[]) k(edition,kind,key) USING(edition,kind,key)`, ed, kind, key)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var s Scope
		var id int32
		if err = rows.Scan(&s.Edition, &s.Kind, &s.Key, &id); err != nil {
			rows.Close()
			return nil, err
		}
		out[s] = id
	}
	rows.Close()
	if err = rows.Err(); err != nil {
		return nil, err
	}
	// Existing dictionary entries are read, never no-op-updated. In particular
	// every identity does not lock the same edition scope row.
	for _, s := range unique {
		if _, ok := out[s]; ok {
			continue
		}
		var id int32
		err = tx.QueryRow(ctx, `INSERT INTO wc.rolling_scope(edition,kind,key) VALUES($1,$2,$3) ON CONFLICT DO NOTHING RETURNING id`, s.Edition, s.Kind, s.Key).Scan(&id)
		if err == pgx.ErrNoRows {
			err = tx.QueryRow(ctx, `SELECT id FROM wc.rolling_scope WHERE edition=$1 AND kind=$2 AND key=$3`, s.Edition, s.Kind, s.Key).Scan(&id)
		}
		if err != nil {
			return nil, err
		}
		out[s] = id
	}
	return out, nil
}

func load(ctx context.Context, tx pgx.Tx, keys []Key) (map[memberKey]stored, error) {
	ed := make([]string, len(keys))
	ids := make([]int64, len(keys))
	for i, k := range keys {
		ed[i] = k.Edition
		ids[i] = k.Identity
	}
	rows, err := tx.Query(ctx, `SELECT m.edition,m.identity,m.payload FROM wc.rolling_member m
 JOIN unnest($1::text[],$2::bigint[]) k(edition,identity) USING(edition,identity)
 ORDER BY m.edition,m.identity FOR UPDATE OF m`, ed, ids)
	if err != nil {
		return nil, err
	}
	out := map[memberKey]stored{}
	scopeIDs := map[int32]bool{}
	for rows.Next() {
		var edition string
		var identity int64
		var payload []byte
		if err = rows.Scan(&edition, &identity, &payload); err != nil {
			rows.Close()
			return nil, err
		}
		states, decodeErr := decodeStates(payload)
		if decodeErr != nil {
			rows.Close()
			return nil, decodeErr
		}
		if len(out)+len(states) > 16384 {
			rows.Close()
			return nil, fmt.Errorf("rolling: batch state budget exceeded")
		}
		for scope, state := range states {
			mk := memberKey{scope, identity}
			out[mk] = stored{mk, Scope{Edition: edition}, state}
			scopeIDs[scope] = true
		}
	}
	if err = rows.Err(); err != nil {
		rows.Close()
		return nil, err
	}
	rows.Close()
	if len(out) == 0 {
		return out, nil
	}
	list := make([]int32, 0, len(scopeIDs))
	for id := range scopeIDs {
		list = append(list, id)
	}
	rows, err = tx.Query(ctx, `SELECT id,edition,kind,key FROM wc.rolling_scope WHERE id=ANY($1::integer[])`, list)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	scopes := map[int32]Scope{}
	for rows.Next() {
		var id int32
		var s Scope
		if err = rows.Scan(&id, &s.Edition, &s.Kind, &s.Key); err != nil {
			return nil, err
		}
		scopes[id] = s
	}
	if err = rows.Err(); err != nil {
		return nil, err
	}
	for k, r := range out {
		s, ok := scopes[k.scope]
		if !ok || s.Edition != r.scope.Edition {
			return nil, fmt.Errorf("rolling: missing or cross-edition payload scope %d", k.scope)
		}
		r.scope = s
		out[k] = r
	}
	return out, nil
}

func applyStates(ctx context.Context, tx pgx.Tx, old, next map[memberKey]stored, today int) error {
	keys := []memberKey{}
	seen := map[memberKey]bool{}
	for k := range old {
		keys = append(keys, k)
		seen[k] = true
	}
	for k := range next {
		if !seen[k] {
			keys = append(keys, k)
		}
	}
	sort.Slice(keys, func(i, j int) bool {
		if keys[i].scope != keys[j].scope {
			return keys[i].scope < keys[j].scope
		}
		return keys[i].identity < keys[j].identity
	})
	d := deltas{map[counterKey]Counts{}, map[cohortKey]int64{}}
	changed := map[string]bool{}
	changedRoots := map[Key]bool{}
	for _, k := range keys {
		a, b := old[k], next[k]
		if same(a.state, b.state) {
			continue
		}
		scope := a.scope
		if b.state != nil {
			scope = b.scope
		}
		changed[scope.Edition] = true
		changedRoots[Key{scope.Edition, k.identity}] = true
		ck := counterKey{k.scope, int16(k.identity % 64)}
		ac, bc := a.state.counts(), b.state.counts()
		sum := d.counts[ck]
		for i := range sum {
			sum[i] += bc[i] - ac[i]
		}
		d.counts[ck] = sum
		if scope.Kind == "edition" {
			for c, n := range a.state.cohorts() {
				if c.span == "day" && c.day < today-59 {
					continue
				}
				d.cohorts[cohortKey{ck, c.span, c.day}] -= n
			}
			for c, n := range b.state.cohorts() {
				if c.span == "day" && c.day < today-59 {
					continue
				}
				d.cohorts[cohortKey{ck, c.span, c.day}] += n
			}
		}
	}
	if err := saveRoots(ctx, tx, next, changedRoots); err != nil {
		return err
	}
	if err := d.flush(ctx, tx); err != nil {
		return err
	}
	var invalidate []string
	for ed := range changed {
		invalidate = append(invalidate, "skin:census3:"+ed, "censusjson:"+ed, "skin:realms2:"+ed)
	}
	if len(changed) > 0 {
		invalidate = append(invalidate, "skin:home")
	}
	sort.Strings(invalidate)
	return invalidatePublished(ctx, tx, invalidate)
}

func invalidatePublished(ctx context.Context, tx pgx.Tx, keys []string) error {
	if len(keys) == 0 {
		return nil
	}
	var published bool
	if err := tx.QueryRow(ctx, `SELECT published OR EXISTS(
	  SELECT FROM wc.rolling_release r WHERE r.published AND ('censusjson:'||r.edition)=ANY($1::text[])
	) FROM wc.rolling_bootstrap WHERE id`, keys).Scan(&published); err != nil || !published {
		return err
	}
	return feed.Invalidate(ctx, tx, "page", keys)
}

func (d deltas) flush(ctx context.Context, tx pgx.Tx) error {
	keys := []counterKey{}
	for k, v := range d.counts {
		if v != (Counts{}) {
			keys = append(keys, k)
		}
	}
	sort.Slice(keys, func(i, j int) bool {
		if keys[i].scope != keys[j].scope {
			return keys[i].scope < keys[j].scope
		}
		return keys[i].shard < keys[j].shard
	})
	for _, k := range keys {
		v := d.counts[k]
		tag, err := tx.Exec(ctx, `UPDATE wc.rolling_count SET n7=n7+$3,p7=p7+$4,n30=n30+$5,p30=p30+$6,n60=n60+$7,nall=nall+$8,pall=pall+$9 WHERE scope=$1 AND shard=$2`, k.scope, k.shard, v[0], v[1], v[2], v[3], v[4], v[5], v[6])
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			for _, n := range v {
				if n < 0 {
					return fmt.Errorf("rolling: missing counter contribution scope=%d shard=%d", k.scope, k.shard)
				}
			}
			_, err = tx.Exec(ctx, `INSERT INTO wc.rolling_count AS c(scope,shard,n7,p7,n30,p30,n60,nall,pall) VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9)
    ON CONFLICT(scope,shard) DO UPDATE SET n7=c.n7+excluded.n7,p7=c.p7+excluded.p7,n30=c.n30+excluded.n30,p30=c.p30+excluded.p30,n60=c.n60+excluded.n60,nall=c.nall+excluded.nall,pall=c.pall+excluded.pall`, k.scope, k.shard, v[0], v[1], v[2], v[3], v[4], v[5], v[6])
			if err != nil {
				return err
			}
		}
	}
	hist := []cohortKey{}
	for k, n := range d.cohorts {
		if n != 0 {
			hist = append(hist, k)
		}
	}
	sort.Slice(hist, func(i, j int) bool {
		a, b := hist[i], hist[j]
		if a.scope != b.scope {
			return a.scope < b.scope
		}
		if a.span != b.span {
			return a.span < b.span
		}
		if a.day != b.day {
			return a.day < b.day
		}
		return a.shard < b.shard
	})
	for _, k := range hist {
		n := d.cohorts[k]
		tag, err := tx.Exec(ctx, `UPDATE wc.rolling_cohort SET n=n+$5 WHERE scope=$1 AND shard=$2 AND span=$3 AND day=$4`, k.scope, k.shard, k.span, k.day, n)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			if n < 0 {
				return fmt.Errorf("rolling: missing cohort contribution")
			}
			_, err = tx.Exec(ctx, `INSERT INTO wc.rolling_cohort AS c(scope,shard,span,day,n) VALUES($1,$2,$3,$4,$5) ON CONFLICT(scope,span,day,shard) DO UPDATE SET n=c.n+excluded.n`, k.scope, k.shard, k.span, k.day, n)
			if err != nil {
				return err
			}
		}
		if _, err = tx.Exec(ctx, `DELETE FROM wc.rolling_cohort WHERE scope=$1 AND shard=$2 AND span=$3 AND day=$4 AND n=0`, k.scope, k.shard, k.span, k.day); err != nil {
			return err
		}
	}
	return nil
}

// Expire processes only indexed due identities, never a window-wide recount.
// Source imports and expiration use the same identity lock order. Due rows are
// read before locking, then reread after locking, so stale candidates are safe.
func (e *Engine) Expire(ctx context.Context, pool *pgxpool.Pool, limit int) (int64, error) {
	if limit < 1 || limit > 256 {
		return 0, fmt.Errorf("rolling: expiration identity budget must be 1..256")
	}
	var processed int64
	ctx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		if err := transactionLimits(ctx, tx); err != nil {
			return err
		}
		today := e.today()
		rows, err := tx.Query(ctx, `SELECT edition,identity FROM wc.rolling_member WHERE next_day<=$1 ORDER BY next_day,edition,identity LIMIT $2`, today, limit)
		if err != nil {
			return err
		}
		keys, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (Key, error) {
			var k Key
			err := r.Scan(&k.Edition, &k.Identity)
			return k, err
		})
		if err != nil {
			return err
		}
		keys = sortedKeys(keys)
		if len(keys) == 0 {
			processed, err = pruneDayCohorts(ctx, tx, today, limit)
			return err
		}
		if err = lock(ctx, tx, keys); err != nil {
			return err
		}
		old, err := load(ctx, tx, keys)
		if err != nil {
			return err
		}
		next := map[memberKey]stored{}
		for k, r := range old {
			copy := *r.state
			copy.Evaluate(today)
			r.state = &copy
			next[k] = r
		}
		if err = applyStates(ctx, tx, old, next, today); err != nil {
			return err
		}
		pruned, err := pruneDayCohorts(ctx, tx, today, limit)
		if err != nil {
			return err
		}
		processed = int64(len(keys)) + pruned
		return nil
	})
	return processed, err
}
