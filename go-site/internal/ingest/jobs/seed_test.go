package jobs

import (
	"context"
	"testing"
	"wowcensus.io/go-site/internal/testkit"
)

func TestQueueSeedResumesAndDoesNotRewriteExistingQueue(t *testing.T) {
	d := testkit.New(t)
	ctx := context.Background()
	d.Exec(t, `INSERT INTO marketlens_import.character_armory_profiles(source_game,public_id,region,character_id,realm_name,realm_slug,name,name_slug,fetched_at) VALUES('retail','123456789012','eu',2,'Test Realm','test-realm','Test','test',now())`)
	job := queueSeedJob()
	if n, e := job.Run(ctx, d.Pool); e != nil || n != 1 {
		t.Fatal(n, e)
	}
	if n, e := job.Run(ctx, d.Pool); e != nil || n != 0 {
		t.Fatal("seed replay", n, e)
	}
	var count int
	if e := d.Pool.QueryRow(ctx, `SELECT count(*) FROM marketlens_import.ingest_queue_seed WHERE done`).Scan(&count); e != nil || count != 2 {
		t.Fatal(count, e)
	}
}
