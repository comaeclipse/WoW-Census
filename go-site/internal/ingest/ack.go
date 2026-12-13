package ingest

import (
	"context"

	"github.com/jackc/pgx/v5"

	"wowcensus.io/go-site/internal/ingest/staging"
)

// remoteAcknowledged lists the sources whose senders are told, after commit,
// that an upload is live. Only companion uploads have such a sender
// (companion.DeliverAcknowledgements). Every other source is internal: its
// committed receipt is the whole record, and an acknowledgement row would
// never be sent.
var remoteAcknowledged = map[string]bool{"companion": true}

// queueAcknowledgement records a pending remote acknowledgement in the import
// transaction, so it commits exactly when the receipt does.
func queueAcknowledgement(ctx context.Context, tx pgx.Tx, key string, in staging.Submission) error {
	if !remoteAcknowledged[in.Source] {
		return nil
	}
	_, err := tx.Exec(ctx, `INSERT INTO marketlens_import.ingest_acknowledgements(submission_key,source,source_receipt_id) VALUES($1,$2,$3)`, key, in.Source, in.ID)
	return err
}
