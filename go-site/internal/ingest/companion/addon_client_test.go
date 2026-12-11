package companion

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"wowcensus.io/go-site/internal/ingest/bundle"
	"wowcensus.io/go-site/internal/ingest/staging"
)

func TestAddonTransportKeepsManifestProvenanceAndCarrierEdition(t *testing.T) {
	for _, c := range []struct{ addon, name, kind string }{{"auctionator", "Auctionator.lua", "auctionator_prices_v1"}, {"journalator", "Journalator.lua", "addon_ledger_v1"}, {"tsm", "TradeSkillMaster.lua", "addon_ledger_v1"}, {"dungeonjournal", "ForeverDungeonJournal.lua", "dungeon_sources_v1"}, {"combatlog", "WoWCombatLog-fixture.txt", "combatlog_v1"}} {
		t.Run(c.addon, func(t *testing.T) {
			raw := []byte("source")
			if c.addon == "combatlog" {
				raw = []byte("COMBAT_LOG_VERSION,22\nPlayer-0-00000001")
			}
			rec := bundle.Receipt{ID: c.addon, Kind: "addon", Edition: "classic_era", Addon: c.addon, SHA256: staging.Hash(raw), CreatedAt: "2026-12-11T12:00:00Z"}
			var blob bytes.Buffer
			z := zip.NewWriter(&blob)
			m, _ := json.Marshal(map[string]any{"sha256": rec.SHA256, "edition": rec.Edition, "kind": "addon", "region": "eu", "accountId": "original-account"})
			for name, b := range map[string][]byte{"manifest.json": m, c.name: raw} {
				f, e := z.Create(name)
				if e != nil {
					t.Fatal(e)
				}
				f.Write(b)
			}
			if e := z.Close(); e != nil {
				t.Fatal(e)
			}
			rec.ZIPHash = staging.Hash(blob.Bytes())
			api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/v1/ingest/pending" {
					json.NewEncoder(w).Encode(map[string]any{"receipts": []bundle.Receipt{rec}})
				} else {
					w.Write(blob.Bytes())
				}
			}))
			defer api.Close()
			spool, e := staging.Open(t.TempDir())
			if e != nil {
				t.Fatal(e)
			}
			client := Client{API: api.URL, Token: "fixture"}
			keys, e := client.PullKind(context.Background(), spool, "addon", 20)
			if e != nil || len(keys) != 1 {
				t.Fatal(keys, e)
			}
			in, e := spool.Read(keys[0])
			if e != nil || in.Kind != c.kind || in.Edition != "classic_era" || in.Region != "eu" || in.AccountID != "original-account" || in.UploadedAt.IsZero() {
				t.Fatal(in.Kind, in.Edition, in.Region, in.AccountID, e)
			}
		})
	}
}
