package companion

import (
	"context"
	"errors"
	"fmt"
	"github.com/jackc/pgx/v5"
	"strings"
	"testing"
	"wowcensus.io/go-site/internal/ingest"
	"wowcensus.io/go-site/internal/ingest/staging"
	"wowcensus.io/go-site/internal/testkit"
)

func TestRecoveredPlanIsBoundedAndStableAcrossCrash(t *testing.T) {
	d := testkit.New(t)
	d.Exec(t, `INSERT INTO marketlens_import.census_collection_realms(game,source_game,region,realm_id,realm_name,faction) VALUES ('realm:us:forever:CAMWOW US1 Realm 3 PvE-Horde','forever','us',11,'CAMWOW US1 Realm 3 PvE','Horde');
 CREATE TABLE fixture_writes(tx bigint, n int);
 CREATE FUNCTION public.fixture_writes() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN INSERT INTO public.fixture_writes SELECT txid_current(),count(*) FROM new_rows; RETURN NULL; END $$;
 CREATE TRIGGER fixture_writes AFTER INSERT ON marketlens_import.characters REFERENCING NEW TABLE AS new_rows FOR EACH STATEMENT EXECUTE FUNCTION public.fixture_writes();`)
	var body strings.Builder
	body.WriteString(`WoWCensusDB={leveling={a={guid="Player-11-0001",identity={faction="Horde"}}},realms={["us:forever:-Horde"]={identity={region="us",game="forever",realmName="",faction="Horde"},population={characters={`)
	for i := 0; i < 260; i++ {
		fmt.Fprintf(&body, `["c%d"]={name="Char%d",firstSeen=1794000000,lastSeen=1794000100,seenCount=1},`, i, i)
	}
	body.WriteString(`}}}}}`)
	spool, err := staging.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	in := staging.Submission{Source: "fixture", ID: "recovered-crash", Edition: "forever", Kind: Kind, Payload: []byte(body.String())}
	if _, err = spool.Put(in); err != nil {
		t.Fatal(err)
	}
	fail := true
	prepare := Prepared(d.Pool)
	worker := &ingest.Worker{Pool: d.Pool, Spool: spool, Plans: map[string]ingest.PreparePlan{Kind: func(ctx context.Context, in staging.Submission) ([]ingest.Apply, error) {
		plan, err := prepare(ctx, in)
		if err != nil {
			return nil, err
		}
		if len(plan) < 3 {
			t.Fatal("recovered source was not chunked")
		}
		original := plan[2]
		plan[2] = func(ctx context.Context, tx pgx.Tx) (int64, error) {
			if fail {
				return 0, errors.New("simulated crash")
			}
			return original(ctx, tx)
		}
		return plan, nil
	}}}
	if err = worker.Process(context.Background(), in.Key()); err == nil {
		t.Fatal("expected simulated crash")
	}
	var receipts int
	if err = d.Pool.QueryRow(context.Background(), `SELECT count(*) FROM marketlens_import.ingest_receipts`).Scan(&receipts); err != nil || receipts != 0 {
		t.Fatal("premature receipt", receipts, err)
	}
	d.Exec(t, `UPDATE marketlens_import.census_collection_realms SET realm_name='CAMWOW US1 Realm 99 PvE'; UPDATE marketlens_import.ingest_retry SET not_before=now()-interval '1 second'`)
	fail = false
	if err = worker.Process(context.Background(), in.Key()); err != nil {
		t.Fatal(err)
	}
	var n, maxBatch int
	if err = d.Pool.QueryRow(context.Background(), `SELECT count(*) FROM marketlens_import.characters WHERE game='realm:us:forever:CAMWOW US1 Realm 3 PvE-Horde'`).Scan(&n); err != nil || n != 260 {
		t.Fatal("realm snapshot moved after crash", n, err)
	}
	if err = d.Pool.QueryRow(context.Background(), `SELECT max(n) FROM (SELECT sum(n) n FROM fixture_writes GROUP BY tx) q`).Scan(&maxBatch); err != nil || maxBatch > 100 {
		t.Fatal("unbounded transaction", maxBatch, err)
	}
	// Re-publishing a completed receipt does not prepare or write source rows.
	if _, err = spool.Put(in); err != nil {
		t.Fatal(err)
	}
	if err = worker.Process(context.Background(), in.Key()); err != nil {
		t.Fatal(err)
	}
	// A different transport receipt for the same source hash is also a no-op,
	// even though the realm catalog changed since the original import.
	in.ID = "duplicate-source-under-new-receipt"
	worker.Plans[Kind] = prepare
	if _, err = spool.Put(in); err != nil {
		t.Fatal(err)
	}
	if err = worker.Process(context.Background(), in.Key()); err != nil {
		t.Fatal(err)
	}
	var writes int
	if err = d.Pool.QueryRow(context.Background(), `SELECT sum(n) FROM fixture_writes`).Scan(&writes); err != nil || writes != 260 {
		t.Fatal("duplicate writes", writes, err)
	}
}
