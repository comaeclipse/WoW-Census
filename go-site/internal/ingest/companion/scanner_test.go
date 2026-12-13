package companion

import (
	"context"
	"github.com/jackc/pgx/v5"
	"reflect"
	"strings"
	"testing"
	"wowcensus.io/go-site/internal/ingest/staging"
	"wowcensus.io/go-site/internal/testkit"
)

func TestScannerStateIsNotEvidence(t *testing.T) {
	want, err := Decode([]byte(sample), "retail")
	if err != nil {
		t.Fatal(err)
	}
	with := func(extra string) string {
		return strings.Replace(sample, "population = {", "population = { "+extra+",", 1)
	}
	for _, extra := range []string{
		`whoEvents={{t=123,event="attempt"}},censusLearned={n={t=4}},censusSeen={n={t=5}},censusLast={t=1},censusRunTotals={complete=1}`,
		`census={profile="retail",sweepID=12,queue={{level=70}},inflight={filter="1-80"}}`,
		`whoDiagnostic={filter="1-80",region="us",observed=42,status="response"}`,
	} {
		got, err := Decode([]byte(with(extra)), "retail")
		if err != nil || !reflect.DeepEqual(want, got) {
			t.Fatalf("scanner metadata changed source facts: %v", err)
		}
	}
	if _, err = Decode([]byte(with("unhandled={value=1}")), "retail"); err == nil {
		t.Fatal("unknown population accepted")
	}
}

func TestChannelSourceDoesNotBecomeASighting(t *testing.T) {
	payload := strings.Replace(sample, "population = { characters = {", `population = {
 channelRoster={samples={{t=1794100000,unique=2}},characters={
 ["listed"]={lastSeen=1794100000},["eu:retail:testrealm:éowyn"]={lastSeen=1794100000}}},
 characters = { ["listed"]={name="Listed",realm="TestRealm",firstSeen=1794100000,lastSeen=1794100000,seenCount=0,days={}},`, 1)
	payload = strings.Replace(payload, "lastSeen=1794000100", "lastSeen=1794100000", 1)
	in := staging.Submission{Source: "companion", ID: "channels", Edition: "retail", Kind: Kind, Payload: []byte(payload)}
	ctx := context.Background()
	db := testkit.New(t)
	plan, err := Prepared(db.Pool)(ctx, in)
	if err != nil {
		t.Fatal(err)
	}
	for _, run := range plan {
		if err := pgx.BeginFunc(ctx, db.Pool, func(tx pgx.Tx) error { _, err := run(ctx, tx); return err }); err != nil {
			t.Fatal(err)
		}
	}
	var ok bool
	err = db.Pool.QueryRow(ctx, `SELECT (SELECT count(*)=1 AND max(last_seen)=1794000100 FROM marketlens_import.characters)
 AND (SELECT count(*)=1 FROM marketlens_import.ingest_character_identity)
 AND (SELECT content=$1 FROM marketlens_import.local_source_files WHERE sha256=$2)`, in.Payload, staging.Hash(in.Payload)).Scan(&ok)
	if err != nil || !ok {
		t.Fatal(ok, err)
	}
}
