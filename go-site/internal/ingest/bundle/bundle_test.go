package bundle

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"testing"
)

func fixture(t *testing.T, names []string, mode any) (Receipt, []byte) {
	t.Helper()
	payload := []byte("WoWCensusDB = { version = 1 }")
	rec := Receipt{Edition: "classic_beta", SHA256: digest(payload)}
	manifest, err := json.Marshal(map[string]any{"edition": rec.Edition, "sha256": rec.SHA256, "mode": mode})
	if err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	z := zip.NewWriter(&buf)
	for _, name := range names {
		w, err := z.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		b := payload
		if name == "manifest.json" {
			b = manifest
		}
		if _, err = w.Write(b); err != nil {
			t.Fatal(err)
		}
	}
	if err = z.Close(); err != nil {
		t.Fatal(err)
	}
	rec.ZIPHash = digest(buf.Bytes())
	return rec, buf.Bytes()
}

func TestValidation(t *testing.T) {
	for _, tc := range []struct {
		name  string
		names []string
		mode  any
		valid bool
	}{
		{"session", []string{"manifest.json", "WoWCensus.lua"}, "session", true},
		{"duplicate", []string{"manifest.json", "manifest.json"}, "full", false},
		{"traversal", []string{"manifest.json", "../WoWCensus.lua"}, "full", false},
		{"extra", []string{"manifest.json", "WoWCensus.lua", "extra"}, "full", false},
		{"null mode", []string{"manifest.json", "WoWCensus.lua"}, nil, false},
		{"invalid mode", []string{"manifest.json", "WoWCensus.lua"}, "partial", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rec, blob := fixture(t, tc.names, tc.mode)
			result, err := Check(rec, blob, "WoWCensus.lua")
			if (err == nil) != tc.valid {
				t.Fatalf("valid=%v error=%v", tc.valid, err)
			}
			if tc.valid && result.Manifest.Edition != "classic_beta" {
				t.Fatal("source edition changed")
			}
		})
	}
}

func TestReceiptMismatch(t *testing.T) {
	rec, blob := fixture(t, []string{"manifest.json", "WoWCensus.lua"}, "full")
	rec.Edition = "forever"
	if _, err := Check(rec, blob, "WoWCensus.lua"); err == nil {
		t.Fatal("accepted different edition")
	}
	rec, blob = fixture(t, []string{"manifest.json", "WoWCensus.lua"}, "full")
	blob[len(blob)-1] ^= 1
	if _, err := Check(rec, blob, "WoWCensus.lua"); err == nil {
		t.Fatal("accepted corrupted ZIP")
	}
}
