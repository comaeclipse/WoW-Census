package companion

import (
	"context"
	"fmt"
	"github.com/jackc/pgx/v5"
	"strconv"
	"strings"
	"wowcensus.io/go-site/internal/ingest"
	"wowcensus.io/go-site/internal/ingest/staging"
	"wowcensus.io/go-site/internal/worker/feed"
)

func prepareRowScans(in staging.Submission, b Bucket) ([]ingest.Apply, error) {
	var plan []ingest.Apply
	for _, key := range sequence(t(b.Raw["rowScans"])) {
		scan := t(t(b.Raw["rowScans"])[key])
		at := n(scan["t"])
		raw := strings.ReplaceAll(s(scan["data"]), "\r\n", "\n")
		if at <= 0 {
			continue
		}
		if !strings.HasPrefix(raw, "MLR1\n") {
			return nil, fmt.Errorf("unknown row scan format")
		}
		mode := s(scan["mode"])
		if mode == "" {
			mode = "getAll"
		}
		var rows [][]any
		itemIDs := map[int64]bool{}
		count := int64(0)
		for _, line := range strings.Split(raw[5:], "\n") {
			if line == "" {
				continue
			}
			f := strings.SplitN(line, "\t", 2)
			if len(f) != 2 {
				return nil, fmt.Errorf("invalid scan row")
			}
			id, err := strconv.ParseInt(f[0], 10, 32)
			if err != nil || id <= 0 {
				return nil, fmt.Errorf("invalid scan item")
			}
			for _, tuple := range strings.Split(f[1], ",") {
				parts := strings.SplitN(tuple, "*", 2)
				fields := strings.Split(parts[0], ":")
				if len(fields) != 3 {
					return nil, fmt.Errorf("invalid scan tuple")
				}
				v := make([]int64, 3)
				for i, s := range fields {
					v[i], err = strconv.ParseInt(s, 10, 64)
					if err != nil {
						return nil, err
					}
				}
				if v[0] <= 0 || v[1] <= 0 {
					continue
				}
				times := int64(1)
				if len(parts) == 2 {
					times, err = strconv.ParseInt(parts[1], 10, 32)
					if err != nil || times < 1 {
						return nil, fmt.Errorf("invalid scan multiplicity")
					}
				}
				count += times
				itemIDs[id] = true
				rows = append(rows, []any{b.Source, b.Key, at, id, v[0], v[1], v[2], times})
			}
		}
		if len(rows) == 0 {
			continue
		}

		// The legacy schema has a parent FK. Insert the declared scan first;
		// completion is represented separately so consumers never use partial rows.
		owner := in.Key()
		plan = append(plan, func(ctx context.Context, tx pgx.Tx) (int64, error) {
			tag, err := tx.Exec(ctx, `INSERT INTO marketlens_import.auction_row_scans VALUES($1,$2,$3,$4,$5,$6,$7) ON CONFLICT DO NOTHING`, b.Source, b.Key, at, mode, count, len(itemIDs), staging.Hash(in.Payload))
			if err != nil {
				return 0, err
			}
			if tag.RowsAffected() > 0 {
				_, err = tx.Exec(ctx, `INSERT INTO marketlens_import.ingest_row_scan_state(source_game,bucket,scanned_at,submission) VALUES($1,$2,$3,$4) ON CONFLICT DO NOTHING`, b.Source, b.Key, at, owner)
			}
			if err != nil {
				return 0, err
			}
			var busy bool
			if err = tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM marketlens_import.ingest_row_scan_state WHERE source_game=$1 AND bucket=$2 AND scanned_at=$3 AND submission<>$4 AND NOT completed)`, b.Source, b.Key, at, owner).Scan(&busy); err != nil {
				return 0, err
			}
			if busy {
				return 0, fmt.Errorf("row scan is still importing from another retained submission")
			}
			return 0, nil
		})

		for start := 0; start < len(rows); start += 100 {
			end := min(start+100, len(rows))
			batch := rows[start:end]
			plan = append(plan, func(ctx context.Context, tx pgx.Tx) (int64, error) {
				var allowed bool
				if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM marketlens_import.ingest_row_scan_state WHERE source_game=$1 AND bucket=$2 AND scanned_at=$3 AND submission=$4 AND NOT completed)`, b.Source, b.Key, at, owner).Scan(&allowed); err != nil {
					return 0, err
				}
				if !allowed {
					return 0, nil
				}
				var changed int64
				for _, row := range batch {
					tag, err := tx.Exec(ctx, `INSERT INTO marketlens_import.auction_scan_rows VALUES($1,$2,$3,$4,$5,$6,$7,$8) ON CONFLICT DO NOTHING`, row...)
					if err != nil {
						return 0, err
					}
					changed += tag.RowsAffected()
				}
				return changed, nil
			})
		}
		plan = append(plan, func(ctx context.Context, tx pgx.Tx) (int64, error) {
			tag, err := tx.Exec(ctx, `UPDATE marketlens_import.ingest_row_scan_state SET completed=true WHERE source_game=$1 AND bucket=$2 AND scanned_at=$3 AND submission=$4 AND NOT completed`, b.Source, b.Key, at, owner)
			if err != nil {
				return 0, err
			}
			if tag.RowsAffected() > 0 {
				err = feed.Emit(ctx, tx, "auction_house", b.Source, []string{b.Game})
			}
			return tag.RowsAffected(), err
		})
	}
	return plan, nil
}
