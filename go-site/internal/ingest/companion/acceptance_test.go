package companion

import (
	"context"
	"errors"
	"fmt"
	"os"
	"runtime"
	"strings"
	"testing"
	"time"
	"wowcensus.io/go-site/internal/ingest"
	"wowcensus.io/go-site/internal/ingest/staging"
	"wowcensus.io/go-site/internal/testkit"
)

// Explicitly selected representative source import; never burdens normal CI.
// This tests source batching and receipt replay, not production throughput or
// the still-unreplaced rolling-window and page-serving consumers.
func TestAcceptance200000Sightings(t *testing.T) {
	if os.Getenv("WC_ACCEPTANCE_LARGE") != "1" {
		t.Skip("set WC_ACCEPTANCE_LARGE=1")
	}
	d := testkit.New(t)
	d.Exec(t, `DELETE FROM wc.feed_consumer WHERE name<>'census';
 CREATE TABLE fixture_chunk_writes(tx bigint PRIMARY KEY,n bigint NOT NULL);
 CREATE FUNCTION public.fixture_chunk_writes() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN
 INSERT INTO public.fixture_chunk_writes SELECT txid_current(),count(*) FROM new_rows
 ON CONFLICT(tx) DO UPDATE SET n=fixture_chunk_writes.n+excluded.n;
 RETURN NULL; END $$;
 CREATE TRIGGER fixture_chunk_writes AFTER INSERT ON marketlens_import.character_observations REFERENCING NEW TABLE AS new_rows FOR EACH STATEMENT EXECUTE FUNCTION public.fixture_chunk_writes();`)
	var body strings.Builder
	body.WriteString(`WoWCensusDB={realms={["us:forever:CAMWOW US1 Realm 3 PvE-Horde"]={identity={region="us",game="forever",realmName="CAMWOW US1 Realm 3 PvE",faction="Horde"},population={characters={`)
	const first int64 = 1788364800
	for i := 0; i < 2000; i++ {
		fmt.Fprintf(&body, `["c%d"]={name="Char%d",class="Warrior",classFile="WARRIOR",race="Orc",level=60,firstSeen=%d,lastSeen=%d,seenCount=100,days={`, i, i, first, first+99*86400)
		for day := int64(0); day < 100; day++ {
			stamp := first + day*86400
			fmt.Fprintf(&body, `["%d"]={1,%d,%d},`, stamp/86400, stamp, stamp)
		}
		body.WriteString(`}},`)
	}
	body.WriteString(`}}}}}`)
	spool, err := staging.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	in := staging.Submission{Source: "acceptance", ID: "200000-sightings", Edition: "forever", Kind: Kind, Payload: []byte(body.String())}
	if _, err = spool.Put(in); err != nil {
		t.Fatal(err)
	}
	worker := &ingest.Worker{Pool: d.Pool, Spool: spool, Plans: map[string]ingest.PreparePlan{Kind: Prepared(d.Pool)}}
	ctx := context.Background()
	var wal0, wal1, wal2 string
	if err = d.Pool.QueryRow(ctx, `SELECT pg_current_wal_lsn()::text`).Scan(&wal0); err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	slices := 0
	for {
		slice, cancel := context.WithTimeout(ctx, 45*time.Second)
		err = worker.Process(slice, in.Key())
		cancel()
		slices++
		if errors.Is(err, ingest.ErrYield) {
			continue
		}
		if err != nil {
			t.Fatal(err)
		}
		break
	}
	elapsed := time.Since(start)
	if err = d.Pool.QueryRow(ctx, `SELECT pg_current_wal_lsn()::text`).Scan(&wal1); err != nil {
		t.Fatal(err)
	}
	var rows, identities, maxBatch, chunks int64
	if err = d.Pool.QueryRow(ctx, `SELECT count(*) FROM marketlens_import.character_observations`).Scan(&rows); err != nil || rows != 200000 {
		t.Fatal(rows, err)
	}
	if err = d.Pool.QueryRow(ctx, `SELECT count(*) FROM marketlens_import.characters`).Scan(&identities); err != nil || identities != 2000 {
		t.Fatal(identities, err)
	}
	if err = d.Pool.QueryRow(ctx, `SELECT max(n),count(*) FROM fixture_chunk_writes`).Scan(&maxBatch, &chunks); err != nil || maxBatch > 100 {
		t.Fatal("unbounded chunk", maxBatch, err)
	}
	in.ID = "duplicate-200000"
	if _, err = spool.Put(in); err != nil {
		t.Fatal(err)
	}
	duplicateStart := time.Now()
	if err = worker.Process(ctx, in.Key()); err != nil {
		t.Fatal(err)
	}
	duplicateElapsed := time.Since(duplicateStart)
	if err = d.Pool.QueryRow(ctx, `SELECT pg_current_wal_lsn()::text`).Scan(&wal2); err != nil {
		t.Fatal(err)
	}
	var imported, duplicateWAL, writes int64
	if err = d.Pool.QueryRow(ctx, `SELECT pg_wal_lsn_diff($2::pg_lsn,$1::pg_lsn)::bigint,pg_wal_lsn_diff($3::pg_lsn,$2::pg_lsn)::bigint`, wal0, wal1, wal2).Scan(&imported, &duplicateWAL); err != nil {
		t.Fatal(err)
	}
	if err = d.Pool.QueryRow(ctx, `SELECT sum(n) FROM fixture_chunk_writes`).Scan(&writes); err != nil || writes != 200000 {
		t.Fatal("duplicate source writes", writes, err)
	}
	var memory runtime.MemStats
	runtime.ReadMemStats(&memory)
	t.Logf("source_sightings=%d characters=%d source_transactions=%d max_sightings_per_transaction=%d job_slices=%d import_seconds=%.3f duplicate_seconds=%.3f wal_bytes=%d duplicate_wal_bytes=%d heap_alloc_bytes=%d", rows, identities, chunks, maxBatch, slices, elapsed.Seconds(), duplicateElapsed.Seconds(), imported, duplicateWAL, memory.HeapAlloc)
}
