package dungeoncatalog

import (
	"context"
	"encoding/json"
	"github.com/jackc/pgx/v5"
	"testing"
	"time"
	"wowcensus.io/go-site/internal/ingest/staging"
	"wowcensus.io/go-site/internal/testkit"
)

func TestScopeFeedAndDuplicate(t *testing.T) {
	d := testkit.New(t)
	ctx := context.Background()
	d.Exec(t, `INSERT INTO wc.feed_consumer(name,owner,kinds) VALUES('catalog-test','grok','{dungeon_catalog}')`)
	c := Capture{Scope: "catalog:forever-journal", Format: "lua", CapturedAt: time.Now().UTC(), Bytes: []byte(`Dungeons={test={name="Test"}}`)}
	for i := 0; i < 2; i++ {
		b, _ := json.Marshal(c)
		plan, e := Prepare(ctx, staging.Submission{Edition: "forever", Payload: b})
		if e != nil {
			t.Fatal(e)
		}
		if e = pgx.BeginFunc(ctx, d.Pool, func(tx pgx.Tx) error {
			for _, a := range plan {
				if _, e := a(ctx, tx); e != nil {
					return e
				}
			}
			return nil
		}); e != nil {
			t.Fatal(e)
		}
	}
	var key string
	var version int
	if e := d.Pool.QueryRow(ctx, `SELECT key,version FROM wc.feed_pending WHERE consumer='catalog-test'`).Scan(&key, &version); e != nil || key != c.Scope || version != 1 {
		t.Fatal(key, version, e)
	}
}
