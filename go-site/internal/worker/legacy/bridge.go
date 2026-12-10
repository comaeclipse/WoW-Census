// Package legacy bridges the legacy marketlens_import tables onto the Go
// feed during the transition (owner: Claude). Migration 1003 installs
// triggers that emit kind 'legacy_character' keyed by the legacy
// (game, character_key); the bridge resolves each key to a stable identity
// id and re-emits kind 'character', so downstream consumers see only ids.
//
// It is removed once Codex's Go ingest writes the authoritative tables and
// emits 'character' itself.
package legacy

import (
	"context"
	"fmt"
	"sort"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"

	"wowcensus.io/go-site/internal/worker/feed"
	"wowcensus.io/go-site/internal/worker/identity"
)

// Consumer is the bridge's wc.feed_consumer name.
const Consumer = "legacy_bridge"

// ReconcileBatch bounds the keys re-emitted per pass after a legacy TRUNCATE.
const ReconcileBatch = 20000

type legacyKey struct{ edition, game, key string }

// Apply processes one claimed batch inside the feed transaction.
func Apply(ctx context.Context, tx pgx.Tx, items []feed.Item) error {
	var keys []legacyKey
	for _, it := range items {
		switch it.Kind {
		case "legacy_character":
			game, ck, ok := strings.Cut(it.Key, "\x1f")
			if !ok {
				return fmt.Errorf("legacy bridge: malformed key %q", it.Key)
			}
			keys = append(keys, legacyKey{it.Edition, game, ck})
		case "legacy_table":
			if err := reconcile(ctx, tx, it.Key); err != nil {
				return err
			}
		default:
			return fmt.Errorf("legacy bridge: unexpected kind %q", it.Kind)
		}
	}
	if len(keys) == 0 {
		return nil
	}
	sort.Slice(keys, func(i, j int) bool {
		a, b := keys[i], keys[j]
		if a.edition != b.edition {
			return a.edition < b.edition
		}
		if a.game != b.game {
			return a.game < b.game
		}
		return a.key < b.key
	})
	eds := make([]string, len(keys))
	games := make([]string, len(keys))
	cks := make([]string, len(keys))
	for i, k := range keys {
		eds[i], games[i], cks[i] = k.edition, k.game, k.key
	}

	// Serialize workers on these keys (applied rows may not exist yet).
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(h) FROM (
			SELECT DISTINCT hashtextextended('wclegacy:' || e || chr(31) || g || chr(31) || k, 0) AS h
			  FROM unnest($1::text[], $2::text[], $3::text[]) AS u(e, g, k)) s ORDER BY h`, eds, games, cks); err != nil {
		return err
	}

	// Current legacy state and the identity each key counted as before. The
	// region comes from the canonical collection (census_aliases maps old
	// region-less collections to region-labelled ones), as the census does, so
	// one character seen under both names resolves to one identity.
	rows, err := tx.Query(ctx, `
		SELECT u.e, u.g, u.k, c.character_key IS NOT NULL,
		       coalesce(c.realm, ''), coalesce(c.name, ''),
		       coalesce(CASE WHEN coalesce(a.alias, c.game) ~ '^realm:(us|eu|kr|tw|cn):'
		                     THEN split_part(coalesce(a.alias, c.game), ':', 2)
		                     ELSE marketlens_import.collection_region_at(c.game, c.last_seen) END, ''),
		       li.id
		  FROM unnest($1::text[], $2::text[], $3::text[]) AS u(e, g, k)
		  LEFT JOIN marketlens_import.characters c
		         ON c.game = u.g AND c.source_game = u.e AND c.character_key = u.k
		  LEFT JOIN marketlens_import.census_aliases a ON a.old_game = c.game
		  LEFT JOIN wc.legacy_identity li
		         ON li.source_game = u.e AND li.game = u.g AND li.character_key = u.k`, eds, games, cks)
	if err != nil {
		return err
	}
	type state struct {
		k       legacyKey
		present bool
		in      identity.Character
		prev    *int64
	}
	var st []state
	for rows.Next() {
		var s state
		var realm, name, region string
		if err := rows.Scan(&s.k.edition, &s.k.game, &s.k.key, &s.present, &realm, &name, &region, &s.prev); err != nil {
			return err
		}
		if s.present {
			// The legacy key is "<source>:<realm slug>:<lowercased name>"; fall
			// back to its parts when the row has no realm or name.
			parts := strings.SplitN(s.k.key, ":", 3)
			if name == "" && len(parts) == 3 {
				name = parts[2]
			}
			if realm == "" && len(parts) == 3 {
				realm = parts[1]
			}
			s.present = name != ""
			s.in = identity.Character{Edition: s.k.edition, Region: region, Realm: realm, Name: name}
		}
		st = append(st, s)
	}
	if err := rows.Err(); err != nil {
		return err
	}

	var in []identity.Character
	for _, s := range st {
		if s.present {
			in = append(in, s.in)
		}
	}
	ids, err := identity.ResolveCharacters(ctx, tx, in)
	if err != nil {
		return err
	}

	emit := map[string][]string{} // edition -> identity ids
	var upE, upG, upK []string
	var upID []int64
	var delE, delG, delK []string
	j := 0
	for _, s := range st {
		if s.present {
			id := ids[j]
			j++
			emit[s.k.edition] = append(emit[s.k.edition], strconv.FormatInt(id, 10))
			if s.prev != nil && *s.prev != id {
				emit[s.k.edition] = append(emit[s.k.edition], strconv.FormatInt(*s.prev, 10))
			}
			if s.prev == nil || *s.prev != id {
				upE, upG, upK, upID = append(upE, s.k.edition), append(upG, s.k.game), append(upK, s.k.key), append(upID, id)
			}
		} else if s.prev != nil {
			emit[s.k.edition] = append(emit[s.k.edition], strconv.FormatInt(*s.prev, 10))
			delE, delG, delK = append(delE, s.k.edition), append(delG, s.k.game), append(delK, s.k.key)
		}
	}
	if len(upE) > 0 {
		if _, err := tx.Exec(ctx, `INSERT INTO wc.legacy_identity (source_game, game, character_key, id)
			SELECT * FROM unnest($1::text[], $2::text[], $3::text[], $4::bigint[])
			ON CONFLICT (source_game, game, character_key) DO UPDATE SET id = excluded.id`, upE, upG, upK, upID); err != nil {
			return err
		}
	}
	if len(delE) > 0 {
		if _, err := tx.Exec(ctx, `DELETE FROM wc.legacy_identity li
			USING unnest($1::text[], $2::text[], $3::text[]) AS u(e, g, k)
			WHERE li.source_game = u.e AND li.game = u.g AND li.character_key = u.k`, delE, delG, delK); err != nil {
			return err
		}
	}
	editions := make([]string, 0, len(emit))
	for e := range emit {
		editions = append(editions, e)
	}
	sort.Strings(editions)
	for _, e := range editions {
		if err := feed.Emit(ctx, tx, "character", e, emit[e]); err != nil {
			return err
		}
	}
	return nil
}

// reconcile re-emits, in bounded batches, every legacy key the bridge has
// applied, so a TRUNCATE (with or without a reload) is re-evaluated without
// a global rebuild. While keys remain it re-emits its own item, which keeps it
// pending (its version moves on) for the next pass.
func reconcile(ctx context.Context, tx pgx.Tx, table string) error {
	var after string
	err := tx.QueryRow(ctx, `INSERT INTO wc.legacy_reconcile (tbl) VALUES ($1)
		ON CONFLICT (tbl) DO UPDATE SET tbl = excluded.tbl RETURNING after`, table).Scan(&after)
	if err != nil {
		return err
	}
	rows, err := tx.Query(ctx, `SELECT source_game, wc.legacy_key(game, character_key) AS k
		  FROM wc.legacy_identity
		 WHERE (source_game || chr(31) || game || chr(31) || character_key) > $1
		 ORDER BY source_game || chr(31) || game || chr(31) || character_key
		 LIMIT $2`, after, ReconcileBatch)
	if err != nil {
		return err
	}
	byEd := map[string][]string{}
	var last string
	n := 0
	for rows.Next() {
		var e, k string
		if err := rows.Scan(&e, &k); err != nil {
			return err
		}
		byEd[e] = append(byEd[e], k)
		last = e + "\x1f" + k
		n++
	}
	if err := rows.Err(); err != nil {
		return err
	}
	eds := make([]string, 0, len(byEd))
	for e := range byEd {
		eds = append(eds, e)
	}
	sort.Strings(eds)
	for _, e := range eds {
		if err := feed.Emit(ctx, tx, "legacy_character", e, byEd[e]); err != nil {
			return err
		}
	}
	if n < ReconcileBatch {
		_, err := tx.Exec(ctx, `DELETE FROM wc.legacy_reconcile WHERE tbl = $1`, table)
		return err
	}
	if _, err := tx.Exec(ctx, `UPDATE wc.legacy_reconcile SET after = $2 WHERE tbl = $1`, table, last); err != nil {
		return err
	}
	return feed.Emit(ctx, tx, "legacy_table", "*", []string{table})
}
