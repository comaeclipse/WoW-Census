package source

import (
	"context"
	"github.com/jackc/pgx/v5"
)

// History preserves the source writers' daily price facts and rejects older scans.
func History(ctx context.Context, tx pgx.Tx, game string, id, stamp, value, average, quantity int64) error {
	_, e := tx.Exec(ctx, `WITH accepted AS (
 INSERT INTO marketlens_import.ingest_history_watermarks AS w(game,id,day,captured_at) VALUES($1,$2,$3/86400,$3)
 ON CONFLICT(game,id,day) DO UPDATE SET captured_at=excluded.captured_at WHERE excluded.captured_at>w.captured_at RETURNING 1)
 INSERT INTO marketlens_import.history AS h(game,id,ts,mv,asp,q) SELECT $1,$2,$3/86400,$4,$5,$6 FROM accepted
 ON CONFLICT(game,id,ts) DO UPDATE SET mv=excluded.mv,asp=excluded.asp,q=excluded.q WHERE (h.mv,h.asp,h.q) IS DISTINCT FROM (excluded.mv,excluded.asp,excluded.q)`, game, id, stamp, value, average, quantity)
	return e
}
