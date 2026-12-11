package foreverpulse

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"wowcensus.io/go-site/internal/ingest"
	"wowcensus.io/go-site/internal/ingest/staging"
	"wowcensus.io/go-site/internal/testkit"
)

func TestVerifiedGuardAndWhoConflict(t *testing.T) {
	d := testkit.New(t)
	d.Exec(t, `DELETE FROM wc.feed_consumer;INSERT INTO wc.feed_consumer(name,owner,kinds) VALUES('pulse-test','claude','{character}')`)
	spool, err := staging.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	w := ingest.Worker{Pool: d.Pool, Spool: spool, Plans: map[string]ingest.PreparePlan{VerifiedKind: PrepareVerified, WhoKind: PrepareWho}}
	apply := func(id, kind string, payload []byte, replace bool) error {
		in := staging.Submission{Source: "fixture", ID: id, Edition: "forever", Kind: kind, Payload: payload, ReplaceReusedNames: replace}
		key, err := spool.Put(in)
		if err != nil {
			return err
		}
		return w.Process(context.Background(), key)
	}
	body := []byte(`{"name":"Test Hero","region":"US","ruleset":"PvP","faction":"Alliance","race":"Human","class":"Warrior","level":30,"guild":null,"guild_id":null,"blizzard_character_id":1,"last_login_utc":1794000000,"realm_id_observed":6798,"forever_pulse_id":"11111111-1111-1111-1111-111111111111","verified_at_utc":1794000001}`)
	for _, id := range []string{"first", "repeat"} {
		if err = apply(id, VerifiedKind, body, false); err != nil {
			t.Fatal(err)
		}
	}
	newer := []byte(strings.Replace(strings.Replace(string(body), `"blizzard_character_id":1`, `"blizzard_character_id":2`, 1), `"verified_at_utc":1794000001`, `"verified_at_utc":1794000002`, 1))
	if err = apply("reuse-held", VerifiedKind, newer, false); err == nil {
		t.Fatal("accepted implicit name reuse")
	}
	if err = apply("reuse-explicit", VerifiedKind, newer, true); err != nil {
		t.Fatal(err)
	}
	raw := []byte("reviewed-original")
	summary := fmt.Sprintf(`{"source_sha256":"%s","scope":{"realm_id":6798,"realm_name":"CAMWOW US1 Realm 2 PvP","faction":"Alliance","region":"1","environment":"live"},"who_rows":1,"who_batches":1}`, staging.Hash(raw))
	csv := "scope_id,batch_id,name,class,race,level,guild,player_zone,batch_start_utc,batch_end_utc,batch_close_reason\n6798-PVP-Alliance,11111111-1111-1111-1111-111111111111,Other Hero,Warrior,Human,30,,Zone,2026-12-10T12:00:00Z,2026-12-10T12:01:00Z,complete\n"
	capture := WhoCapture{Raw: raw, Summary: json.RawMessage(summary), CSV: csv}
	payload, _ := json.Marshal(capture)
	for _, id := range []string{"who-first", "who-repeat"} {
		if err = apply(id, WhoKind, payload, false); err != nil {
			t.Fatal(err)
		}
	}
	capture.CSV = strings.Replace(csv, ",Warrior,", ",Mage,", 1)
	bad, _ := json.Marshal(capture)
	if err = apply("who-conflict", WhoKind, bad, false); err == nil {
		t.Fatal("accepted conflicting existing sighting")
	}
	var rows, version int64
	if err = d.Pool.QueryRow(context.Background(), `SELECT (SELECT count(*) FROM marketlens_import.external_who_sightings),(SELECT sum(version) FROM wc.feed_pending)`).Scan(&rows, &version); err != nil || rows != 1 || version != 3 {
		t.Fatal(rows, version, err)
	}
}
