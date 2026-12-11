package armory

import (
	"context"
	"github.com/jackc/pgx/v5"
	"time"
	"wowcensus.io/go-site/internal/ingest/source"
)

func retainDocument(ctx context.Context, tx pgx.Tx, edition, region string, id int64, endpoint, hash string, at time.Time, raw []byte) (bool, error) {
	var old string
	var checked time.Time
	err := tx.QueryRow(ctx, `SELECT content_sha256,checked_at FROM marketlens_import.ingest_armory_document_refs WHERE source_game=$1 AND region=$2 AND character_id=$3 AND endpoint=$4 FOR UPDATE`, edition, region, id, endpoint).Scan(&old, &checked)
	if err != nil && err != pgx.ErrNoRows {
		return false, err
	}
	if err == nil && !at.After(checked) {
		return false, nil
	}
	if old == hash {
		_, err = tx.Exec(ctx, `UPDATE marketlens_import.ingest_armory_document_refs SET checked_at=$5 WHERE source_game=$1 AND region=$2 AND character_id=$3 AND endpoint=$4 AND checked_at<$5`, edition, region, id, endpoint, at)
		return false, err
	}
	if _, err = tx.Exec(ctx, `INSERT INTO marketlens_import.ingest_armory_documents(content_sha256,document) VALUES($1,$2) ON CONFLICT DO NOTHING`, hash, string(raw)); err != nil {
		return false, err
	}
	n, err := source.Upsert(ctx, tx, "ingest_armory_document_refs", []string{"source_game", "region", "character_id", "endpoint"}, map[string]any{"source_game": edition, "region": region, "character_id": id, "endpoint": endpoint, "content_sha256": hash, "checked_at": at}, "excluded.checked_at>ingest_armory_document_refs.checked_at")
	return n > 0, err
}
