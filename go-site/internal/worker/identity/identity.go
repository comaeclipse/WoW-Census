// Package identity maps natural character and guild keys to stable ids.
// Owner: Claude. Signature agreed in docs/go-native/COORDINATION.md.
// The implementation (wc.identity tables, migration 1002) lands next; until
// then Resolve returns ErrNotReady, so callers can compile and test against
// the signature.
package identity

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"
)

// ErrNotReady is returned until the identity tables are migrated.
var ErrNotReady = errors.New("identity: not implemented yet (migration 1002)")

// Character is what an ingester knows about a character.
type Character struct {
	Edition  string // source_game key, e.g. "classic-progression", "forever", "retail"
	Region   string // "us", "eu", "kr", "tw", "cn"; "" if the source has none
	Realm    string // realm name as seen; "" for WoW: Forever (no stable realms)
	Name     string // character name as seen (case and accents preserved)
	ArmoryID int64  // Blizzard character id when known, else 0
}

// Guild is what an ingester knows about a guild.
type Guild struct {
	Edition string
	Region  string
	Realm   string // "" for WoW: Forever, which merges guilds by region + ruleset
	Name    string
	Ruleset string // WoW: Forever only, else ""
}

// ResolveCharacters returns one stable id per input, in input order, creating
// ids for unseen characters. Runs inside the caller's transaction, locks in key
// order, and never merges: when keys conflict (an Armory id seen under a new
// name or realm) it returns the Armory id's existing identity and records the
// rename or transfer, so consumers see the same id with new dimensions.
func ResolveCharacters(ctx context.Context, tx pgx.Tx, in []Character) ([]int64, error) {
	return nil, ErrNotReady
}

// ResolveGuilds is ResolveCharacters for guilds.
func ResolveGuilds(ctx context.Context, tx pgx.Tx, in []Guild) ([]int64, error) {
	return nil, ErrNotReady
}
