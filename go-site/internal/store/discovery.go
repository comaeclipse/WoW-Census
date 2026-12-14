package store

import (
	"context"
	"time"
)

// The daily snapshot is independent of the live activity and census readers.
func (s *Store) HomeDiscovery(ctx context.Context) (time.Time, map[string]int64, error) {
	rows, err := s.db.Query(ctx, "SELECT as_of,edition,discovered FROM wc.home_discovery_by_edition")
	if err != nil {
		if missingTable(err) {
			return time.Time{}, nil, nil
		}
		return time.Time{}, nil, err
	}
	defer rows.Close()
	var asOf time.Time
	counts := make(map[string]int64, 8)
	for rows.Next() {
		var ed string
		var n int64
		var stamp time.Time
		if err := rows.Scan(&stamp, &ed, &n); err != nil {
			return time.Time{}, nil, err
		}
		if (!asOf.IsZero() && !stamp.Equal(asOf)) || counts[ed] != 0 || n <= 0 {
			return time.Time{}, nil, nil
		}
		asOf = stamp
		counts[ed] = n
	}
	return asOf, counts, rows.Err()
}
