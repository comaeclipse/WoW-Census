package tw

import (
	"context"
	"strings"
	"testing"
	"time"
	"wowcensus.io/go-site/internal/ingest"
	"wowcensus.io/go-site/internal/ingest/staging"
	"wowcensus.io/go-site/internal/testkit"
)

func TestSourceMergeIdentityAndDuplicate(t *testing.T) {
	raw := []byte("slug,name,level,race,class,faction,guild,itemLevel,honorableKills,first_seen,last_seen\nhero-one,Hero One,30,Human,Warrior,Alliance,,20,4,2026-11-16 03:48,2026-11-16 04:00\nhero-one,Changed Name,31,,,,Guild,19,5,2026-11-15 03:48,2026-11-17 04:00\n")
	rows, e := decode(raw)
	if e != nil || len(rows) != 1 || rows[0].name != "Hero One" || *rows[0].level != 31 || *rows[0].item != 20 || rows[0].first.Day() != 15 {
		t.Fatal(rows, e)
	}
	if _, e = decode([]byte(strings.Replace(string(raw), "hero-one,Changed Name", "other-slug,Hero One", 1))); e == nil {
		t.Fatal("accepted conflicting name slugs")
	}
	d := testkit.New(t)
	d.Exec(t, `DELETE FROM wc.feed_consumer;INSERT INTO wc.feed_consumer(name,owner,kinds) VALUES('tw-test','claude','{character}')`)
	spool, e := staging.Open(t.TempDir())
	if e != nil {
		t.Fatal(e)
	}
	w := ingest.Worker{Pool: d.Pool, Spool: spool, Plans: map[string]ingest.PreparePlan{Kind: Prepare}}
	for _, id := range []string{"first", "retry"} {
		key, e := spool.Put(staging.Submission{Source: "fixture", ID: id, Edition: "forever", Region: "tw", Kind: Kind, Filename: "tw.csv", Payload: raw, UploadedAt: time.Now().UTC()})
		if e != nil {
			t.Fatal(e)
		}
		if e = w.Process(context.Background(), key); e != nil {
			t.Fatal(e)
		}
	}
	var count, version, queued int
	e = d.Pool.QueryRow(context.Background(), `SELECT count(*),(SELECT sum(version) FROM wc.feed_pending),(SELECT count(*) FROM marketlens_import.hourly_armory_queue WHERE region='tw') FROM marketlens_import.external_tw_characters WHERE identity_id IS NOT NULL`).Scan(&count, &version, &queued)
	if e != nil || count != 1 || version != 1 || queued != 1 {
		t.Fatal(count, version, queued, e)
	}
}
