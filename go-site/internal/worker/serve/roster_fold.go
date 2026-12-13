package serve

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"wowcensus.io/go-site/internal/worker/feed"
	"wowcensus.io/go-site/internal/worker/sched"
)

// serve_roster_fold replaces the continuous 400-roster full-table walk and
// DELETE-all profile rebuild (checklist 2.3 & 2.6, migration 3014).
//
// - wc.serve_profile_next is maintained by exact per-character state
//   deltas via wc.serve_roster_profile_applied (zero full GROUP BY scans).
// - wc.serve_roster_next is recomputed only for affected guilds logged
//   to wc.serve_roster_change, with IS DISTINCT FROM guards and exact removal
//   of deleted rosters.
// - Initial bootstrap runs in bounded cursor transactions under
//   sched.HoldBootstrap and sched.Yield so incoming R2 ingestion always has
//   priority.

var (
	rosterCutoff = time.Date(2026, 9, 23, 5, 0, 0, 0, time.UTC)
	// Cold Retail rosters can require hundreds of random profile reads each.
	rosterFoldBatch    = 16
	rosterProfileBatch = 500
	rosterBootBatch    = 1000
	rosterBudget       = 30 * time.Second
)

func foldRoster(ctx context.Context, pool *pgxpool.Pool) (int64, error) {
	var n int64
	deadline := time.Now().Add(rosterBudget)

	var bootDone bool
	if err := pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM wc.serve_roster_bootstrap WHERE name = 'initial')`).Scan(&bootDone); err != nil {
		return 0, err
	}
	if !bootDone {
		return bootstrapRosterAll(ctx, pool, deadline)
	}

	for time.Now().Before(deadline) {
		kp, moreP, err := foldRosterProfilesRound(ctx, pool)
		n += kp
		if err != nil {
			return n, err
		}
		kr, moreR, err := foldRostersRound(ctx, pool)
		n += kr
		if err != nil {
			return n, err
		}
		if !moreP && !moreR {
			return n, nil
		}
		if err := sched.Yield(ctx); err != nil {
			return n, err
		}
	}
	return n, nil
}

// bootstrapRosterAll runs bounded, resumable initial reconciliation for both
// profile active counts and guild roster active counts under HoldBootstrap.
func bootstrapRosterAll(ctx context.Context, pool *pgxpool.Pool, deadline time.Time) (int64, error) {
	release, err := sched.HoldBootstrap(ctx)
	if err != nil {
		return 0, err
	}
	defer release()

	var total int64
	// Phase 1: profiles -> wc.serve_roster_profile_applied + wc.serve_profile_next.
	var profDone bool
	if err := pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM wc.serve_roster_bootstrap WHERE name = 'profiles')`).Scan(&profDone); err != nil {
		return 0, err
	}
	if !profDone {
		for time.Now().Before(deadline) {
			k, done, err := bootstrapRosterProfilesStep(ctx, pool)
			total += k
			if err != nil {
				return total, err
			}
			if done {
				break
			}
			if err := sched.Yield(ctx); err != nil {
				return total, err
			}
		}
		if err := pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM wc.serve_roster_bootstrap WHERE name = 'profiles')`).Scan(&profDone); err != nil {
			return total, err
		}
		if !profDone {
			return total, nil
		}
	}

	// Phase 2: rosters -> wc.serve_roster_next.
	var rostDone bool
	if err := pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM wc.serve_roster_bootstrap WHERE name = 'rosters')`).Scan(&rostDone); err != nil {
		return total, err
	}
	if !rostDone {
		for time.Now().Before(deadline) {
			k, done, err := bootstrapRostersStep(ctx, pool)
			total += k
			if err != nil {
				return total, err
			}
			if done {
				break
			}
			if err := sched.Yield(ctx); err != nil {
				return total, err
			}
		}
		if err := pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM wc.serve_roster_bootstrap WHERE name = 'rosters')`).Scan(&rostDone); err != nil {
			return total, err
		}
		if !rostDone {
			return total, nil
		}
	}

	if _, err := pool.Exec(ctx, `INSERT INTO wc.serve_roster_bootstrap (name) VALUES ('initial') ON CONFLICT DO NOTHING`); err != nil {
		return total, err
	}
	return total, nil
}

type profileKey struct {
	edition, region string
	charID          int64
}

func bootstrapRosterProfilesStep(ctx context.Context, pool *pgxpool.Pool) (int64, bool, error) {
	var wrote int64
	var done bool
	ctx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `SET LOCAL lock_timeout='250ms'; SET LOCAL statement_timeout='3500ms'; SET LOCAL work_mem='4MB'; SET LOCAL max_parallel_workers_per_gather=0`); err != nil {
			return err
		}
		var ed, reg string
		var cid int64
		err := tx.QueryRow(ctx, `SELECT edition, region, char_id FROM wc.serve_roster_bootstrap_cursor WHERE name = 'profiles'`).
			Scan(&ed, &reg, &cid)
		if errors.Is(err, pgx.ErrNoRows) {
			// Fresh shadow tables start empty. Keep changes committed during the walk.
			if _, err := tx.Exec(ctx, `INSERT INTO wc.serve_roster_bootstrap_cursor (name) VALUES ('profiles')`); err != nil {
				return err
			}
			return nil
		}
		if err != nil {
			return err
		}
		rows, err := tx.Query(ctx, `SELECT source_game, region, character_id
			FROM marketlens_import.character_armory_profiles
			WHERE (source_game, region, character_id) > ($1, $2, $3)
			ORDER BY source_game, region, character_id
			LIMIT $4`, ed, reg, cid, rosterBootBatch)
		if err != nil {
			if missingRelation(err) {
				if _, err := tx.Exec(ctx, `DELETE FROM wc.serve_roster_bootstrap_cursor WHERE name = 'profiles'`); err != nil {
					return err
				}
				if _, err := tx.Exec(ctx, `INSERT INTO wc.serve_roster_bootstrap (name) VALUES ('profiles') ON CONFLICT DO NOTHING`); err != nil {
					return err
				}
				done = true
				return nil
			}
			return err
		}
		var keys []profileKey
		for rows.Next() {
			var k profileKey
			if err := rows.Scan(&k.edition, &k.region, &k.charID); err != nil {
				rows.Close()
				return err
			}
			keys = append(keys, k)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}
		if len(keys) > 0 {
			n, _, err := applyProfileDeltas(ctx, tx, keys)
			if err != nil {
				return err
			}
			wrote = n
		}
		if len(keys) == rosterBootBatch {
			last := keys[len(keys)-1]
			_, err := tx.Exec(ctx, `UPDATE wc.serve_roster_bootstrap_cursor
				SET edition = $1, region = $2, char_id = $3, updated_at = now()
				WHERE name = 'profiles'`, last.edition, last.region, last.charID)
			return err
		}
		if _, err := tx.Exec(ctx, `DELETE FROM wc.serve_roster_bootstrap_cursor WHERE name = 'profiles'`); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO wc.serve_roster_bootstrap (name) VALUES ('profiles') ON CONFLICT DO NOTHING`); err != nil {
			return err
		}
		done = true
		return nil
	})
	return wrote, done, err
}

