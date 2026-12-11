package ledger

import (
	"bytes"
	"compress/flate"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"testing"
	"wowcensus.io/go-site/internal/ingest"
	"wowcensus.io/go-site/internal/ingest/staging"
	"wowcensus.io/go-site/internal/testkit"
)

func encoded(b []byte) string {
	var z bytes.Buffer
	w, _ := flate.NewWriter(&z, flate.DefaultCompression)
	_, _ = w.Write(b)
	_ = w.Close()
	var cache uint32
	var bits uint
	var out bytes.Buffer
	for _, v := range z.Bytes() {
		cache |= uint32(v) << bits
		bits += 8
		for bits >= 6 {
			out.WriteByte(alphabet[cache&63])
			cache >>= 6
			bits -= 6
		}
	}
	if bits > 0 {
		out.WriteByte(alphabet[cache&63])
	}
	return out.String()
}
func TestLibSerializePrintAndCycles(t *testing.T) {
	v, err := decodeBlob(encoded([]byte{1, 22, 18, 'a', 3}))
	if err != nil || obj(v)["a"] != int64(1) {
		t.Fatal(v, err)
	}
	if _, err = decodeBlob(encoded([]byte{1, 22, 18, 'a', 232, 1})); err == nil {
		t.Fatal("accepted cyclic archive")
	}
}
func TestLedgerNativeAndTSMDedup(t *testing.T) {
	d := testkit.New(t)
	d.Exec(t, `DELETE FROM wc.feed_consumer;INSERT INTO wc.feed_consumer(name,owner,kinds) VALUES('ledger-test','grok','{auction_item}')`)
	spool, err := staging.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	w := ingest.Worker{Pool: d.Pool, Spool: spool, Plans: map[string]ingest.PreparePlan{Kind: Prepare}}
	body := []byte(`WoWCensusDB={market={region="us",tsm={{kind="sale",realm="Test Realm - Alliance",t=1794000000,itemID=123,qty=2,price=50,char="Test"}}},auctionLog={one={char="Test",realm="Test Realm",faction="Alliance",identity={region="us"},rows={{kind="sold",t=1794000001,itemID=124,name="Item",buyout=120,count=2,base={private="no"}}}}}}`)
	for _, id := range []string{"first", "retry"} {
		in := staging.Submission{Source: "fixture", ID: id, Edition: "retail", Kind: Kind, Payload: body}
		key, err := spool.Put(in)
		if err != nil {
			t.Fatal(err)
		}
		if err = w.Process(context.Background(), key); err != nil {
			t.Fatal(err)
		}
	}
	var rows, version int64
	if err = d.Pool.QueryRow(context.Background(), `SELECT (SELECT count(*) FROM marketlens_import.addon_ledger_events),(SELECT sum(version) FROM wc.feed_pending)`).Scan(&rows, &version); err != nil || rows != 2 || version != 2 {
		t.Fatal(rows, version, err)
	}
	var row []byte
	var money int64
	if err = d.Pool.QueryRow(context.Background(), `SELECT row,money FROM marketlens_import.addon_ledger_events WHERE section='TSM:sale'`).Scan(&row, &money); err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	_ = json.Unmarshal(row, &m)
	if m["realm"] != "Test Realm" || m["faction"] != "Alliance" || money != 100 {
		t.Fatal(string(row), money)
	}
}

func TestLegacyEventKeys(t *testing.T) {
	in := staging.Submission{Edition: "retail", Region: "us", Payload: []byte(`TSMAccounting={{kind="sale",realm="Test Realm - Alliance",t=1794000000,itemID=123,qty=2,price=50,char="Test"}}`)}
	_, _, events, err := decode(in)
	if err != nil {
		t.Fatal(err)
	}
	row := events[0].row
	c, err := canonical(row, 0)
	if err != nil {
		t.Fatal(err)
	}
	// Python tools/import-journalator-pg.py event_key() on the same normalized row.
	body := jsonString(c)
	ident := "retail|us|Test Realm|Test|TSM:sale|1794000000|1|" + body
	hash := sha256.Sum256([]byte(ident))
	if hex.EncodeToString(hash[:]) != "03d83b1b95e52e19e4b8f482a8dd0c10bc0eabc42b3ba0af1f39ef46bc0b3d5a" {
		t.Fatal(body, hex.EncodeToString(hash[:]))
	}
}
