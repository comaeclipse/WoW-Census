package routing

import (
	"context"
	"github.com/jackc/pgx/v5"
	"testing"
	"wowcensus.io/go-site/internal/ingest/staging"
	"wowcensus.io/go-site/internal/testkit"
)

func TestDesktopMarketLensAndInspectSession(t *testing.T) {
	d := testkit.New(t)
	ctx := context.Background()
	raw := []byte(`MarketLensDB={realms={["eu:retail:Test Realm-Alliance"]={identity={region="eu",game="retail",regionID=3,realmName="Test Realm",faction="Alliance"},population={samples={{t=1794000000,observed=0,total=0}}}}}} NameplateInspectDB={["Player-1-ABC"]={name="Hero",realm="Test Realm",observerRegion="eu",flavor="retail",class="DRUID",race="Human",level=20,time=1794000000,schemaVersion=2,spec=103,list={{node=1,spell=2,name="Talent",rank=1,max=5}}}}`)
	plan, e := Prepare(ctx, staging.Submission{Source: "upload", ID: "manual", Edition: "unclassified", Kind: Kind, Payload: raw})
	if e != nil {
		t.Fatal(e)
	}
	for _, a := range plan {
		if e = pgx.BeginFunc(ctx, d.Pool, func(tx pgx.Tx) error { _, e := a(ctx, tx); return e }); e != nil {
			t.Fatal(e)
		}
	}
	var samples, inspects int
	if e = d.Pool.QueryRow(ctx, `SELECT (SELECT count(*) FROM marketlens_import.pop_samples),(SELECT count(*) FROM marketlens_import.character_inspects WHERE identity_id IS NOT NULL)`).Scan(&samples, &inspects); e != nil || samples != 1 || inspects != 1 {
		t.Fatal(samples, inspects, e)
	}
}