type rosterKey struct {
	edition, region, realmKey, nameKey, faction string
}

func bootstrapRostersStep(ctx context.Context, pool *pgxpool.Pool) (int64, bool, error) {
	var wrote int64
	var done bool
	ctx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `SET LOCAL lock_timeout='250ms'; SET LOCAL statement_timeout='3500ms'; SET LOCAL work_mem='4MB'; SET LOCAL max_parallel_workers_per_gather=0`); err != nil {
			return err
		}
		var cur rosterKey
		err := tx.QueryRow(ctx, `SELECT edition, region, realm_key, name_key, faction FROM wc.serve_roster_bootstrap_cursor WHERE name = 'rosters'`).
			Scan(&cur.edition, &cur.region, &cur.realmKey, &cur.nameKey, &cur.faction)
		if errors.Is(err, pgx.ErrNoRows) {
			if _, err := tx.Exec(ctx, `INSERT INTO wc.serve_roster_bootstrap_cursor (name) VALUES ('rosters')`); err != nil {
				return err
			}
			return nil
		}
		if err != nil {
			return err
		}
		rows, err := tx.Query(ctx, `SELECT source_game, region, realm_key, name_key, faction
			FROM marketlens_import.blizzard_guild_rosters
			WHERE (source_game, region, realm_key, name_key, faction) > ($1, $2, $3, $4, $5)
			ORDER BY 1, 2, 3, 4, 5
			LIMIT $6`, cur.edition, cur.region, cur.realmKey, cur.nameKey, cur.faction, rosterFoldBatch)
		if err != nil {
			if missingRelation(err) {
				if _, err := tx.Exec(ctx, `DELETE FROM wc.serve_roster_bootstrap_cursor WHERE name = 'rosters'`); err != nil {
					return err
				}
				if _, err := tx.Exec(ctx, `INSERT INTO wc.serve_roster_bootstrap (name) VALUES ('rosters') ON CONFLICT DO NOTHING`); err != nil {
					return err
				}
				done = true
				return nil
			}
			return err
		}
		var keys []rosterKey
		for rows.Next() {
			var k rosterKey
			if err := rows.Scan(&k.edition, &k.region, &k.realmKey, &k.nameKey, &k.faction); err != nil {
				rows.Close()
				return err
			}
			keys = append(keys, k)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}
		if len(keys) > 0 {
			n, _, err := recomputeRosters(ctx, tx, keys)
			if err != nil {
				return err
			}
			wrote = n
		}
		if len(keys) == rosterFoldBatch {
			last := keys[len(keys)-1]
			_, err := tx.Exec(ctx, `UPDATE wc.serve_roster_bootstrap_cursor
				SET edition = $1, region = $2, realm_key = $3, name_key = $4, faction = $5, updated_at = now()
				WHERE name = 'rosters'`, last.edition, last.region, last.realmKey, last.nameKey, last.faction)
			return err
		}
		if _, err := tx.Exec(ctx, `DELETE FROM wc.serve_roster_bootstrap_cursor WHERE name = 'rosters'`); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO wc.serve_roster_bootstrap (name) VALUES ('rosters') ON CONFLICT DO NOTHING`); err != nil {
			return err
		}
		done = true
		return nil
	})
	return wrote, done, err
}

func foldRosterProfilesRound(ctx context.Context, pool *pgxpool.Pool) (int64, bool, error) {
	var wrote int64
	var read int
	ctx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `SET LOCAL lock_timeout='250ms'; SET LOCAL statement_timeout='3500ms'; SET LOCAL work_mem='4MB'; SET LOCAL max_parallel_workers_per_gather=0`); err != nil {
			return err
		}
		rows, err := tx.Query(ctx, `SELECT id, edition, region, character_id
			FROM wc.serve_roster_profile_change ORDER BY id LIMIT $1`, rosterProfileBatch)
		if err != nil {
			return err
		}
		var ids []int64
		seen := map[profileKey]bool{}
		var keys []profileKey
		for rows.Next() {
			var id int64
			var k profileKey
			if err := rows.Scan(&id, &k.edition, &k.region, &k.charID); err != nil {
				rows.Close()
				return err
			}
			ids = append(ids, id)
			if !seen[k] {
				seen[k] = true
				keys = append(keys, k)
			}
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}
		read = len(ids)
		if read == 0 {
			return nil
		}
		sort.Slice(keys, func(i, j int) bool {
			if keys[i].edition != keys[j].edition {
				return keys[i].edition < keys[j].edition
			}
			if keys[i].region != keys[j].region {
				return keys[i].region < keys[j].region
			}
			return keys[i].charID < keys[j].charID
		})
		n, touchedEds, err := applyProfileDeltas(ctx, tx, keys)
		if err != nil {
			return err
		}
		wrote = n
		// Profile guild names are not membership evidence. Probe the reverse
		// index for actual roster members, including characters who moved.
		if _, err := tx.Exec(ctx, `INSERT INTO wc.serve_roster_change(edition,region,realm_key,name_key,faction)
          SELECT r.edition,r.region,r.realm_key,r.name_key,r.faction
          FROM (SELECT edition,region,array_agg(character_id) ids FROM wc.serve_roster_profile_change
                WHERE id=ANY($1) GROUP BY edition,region) q
          JOIN wc.serve_roster_next r ON r.edition=q.edition AND r.region=q.region AND r.member_ids && q.ids`, ids); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `DELETE FROM wc.serve_roster_profile_change WHERE id = ANY($1)`, ids); err != nil {
			return err
		}
		if len(touchedEds) > 0 {
			inval := make([]string, 0, len(touchedEds))
			for _, ed := range touchedEds {
				inval = append(inval, "skin:guildsindex:"+ed)
			}
			if err := feed.Invalidate(ctx, tx, "guild", inval); err != nil {
				return err
			}
		}
		return nil
	})
	return wrote, read == rosterProfileBatch, err
}

// applyProfileDeltas computes exact state-based deltas for keys into
// wc.serve_roster_profile_applied and wc.serve_profile_next.
func applyProfileDeltas(ctx context.Context, tx pgx.Tx, keys []profileKey) (int64, []string, error) {
	eds := make([]string, len(keys))
	regs := make([]string, len(keys))
	cids := make([]int64, len(keys))
	for i, k := range keys {
		eds[i], regs[i], cids[i] = k.edition, k.region, k.charID
	}

	// Lock applied rows in key order.
	type bucket struct {
		edition, region, realmKey, nameKey, faction string
	}
	oldMap := map[profileKey]bucket{}
	rows, err := tx.Query(ctx, `SELECT a.edition, a.region, a.character_id, a.realm_key, a.name_key, a.faction
		FROM wc.serve_roster_profile_applied a
		JOIN unnest($1::text[], $2::text[], $3::bigint[]) u(e, r, c)
		  ON a.edition = u.e AND a.region = u.r AND a.character_id = u.c
		ORDER BY a.edition, a.region, a.character_id
		FOR UPDATE`, eds, regs, cids)
	if err != nil {
		return 0, nil, err
	}
	for rows.Next() {
		var k profileKey
		var b bucket
		if err := rows.Scan(&k.edition, &k.region, &k.charID, &b.realmKey, &b.nameKey, &b.faction); err != nil {
			rows.Close()
			return 0, nil, err
		}
		b.edition, b.region = k.edition, k.region
		oldMap[k] = b
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return 0, nil, err
	}

	// Read current authoritative profile state.
	newMap := map[profileKey]bucket{}
	rows, err = tx.Query(ctx, `SELECT p.source_game, coalesce(p.region, ''), p.character_id,
			regexp_replace(lower(coalesce(p.realm_slug, '')), '[^[:alnum:]]', '', 'g'),
			lower(p.guild_name), coalesce(p.faction, '')
		FROM marketlens_import.character_armory_profiles p
		JOIN unnest($1::text[], $2::text[], $3::bigint[]) u(e, r, c)
		  ON p.source_game = u.e AND p.region = u.r AND p.character_id = u.c
		WHERE p.last_login_at >= $4 AND coalesce(p.guild_name, '') <> ''`, eds, regs, cids, rosterCutoff)
	if err != nil {
		if !missingRelation(err) {
			return 0, nil, err
		}
	} else {
		for rows.Next() {
			var k profileKey
			var b bucket
			if err := rows.Scan(&k.edition, &k.region, &k.charID, &b.realmKey, &b.nameKey, &b.faction); err != nil {
				rows.Close()
				return 0, nil, err
			}
			b.edition, b.region = k.edition, k.region
			newMap[k] = b
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return 0, nil, err
		}
	}

	deltas := map[bucket]int{}
	var delE, delR []string
	var delC []int64
	var upE, upR, upRealm, upName, upFac []string
	var upC []int64
	for _, k := range keys {
		ob, had := oldMap[k]
		nb, has := newMap[k]
		if had && has && ob == nb {
			continue // unchanged contribution: zero writes!
		}
		if had {
			deltas[ob]--
		}
		if has {
			deltas[nb]++
			upE, upR, upC = append(upE, k.edition), append(upR, k.region), append(upC, k.charID)
			upRealm, upName, upFac = append(upRealm, nb.realmKey), append(upName, nb.nameKey), append(upFac, nb.faction)
		} else if had {
			delE, delR, delC = append(delE, k.edition), append(delR, k.region), append(delC, k.charID)
		}
	}
	if len(delC) > 0 {
		if _, err := tx.Exec(ctx, `DELETE FROM wc.serve_roster_profile_applied a
			USING unnest($1::text[], $2::text[], $3::bigint[]) u(e, r, c)
			WHERE a.edition = u.e AND a.region = u.r AND a.character_id = u.c`, delE, delR, delC); err != nil {
			return 0, nil, err
		}
	}
	if len(upC) > 0 {
		if _, err := tx.Exec(ctx, `INSERT INTO wc.serve_roster_profile_applied (edition, region, character_id, realm_key, name_key, faction)
			SELECT e, r, c, rk, nk, f FROM unnest($1::text[], $2::text[], $3::bigint[], $4::text[], $5::text[], $6::text[]) u(e, r, c, rk, nk, f)
			ON CONFLICT (edition, region, character_id) DO UPDATE
			SET realm_key = excluded.realm_key, name_key = excluded.name_key, faction = excluded.faction`,
			upE, upR, upC, upRealm, upName, upFac); err != nil {
			return 0, nil, err
		}
	}

	var bList []bucket
	for b, d := range deltas {
		if d != 0 {
			bList = append(bList, b)
		}
	}
	if len(bList) == 0 {
		return 0, nil, nil
	}
	sort.Slice(bList, func(i, j int) bool {
		a, b := bList[i], bList[j]
		if a.edition != b.edition {
			return a.edition < b.edition
		}
		if a.region != b.region {
			return a.region < b.region
		}
		if a.realmKey != b.realmKey {
			return a.realmKey < b.realmKey
		}
		if a.nameKey != b.nameKey {
			return a.nameKey < b.nameKey
		}
		return a.faction < b.faction
	})
	var wrote int64
	edSet := map[string]bool{}
	var editions, regions, realms, names, factions []string
	var counts []int32
	for _, b := range bList {
		editions = append(editions, b.edition)
		regions = append(regions, b.region)
		realms = append(realms, b.realmKey)
		names = append(names, b.nameKey)
		factions = append(factions, b.faction)
		counts = append(counts, int32(deltas[b]))
		edSet[b.edition] = true
	}
	// One transaction owns the ordered page. Apply net changes in one query
	// and reject missing decrements rather than silently losing a contribution.
	rows, err = tx.Query(ctx, `INSERT INTO wc.serve_profile_next AS a(edition,region,realm_key,name_key,faction,members)
 SELECT * FROM unnest($1::text[],$2::text[],$3::text[],$4::text[],$5::text[],$6::integer[])
 ORDER BY 1,2,3,4,5
 ON CONFLICT(edition,region,realm_key,name_key,faction)
 DO UPDATE SET members=a.members+excluded.members RETURNING members`, editions, regions, realms, names, factions, counts)
	if err != nil {
		return 0, nil, err
	}
	clean := false
	for rows.Next() {
		var n int
		if err := rows.Scan(&n); err != nil {
			rows.Close()
			return 0, nil, err
		}
		if n < 0 {
			rows.Close()
			return 0, nil, fmt.Errorf("roster profile contribution underflow")
		}
		if n == 0 {
			clean = true
		}
		wrote++
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return 0, nil, err
	}
	if clean {
		if _, err := tx.Exec(ctx, `DELETE FROM wc.serve_profile_next a USING unnest($1::text[],$2::text[],$3::text[],$4::text[],$5::text[]) k(e,r,rk,n,f)
 WHERE (a.edition,a.region,a.realm_key,a.name_key,a.faction)=(k.e,k.r,k.rk,k.n,k.f) AND a.members=0`, editions, regions, realms, names, factions); err != nil {
			return 0, nil, err
		}
	}
	touchedEds := make([]string, 0, len(edSet))
	for ed := range edSet {
		touchedEds = append(touchedEds, ed)
	}
	sort.Strings(touchedEds)
	if len(touchedEds) > 0 {
		if _, err := tx.Exec(ctx, `INSERT INTO wc.serve_meta_next (edition, cutoff, calculated_at)
			SELECT e, $2, now() FROM unnest($1::text[]) u(e)
			ON CONFLICT (edition) DO UPDATE SET cutoff = excluded.cutoff, calculated_at = excluded.calculated_at`,
			touchedEds, rosterCutoff); err != nil {
			return wrote, nil, err
		}
	}
	return wrote, touchedEds, nil
}

func foldRostersRound(ctx context.Context, pool *pgxpool.Pool) (int64, bool, error) {
	var wrote int64
	var read int
	ctx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `SET LOCAL lock_timeout='250ms'; SET LOCAL statement_timeout='3500ms'; SET LOCAL work_mem='4MB'; SET LOCAL max_parallel_workers_per_gather=0`); err != nil {
			return err
		}
		rows, err := tx.Query(ctx, `SELECT id, edition, region, realm_key, name_key, faction
			FROM wc.serve_roster_change ORDER BY id LIMIT $1`, rosterFoldBatch)
		if err != nil {
			return err
		}
		var ids []int64
		seen := map[rosterKey]bool{}
		var keys []rosterKey
		for rows.Next() {
			var id int64
			var k rosterKey
			if err := rows.Scan(&id, &k.edition, &k.region, &k.realmKey, &k.nameKey, &k.faction); err != nil {
				rows.Close()
				return err
			}
			ids = append(ids, id)
			if !seen[k] {
				seen[k] = true
				keys = append(keys, k)
			}
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}
		read = len(ids)
		if read == 0 {
			return nil
		}
		sort.Slice(keys, func(i, j int) bool {
			a, b := keys[i], keys[j]
			if a.edition != b.edition {
				return a.edition < b.edition
			}
			if a.region != b.region {
				return a.region < b.region
			}
			if a.realmKey != b.realmKey {
				return a.realmKey < b.realmKey
			}
			if a.nameKey != b.nameKey {
				return a.nameKey < b.nameKey
			}
			return a.faction < b.faction
		})
		n, touchedEds, err := recomputeRosters(ctx, tx, keys)
		if err != nil {
			return err
		}
		wrote = n
		if _, err := tx.Exec(ctx, `DELETE FROM wc.serve_roster_change WHERE id = ANY($1)`, ids); err != nil {
			return err
		}
		if len(touchedEds) > 0 {
			inval := make([]string, 0, len(touchedEds))
			for _, ed := range touchedEds {
				inval = append(inval, "skin:guildsindex:"+ed)
			}
			if err := feed.Invalidate(ctx, tx, "guild", inval); err != nil {
				return err
			}
		}
		return nil
	})
	return wrote, read == rosterFoldBatch, err
}

// recomputeRosters computes exact active-member counts for the given guild keys,
// writes only rows that differ (IS DISTINCT FROM), and deletes rosters that
// disappeared from marketlens_import.blizzard_guild_rosters.
func recomputeRosters(ctx context.Context, tx pgx.Tx, keys []rosterKey) (int64, []string, error) {
	eds := make([]string, len(keys))
	regs := make([]string, len(keys))
	realms := make([]string, len(keys))
	names := make([]string, len(keys))
	facs := make([]string, len(keys))
	for i, k := range keys {
		eds[i], regs[i], realms[i], names[i], facs[i] = k.edition, k.region, k.realmKey, k.nameKey, k.faction
	}

	var wrote int64
	edSet := map[string]bool{}

	// Upsert existing rosters only where (fetched_at, members, member_ids) changed.
	rows, err := tx.Query(ctx, `WITH target AS (
		SELECT r.source_game, r.region, r.realm_key, r.name_key, r.faction, r.fetched_at,
		       (SELECT count(DISTINCT (m->'character'->>'id')::bigint)::int
		          FROM jsonb_array_elements(
		                 CASE WHEN jsonb_typeof(r.members) = 'array' THEN r.members ELSE '[]'::jsonb END) m
		          LEFT JOIN marketlens_import.character_armory_profiles p
		            ON r.source_game <> 'forever' AND p.source_game = r.source_game AND p.region = r.region
		           AND p.character_id = (m->'character'->>'id')::bigint
		          LEFT JOIN marketlens_import.forever_armory_profiles fp
		            ON r.source_game = 'forever' AND fp.region = r.region
		           AND fp.character_id = (m->'character'->>'id')::bigint
		         WHERE (m->'character'->>'id') ~ '^[0-9]{1,18}$'
		           AND (m->'character'->>'id')::bigint <> 0
		           AND coalesce(p.last_login_at, fp.last_login_at) >= $6) AS members,
         ARRAY(SELECT DISTINCT (m->'character'->>'id')::bigint
               FROM jsonb_array_elements(CASE WHEN jsonb_typeof(r.members)='array' THEN r.members ELSE '[]'::jsonb END) m
               WHERE (m->'character'->>'id') ~ '^[0-9]{1,18}$' ORDER BY 1) AS member_ids
          FROM marketlens_import.blizzard_guild_rosters r
		  JOIN unnest($1::text[], $2::text[], $3::text[], $4::text[], $5::text[]) u(e, reg, rk, nk, fac)
		    ON r.source_game = u.e AND r.region = u.reg AND r.realm_key = u.rk AND r.name_key = u.nk AND r.faction = u.fac
	)
	INSERT INTO wc.serve_roster_next AS a (edition, region, realm_key, name_key, faction, fetched_at, members, member_ids)
	SELECT source_game, region, realm_key, name_key, faction, fetched_at, members, member_ids FROM target
	ON CONFLICT (edition, region, realm_key, name_key, faction) DO UPDATE
	   SET fetched_at = excluded.fetched_at, members = excluded.members, member_ids = excluded.member_ids
	 WHERE (a.fetched_at, a.members,a.member_ids) IS DISTINCT FROM (excluded.fetched_at, excluded.members,excluded.member_ids)
	RETURNING a.edition`, eds, regs, realms, names, facs, rosterCutoff)
	if err != nil {
		return 0, nil, fmt.Errorf("recomputeRosters upsert: %w", err)
	}
	for rows.Next() {
		var ed string
		if err := rows.Scan(&ed); err != nil {
			rows.Close()
			return wrote, nil, err
		}
		wrote++
		edSet[ed] = true
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return wrote, nil, err
	}

	// Delete any targeted keys that no longer exist in blizzard_guild_rosters.
	rows, err = tx.Query(ctx, `DELETE FROM wc.serve_roster_next a
		USING unnest($1::text[], $2::text[], $3::text[], $4::text[], $5::text[]) u(e, reg, rk, nk, fac)
		WHERE a.edition = u.e AND a.region = u.reg AND a.realm_key = u.rk AND a.name_key = u.nk AND a.faction = u.fac
		  AND NOT EXISTS (
		      SELECT 1 FROM marketlens_import.blizzard_guild_rosters r
		       WHERE r.source_game = u.e AND r.region = u.reg AND r.realm_key = u.rk AND r.name_key = u.nk AND r.faction = u.fac
		  )
		RETURNING a.edition`, eds, regs, realms, names, facs)
	if err != nil {
		return wrote, nil, fmt.Errorf("recomputeRosters delete: %w", err)
	}
	for rows.Next() {
		var ed string
		if err := rows.Scan(&ed); err != nil {
			rows.Close()
			return wrote, nil, err
		}
		wrote++
		edSet[ed] = true
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return wrote, nil, err
	}

	touchedEds := make([]string, 0, len(edSet))
	for ed := range edSet {
		touchedEds = append(touchedEds, ed)
	}
	sort.Strings(touchedEds)
	if len(touchedEds) > 0 {
		if _, err := tx.Exec(ctx, `INSERT INTO wc.serve_meta_next (edition, cutoff, calculated_at)
			SELECT e, $2, now() FROM unnest($1::text[]) u(e)
			ON CONFLICT (edition) DO UPDATE SET cutoff = excluded.cutoff, calculated_at = excluded.calculated_at`,
			touchedEds, rosterCutoff); err != nil {
			return wrote, nil, err
		}
	}
	return wrote, touchedEds, nil
}
