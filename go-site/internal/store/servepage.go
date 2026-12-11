package store

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"
)

// ServePage reads a finished page model stored by the web process.
// Missing table or missing key is a miss, not an error.
func (s *Store) ServePage(ctx context.Context, key string) ([]byte, bool, error) {
	var body []byte
	err := s.db.QueryRow(ctx, `SELECT body FROM wc.serve_page WHERE key = $1`, key).Scan(&body)
	if errors.Is(err, pgx.ErrNoRows) || missingTable(err) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	return body, true, nil
}

// PutServePage stores a finished page model. A database without the table is a no-op.
func (s *Store) PutServePage(ctx context.Context, key string, body []byte) error {
	_, err := s.db.Exec(ctx, `INSERT INTO wc.serve_page (key, body, built_at) VALUES ($1, $2::jsonb, now())
		ON CONFLICT (key) DO UPDATE SET body = EXCLUDED.body, built_at = now()`, key, body)
	if missingTable(err) {
		return nil
	}
	return err
}

// ServePageFresh reports whether key exists in wc.serve_page and was built within maxAgeSeconds.
func (s *Store) ServePageFresh(ctx context.Context, key string, maxAgeSeconds int) (bool, error) {
	var ok bool
	err := s.db.QueryRow(ctx, `SELECT EXISTS (
		SELECT 1 FROM wc.serve_page
		WHERE key = $1 AND built_at >= now() - make_interval(secs => $2)
	)`, key, maxAgeSeconds).Scan(&ok)
	if missingTable(err) {
		return false, nil
	}
	return ok, err
}
