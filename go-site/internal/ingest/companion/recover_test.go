package companion

import (
	"context"
	"testing"

	"wowcensus.io/go-site/internal/ingest"
	"wowcensus.io/go-site/internal/ingest/staging"
	"wowcensus.io/go-site/internal/testkit"
)

const blankSave = `WoWCensusDB = {
 leveling = { ["Player-11-0001"] = { guid="Player-11-0001", identity={ faction="Horde" } } },
 realms = {
 ["us:forever:-Horde"] = {
 identity = { region="us",game="forever",realmName="",faction="Horde" },
 population = { characters = {
  ["a"]={name="Aa",firstSeen=1794000000,lastSeen=1794000100,seenCount=1,days={ ["20764"]={1,1794000000,1794000100} }},
  ["b"]={name="Bb",firstSeen=1794000000,lastSeen=1794000100,seenCount=1,days={ ["20764"]={1,1794000000,1794000100} }}
 }, samples={ {t=1794000100,faction="Horde",observed=2,total=2} } }
 },
 ["eu:forever:-Alliance"] = {
 identity = { region="eu",game="forever",realmName="",faction="Alliance" },
 population = { characters = {
  ["c"]={name="Cc",firstSeen=1794000000,lastSeen=1794000100,seenCount=1,days={ ["20764"]={1,1794000000,1794000100} }},
  ["d"]={name="Dd",firstSeen=1794000000,lastSeen=1794000100,seenCount=1,days={ ["20764"]={1,1794000000,1794000100} }},
  ["e"]={name="Ee",firstSeen=1794000000,lastSeen=1794000100,seenCount=1,days={ ["20764"]={1,1794000000,1794000100} }},
  ["x"]={name="Xx",firstSeen=1794090000,lastSeen=1794090100,seenCount=1,days={ ["20765"]={1,1794090000,1794090100} }}
 } }
 } } }`

// The Horde bucket goes to the realm of the save's own character; the
// Alliance one is placed per session from characters the census already
// knows, and the session nobody can place is left out.
func TestBlankForeverRealmRecovery(t *testing.T) {
	d := testkit.New(t)
	d.Exec(t, `INSERT INTO marketlens_import.census_collection_realms (game,source_game,region,realm_id,realm_name,faction) VALUES
		('realm:us:forever:CAMWOW US1 Realm 3 PvE-Horde','forever','us',11,'CAMWOW US1 Realm 3 PvE','Horde'),
		('realm:eu:forever:CAMWOW EU5 Realm 4 PvP-Alliance','forever','eu',54,'CAMWOW EU5 Realm 4 PvP','Alliance');
	  INSERT INTO marketlens_import.datasets (game,source_game) VALUES ('realm:eu:forever:CAMWOW EU5 Realm 4 PvP-Alliance','forever') ON CONFLICT DO NOTHING;
	  INSERT INTO marketlens_import.characters (game,source_game,character_key,full_name,name,realm,first_seen,last_seen)
	  SELECT 'realm:eu:forever:CAMWOW EU5 Realm 4 PvP-Alliance','forever','old'||n, n, n,'CAMWOW EU5 Realm 4 PvP',1793000000,1793000000
	    FROM unnest(ARRAY['Cc','Dd','Ee']) n`)
	s, err := staging.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	w := &ingest.Worker{Pool: d.Pool, Spool: s, Plans: map[string]ingest.PreparePlan{Kind: Prepared(d.Pool)}}
	in := staging.Submission{Source: "companion", ID: "blank", Edition: "forever", Kind: Kind, Payload: []byte(blankSave)}
	if _, err = s.Put(in); err != nil {
		t.Fatal(err)
	}
	if err = w.Process(context.Background(), in.Key()); err != nil {
		t.Fatal(err)
	}
	rows, err := d.Pool.Query(context.Background(), `SELECT game, count(*) FROM marketlens_import.characters
		WHERE character_key IN ('a','b','c','d','e','x') OR character_key LIKE '%:a' OR character_key LIKE '%:x'
		GROUP BY 1 ORDER BY 1`)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]int{}
	for rows.Next() {
		var g string
		var n int
		if err := rows.Scan(&g, &n); err != nil {
			t.Fatal(err)
		}
		got[g] = n
	}
	rows.Close()
	t.Log(got)
	if got["realm:us:forever:CAMWOW US1 Realm 3 PvE-Horde"] != 2 {
		t.Fatalf("own-character placement: %v", got)
	}
	if got["realm:eu:forever:CAMWOW EU5 Realm 4 PvP-Alliance"] != 3 {
		t.Fatalf("session placement: %v", got)
	}
	if len(got) != 2 {
		t.Fatalf("unplaced session imported: %v", got)
	}
}
