package ingest_test

import (
	"context"
	"testing"

	"wowcensus.io/go-site/internal/ingest"
	"wowcensus.io/go-site/internal/testkit"
)

func TestFeedAgeBackpressure(t *testing.T) {
	d := testkit.New(t)
	if err := ingest.Backpressure(context.Background(), d.Pool); err != nil {
		t.Fatal(err)
	}
	d.Exec(t, `INSERT INTO wc.feed_consumer(name,owner,kinds) VALUES('slow','claude','{character}');
	 SELECT wc.feed_emit('character','retail',ARRAY['1']);
	 UPDATE wc.feed_pending SET changed_at=now()-interval '6 minutes';`)
	if err := ingest.Backpressure(context.Background(), d.Pool); err == nil {
		t.Fatal("ignored stalled consumer")
	}
	d.Exec(t, `DELETE FROM wc.feed_pending`)
	if err := ingest.Backpressure(context.Background(), d.Pool); err != nil {
		t.Fatal(err)
	}
}
