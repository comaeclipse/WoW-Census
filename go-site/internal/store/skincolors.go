package store

import (
	"context"

	"github.com/jackc/pgx/v5"
)

// Skin colour samples, ported from laragon-php/src/SkinColors.php (Retail) and ForeverSkinColors.php
// (forever-skin-data.json, loaded into forever_skin_* tables).

type SkinRow struct {
	Race               string
	OptionID, ChoiceID int
	Hex                *string
	N                  int
}

// RetailSkinQueried is characters queried per race.
func (s *Store) RetailSkinQueried(ctx context.Context) (map[string]int, error) {
	rows, err := s.db.Query(ctx, `SELECT race_at_query, COUNT(*)::int FROM marketlens_import.character_appearance_latest
		WHERE source_game='retail' GROUP BY 1`)
	list, err := collect(rows, err, func(r pgx.Rows) (SkinRow, error) {
		var x SkinRow
		return x, r.Scan(&x.Race, &x.N)
	})
	out := map[string]int{}
	for _, x := range list {
		out[x.Race] = x.N
	}
	return out, err
}

// RetailSkinRows is retail_skin_race_sample()'s option rows for every race, each race's rows by n desc, choice id.
func (s *Store) RetailSkinRows(ctx context.Context) ([]SkinRow, error) {
	rows, err := s.db.Query(ctx, `SELECT race_at_query, skin_option_id, skin_choice_id, swatch_hex, COUNT(*)::int AS n
		FROM marketlens_import.character_appearance_latest
		WHERE source_game='retail' AND skin_choice_id IS NOT NULL
		GROUP BY race_at_query, skin_option_id, skin_choice_id, swatch_hex ORDER BY race_at_query, n DESC, skin_choice_id`)
	return collect(rows, err, scanSkinRow)
}

// RetailSkinSpectrum is retail_skin_spectrum_data()'s rows (race, option, hex, n), unordered as in PHP.
func (s *Store) RetailSkinSpectrum(ctx context.Context) ([]SkinRow, error) {
	rows, err := s.db.Query(ctx, `SELECT race_at_query, skin_option_id, 0, swatch_hex, COUNT(*)::int AS n
		FROM marketlens_import.character_appearance_latest
		WHERE source_game='retail' AND skin_choice_id IS NOT NULL
		GROUP BY race_at_query, skin_option_id, swatch_hex`)
	return collect(rows, err, scanSkinRow)
}

func scanSkinRow(r pgx.Rows) (SkinRow, error) {
	var x SkinRow
	return x, r.Scan(&x.Race, &x.OptionID, &x.ChoiceID, &x.Hex, &x.N)
}

type ForeverSkinData struct {
	Requested, OK, NotFound int
	Queried                 map[string]int
	Rows                    []SkinRow // file order, N = 1
}

func (s *Store) ForeverSkin(ctx context.Context) (*ForeverSkinData, error) {
	d := &ForeverSkinData{Queried: map[string]int{}}
	if err := s.site.QueryRow(ctx, `SELECT requested, status_200, status_404 FROM marketlens_import.forever_skin_sample_meta`).
		Scan(&d.Requested, &d.OK, &d.NotFound); err != nil {
		if missingTable(err) || err == pgx.ErrNoRows {
			return d, nil
		}
		return nil, err
	}
	rows, err := s.site.Query(ctx, `SELECT race, queried FROM marketlens_import.forever_skin_race_queries`)
	q, err := collect(rows, err, func(r pgx.Rows) (SkinRow, error) {
		var x SkinRow
		return x, r.Scan(&x.Race, &x.N)
	})
	if err != nil {
		return nil, err
	}
	for _, x := range q {
		d.Queried[x.Race] = x.N
	}
	rows, err = s.site.Query(ctx, `SELECT race, option_id, choice_id, swatch_hex, 1 FROM marketlens_import.forever_skin_samples ORDER BY race_seq, seq`)
	d.Rows, err = collect(rows, err, scanSkinRow)
	return d, err
}
