package companion

import (
	"context"
	"github.com/jackc/pgx/v5"
	"strconv"
	"strings"
	"testing"

	"wowcensus.io/go-site/internal/ingest"
	"wowcensus.io/go-site/internal/ingest/staging"
	"wowcensus.io/go-site/internal/testkit"
	"wowcensus.io/go-site/internal/worker/identity"
)

const sample = `WoWCensusDB = { realms = {
 ["eu:retail:Test Realm-Alliance"] = {
 identity = { region="eu",regionID=3,game="retail",realmID=7,realmName="Test Realm",realmNormalized="TestRealm",faction="Alliance" },
 population = { characters = {
 ["eu:retail:testrealm:éowyn"] = {fullName="Éowyn-TestRealm",name="Éowyn",realm="TestRealm",guild="Guild One",level=70,race="Human",class="Warrior",classFile="WARRIOR",zone="Stormwind",firstSeen=1794000000,lastSeen=1794000100,seenCount=2,days={ ["20764"]={2,1794000000,1794000100} }}
 }, samples={ {t=1794000100,faction="Alliance",observed=1,total=1,classes={WARRIOR=1},races={Human=1}} },
 sweeps={ ["one"]={startedAt=1794000000,completedAt=1794000100,status="complete",faction="Alliance",queries={{t=1794000100,filter="1-80",observed=1,total=1}},observations={["eu:retail:testrealm:éowyn"]={1,1794000100,"Stormwind",70,"WARRIOR","Human"}}}} }
 } } }`

func TestNativeCensusImportAndDuplicateReceipts(t *testing.T) {
	d := testkit.New(t)
	d.Exec(t, `INSERT INTO wc.feed_consumer(name,owner,kinds) VALUES('ingest-test','claude','{character,guild}');
	 DELETE FROM wc.feed_consumer WHERE name <> 'ingest-test'`)
	s, err := staging.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	w := &ingest.Worker{Pool: d.Pool, Spool: s, Plans: map[string]ingest.PreparePlan{Kind: Prepare}}
	in := staging.Submission{Source: "companion", ID: "one", Edition: "retail", Kind: Kind, Payload: []byte(sample)}
	for _, id := range []string{"one", "duplicate"} {
		in.ID = id
		if _, err = s.Put(in); err != nil {
			t.Fatal(err)
		}
		if err = w.Process(context.Background(), in.Key()); err != nil {
			t.Fatal(err)
		}
	}
	for _, table := range []string{"characters", "character_observations", "population_sweeps", "population_sweep_queries", "character_location_observations", "census_collection_realms", "pop_samples", "local_source_files", "ingest_character_identity"} {
		var n int
		if err = d.Pool.QueryRow(context.Background(), "SELECT count(*) FROM marketlens_import."+table).Scan(&n); err != nil {
			t.Fatal(err)
		}
		if n != 1 {
			t.Fatalf("%s rows=%d", table, n)
		}
	}
	var version int64
	if err = d.Pool.QueryRow(context.Background(), `SELECT version FROM wc.feed_pending WHERE kind='character'`).Scan(&version); err != nil {
		t.Fatal(err)
	}
	// The first file can emit from several changed source tables, but the same
	// facts under another receipt must leave the version unchanged.
	if version != 1 {
		t.Fatalf("duplicate facts emitted version %d", version)
	}
	var characterID, guildID int64
	if err = d.Pool.QueryRow(context.Background(), `SELECT identity_id,guild_identity_id FROM marketlens_import.ingest_character_identity`).Scan(&characterID, &guildID); err != nil {
		t.Fatal(err)
	}
	if characterID <= 0 || guildID <= 0 {
		t.Fatal("shared identities were not resolved")
	}
}

