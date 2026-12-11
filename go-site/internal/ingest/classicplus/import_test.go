package classicplus

import (
	"context"
	"strings"
	"testing"
	"wowcensus.io/go-site/internal/ingest"
	"wowcensus.io/go-site/internal/ingest/staging"
	"wowcensus.io/go-site/internal/testkit"
)

func TestAliasFoldAndIdempotentSource(t *testing.T) {
	raw := []byte(`ClassicPlus_Database={Info={LogVer="2.13.0",DataFormat="0.8",SavedAt=1797020000,LoginServer="US",ClientLocale="enUS"},Packed={format=1,realms={["1_Realm"]={Alliance={Human={Warrior={"Test Hero,n20,sGuild,s2026-12-09,n4,n2,sHero;"}}}},["1_"]={Alliance={Human={Warrior={"Test Hero,n21,sGuild,s2026-12-10,n4,n3,sHero;"}}}}}},Realms={["1_Realm"]={id=1,name="Realm",region="1/us",ruleset="PvP"},["1_"]={id=1,region="1/us"}}}`)
	_, b, err := Decode(raw)
	if err != nil || len(b) != 1 || len(b[0].Rows) != 1 || b[0].Rows[0].Level != 21 {
		t.Fatal(b, err)
	}
	if _, _, err = Decode([]byte(strings.Replace(string(raw), "1/us", "1/eu", 1))); err == nil {
		t.Fatal("accepted conflicting alias provenance")
	}
	d := testkit.New(t)
	d.Exec(t, `DELETE FROM wc.feed_consumer;INSERT INTO wc.feed_consumer(name,owner,kinds) VALUES('cp-test','claude','{character}')`)
	spool, err := staging.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	w := ingest.Worker{Pool: d.Pool, Spool: spool, Plans: map[string]ingest.PreparePlan{Kind: Prepare}}
	for _, id := range []string{"first", "retry"} {
		in := staging.Submission{Source: "fixture", ID: id, Edition: "forever", Kind: Kind, Filename: "ClassicPlus.lua", Payload: raw}
		key, err := spool.Put(in)
		if err != nil {
			t.Fatal(err)
		}
		if err = w.Process(context.Background(), key); err != nil {
			t.Fatal(err)
		}
	}
	var count, version int64
	if err = d.Pool.QueryRow(context.Background(), `SELECT count(*),(SELECT sum(version) FROM wc.feed_pending) FROM marketlens_import.external_classicplus_characters WHERE identity_id IS NOT NULL`).Scan(&count, &version); err != nil || count != 1 || version != 1 {
		t.Fatal(count, version, err)
	}
}
