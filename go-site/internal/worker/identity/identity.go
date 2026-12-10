// Package identity maps natural character and guild keys to stable ids.
// Owner: Claude. Schema: db/migrations/1002_identity.sql. Rules:
// docs/go-native/COORDINATION.md.
//
// Call Resolve* inside the transaction that writes the authoritative rows,
// once per batch, BEFORE locking or writing those rows (it takes advisory
// locks on the natural keys in a global order). Pass names and realms as seen:
// normalisation happens in the database, matching the legacy character_key.
package identity

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"
)

// Character is what an ingester knows about a character.
type Character struct {
	Edition  string // source_game key, e.g. "classic-progression", "forever", "retail"
	Region   string // "us", "eu", "kr", "tw", "cn"; "" if the source has none
	Realm    string // realm name as seen; ignored for WoW: Forever (no stable realms)
	Name     string // character name as seen (case and accents preserved)
	ArmoryID int64  // Blizzard character id when known, else 0; ignored for WoW: Forever
}

// Guild is what an ingester knows about a guild.
type Guild struct {
	Edition string
	Region  string
	Realm   string // ignored for WoW: Forever, which scopes guilds by ruleset
	Name    string
	Ruleset string // WoW: Forever only (Normal, PvP, Roleplay, Roleplay PvP), else ""
	Faction string // "Alliance", "Horde", or "" when unknown
}

// ResolveCharacters returns one stable id per input, in input order, creating
// ids for unseen characters. It never merges: a Blizzard id seen under a new
// name or realm keeps its identity (rename or transfer) and the name moves to
// it; a name taken over by a different Blizzard id gets a new identity. The
// identity that lost a name is emitted as a 'character' change.
func ResolveCharacters(ctx context.Context, tx pgx.Tx, in []Character) ([]int64, error) {
	if len(in) == 0 {
		return nil, nil
	}
	ed := make([]string, len(in))
	rg := make([]string, len(in))
	rl := make([]string, len(in))
	nm := make([]string, len(in))
	ar := make([]int64, len(in))
	for i, c := range in {
		ed[i], rg[i], rl[i], nm[i], ar[i] = c.Edition, c.Region, c.Realm, c.Name, c.ArmoryID
	}
	var ids []int64
	if err := tx.QueryRow(ctx, `SELECT wc.resolve_characters($1, $2, $3, $4, $5)`, ed, rg, rl, nm, ar).Scan(&ids); err != nil {
		return nil, fmt.Errorf("identity: resolve characters: %w", err)
	}
	return ids, nil
}

// ResolveGuilds is ResolveCharacters for guilds. Guilds are scoped by realm
// and faction, or by ruleset and faction in WoW: Forever.
func ResolveGuilds(ctx context.Context, tx pgx.Tx, in []Guild) ([]int64, error) {
	if len(in) == 0 {
		return nil, nil
	}
	ed := make([]string, len(in))
	rg := make([]string, len(in))
	rl := make([]string, len(in))
	nm := make([]string, len(in))
	rs := make([]string, len(in))
	fa := make([]string, len(in))
	for i, g := range in {
		ed[i], rg[i], rl[i], nm[i], rs[i], fa[i] = g.Edition, g.Region, g.Realm, g.Name, g.Ruleset, g.Faction
	}
	var ids []int64
	if err := tx.QueryRow(ctx, `SELECT wc.resolve_guilds($1, $2, $3, $4, $5, $6)`, ed, rg, rl, nm, rs, fa).Scan(&ids); err != nil {
		return nil, fmt.Errorf("identity: resolve guilds: %w", err)
	}
	return ids, nil
}

// MergeCharacters folds loser into survivor (reconciler only; never ingest).
// Both ids are emitted so every consumer subtracts the loser's contribution.
func MergeCharacters(ctx context.Context, tx pgx.Tx, loser, survivor int64, reason string) error {
	if _, err := tx.Exec(ctx, `SELECT wc.merge_characters($1, $2, $3)`, loser, survivor, reason); err != nil {
		return fmt.Errorf("identity: merge %d into %d: %w", loser, survivor, err)
	}
	return nil
}
