package store

import (
	"context"

	"github.com/jackc/pgx/v5"
)

// Forever's talents and gear pages read build-forever-talent-gear.php's tables (forever_talent_page_*,
// forever_gear_page_*): one packed record per sampled character, fields as indexes into a value list.

type PackedSummary struct {
	LastT    int64
	Coverage map[string]int64
	Sources  map[string]int64
}

type TalentRow struct {
	Refs    []int32 // classFile, race, realm, faction, classification, provenance (-1 = none)
	Hybrid  bool
	Talents []int32 // indexes into Names
}

type TalentPacked struct {
	PackedSummary
	Values map[string][]string
	Names  []string
	Rows   []TalentRow
}

type GearItem struct {
	ID      int64
	Name    string
	Quality int
	Icon    string
}

type GearRow struct {
	Refs                   []int32 // classFile, race, realm, faction
	Slots, Items, Enchants []int32
}

type GearPacked struct {
	PackedSummary
	Values map[string][]string
	Items  []GearItem
	Rows   []GearRow
}

func (s *Store) readOnly(ctx context.Context, fn func(pgx.Tx) error) error {
	tx, err := s.db.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	return fn(tx)
}

func (s *Store) ForeverTalentPacked(ctx context.Context) (*TalentPacked, error) {
	return s.TalentPage(ctx, "forever")
}

func (s *Store) ForeverGearPacked(ctx context.Context) (*GearPacked, error) {
	return s.GearPage(ctx, "forever")
}

// ForeverTalentIcons maps class name -> talent name -> icon from the class profile rollup.
func (s *Store) ForeverTalentIcons(ctx context.Context) (map[string]map[string]string, error) {
	out := map[string]map[string]string{}
	rows, err := s.db.Query(ctx, `SELECT DISTINCT ON (class_file, name) class_file, name, icon
		FROM wc_serve.profile_talent
		WHERE edition = 'forever' AND icon <> ''
		ORDER BY class_file, name`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var cf, name, icon string
		if err := rows.Scan(&cf, &name, &icon); err != nil {
			return nil, err
		}
		if out[cf] == nil {
			out[cf] = map[string]string{}
		}
		out[cf][name] = icon
	}
	return out, rows.Err()
}