func TestIdentityReassignmentEmitsPreviousAndCurrentIDs(t *testing.T) {
	d := testkit.New(t)
	d.Exec(t, `INSERT INTO wc.feed_consumer(name,owner,kinds) VALUES('remap-test','claude','{character,guild}');
	 DELETE FROM wc.feed_consumer WHERE name <> 'remap-test'`)
	spool, err := staging.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	w := &ingest.Worker{Pool: d.Pool, Spool: spool, Plans: map[string]ingest.PreparePlan{Kind: Prepare}}
	in := staging.Submission{Source: "companion", ID: "before-remap", Edition: "retail", Kind: Kind, Payload: []byte(sample)}
	if _, err = spool.Put(in); err != nil {
		t.Fatal(err)
	}
	if err = w.Process(context.Background(), in.Key()); err != nil {
		t.Fatal(err)
	}
	var ids []int64
	for _, armoryID := range []int64{101, 202} {
		err = pgx.BeginFunc(context.Background(), d.Pool, func(tx pgx.Tx) error {
			resolved, err := identity.ResolveCharacters(context.Background(), tx, []identity.Character{{Edition: "retail", Region: "eu", Realm: "TestRealm", Name: "Éowyn", ArmoryID: armoryID}})
			if err == nil {
				ids = append(ids, resolved[0])
			}
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	if ids[0] == ids[1] {
		t.Fatal("fixture did not reassign the name")
	}
	d.Exec(t, `DELETE FROM wc.feed_pending`) // Simulate consumers draining the rename event.
	in.ID = "after-remap"
	if _, err = spool.Put(in); err != nil {
		t.Fatal(err)
	}
	if err = w.Process(context.Background(), in.Key()); err != nil {
		t.Fatal(err)
	}
	var count int
	if err = d.Pool.QueryRow(context.Background(), `SELECT count(*) FROM wc.feed_pending WHERE kind='character' AND key=ANY(ARRAY[$1::text,$2::text])`, strconv.FormatInt(ids[0], 10), strconv.FormatInt(ids[1], 10)).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 2 {
		t.Fatalf("old/current identity notifications=%d", count)
	}
}

func TestGuildSuffixStorageKeepsIdentityInputsRaw(t *testing.T) {
	d := testkit.New(t)
	body := strings.ReplaceAll(sample, `guild="Guild One"`, `guild="Guild-TestRealm"`)
	spool, err := staging.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	in := staging.Submission{Source: "companion", ID: "guild-suffix", Edition: "retail", Kind: Kind, Payload: []byte(body)}
	if _, err = spool.Put(in); err != nil {
		t.Fatal(err)
	}
	w := &ingest.Worker{Pool: d.Pool, Spool: spool, Plans: map[string]ingest.PreparePlan{Kind: Prepare}}
	if err = w.Process(context.Background(), in.Key()); err != nil {
		t.Fatal(err)
	}
	var guild, identityName string
	if err = d.Pool.QueryRow(context.Background(), `SELECT guild FROM marketlens_import.characters`).Scan(&guild); err != nil {
		t.Fatal(err)
	}
	if err = d.Pool.QueryRow(context.Background(), `SELECT name_key FROM wc.guild_name`).Scan(&identityName); err != nil {
		t.Fatal(err)
	}
	if guild != "Guild-Test Realm" || identityName != "guild-testrealm" {
		t.Fatal(guild, identityName)
	}
}

func TestForeverBetaRoutingMatchesLegacySessionTimes(t *testing.T) {
	post := strings.ReplaceAll(sample, "retail", "classic-beta")
	b, err := Decode([]byte(post), "forever")
	if err != nil || b[0].Source != "forever" {
		t.Fatal(b, err)
	}
	pre := strings.ReplaceAll(strings.ReplaceAll(post, "1794000000", "1793000000"), "1794000100", "1793000100")
	b, err = Decode([]byte(pre), "forever")
	if err != nil || b[0].Source != "classic-beta" {
		t.Fatal(b, err)
	}
	mixed := strings.Replace(post, "startedAt=1794000000", "startedAt=1793000000", 1)
	if _, err = Decode([]byte(mixed), "forever"); err == nil {
		t.Fatal("accepted mixed beta/live session times")
	}
	// Cumulative character firstSeen predates the session and is deliberately
	// not a routing timestamp, matching population_times in the Python importer.
	oldCharacter := strings.Replace(post, "firstSeen=1794000000", "firstSeen=1793000000", 1)
	b, err = Decode([]byte(oldCharacter), "forever")
	if err != nil || b[0].Source != "forever" {
		t.Fatal(b, err)
	}
}

func TestRejectsUnknownIdentityAndUnimplementedFacts(t *testing.T) {
	for _, body := range []string{
		`WoWCensusDB={realms={["eu:retail:Other-Alliance"]={identity={region="eu",game="retail",realmName="Test Realm",faction="Alliance"}}}}`,
		`WoWCensusDB={realms={},auctionLog={unhandled={}}}`,
		`WoWCensusDB=(function() return {} end)()`,
	} {
		if _, err := Decode([]byte(body), "retail"); err == nil {
			t.Fatal("accepted invalid save")
		}
	}
}
