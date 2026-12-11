// Package bundle validates companion submissions before they enter the import queue.
// It performs no database writes and never acknowledges a remote receipt.
package bundle

import (
	"archive/zip"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"unicode/utf8"
)

const (
	MaxZIP      = 64 << 20
	MaxPayload  = 256 << 20
	MaxManifest = 64 << 10
	MaxRatio    = 60
)

type Receipt struct {
	ID        string `json:"id"`
	Addon     string `json:"addon,omitempty"`
	CreatedAt string `json:"created_at,omitempty"`
	ClientID  string `json:"client_id,omitempty"`
	Region    string `json:"region,omitempty"`
	AccountID string `json:"account_id,omitempty"`
	Edition   string `json:"edition"`
	Kind      string `json:"kind"`
	SHA256    string `json:"sha256"`
	ZIPHash   string `json:"zip_sha256"`
}

type Manifest struct {
	SHA256    string  `json:"sha256"`
	Edition   string  `json:"edition"`
	Kind      *string `json:"kind"`
	Mode      string  `json:"mode"`
	Region    string  `json:"region"`
	AccountID string  `json:"accountId"`
	SourceID  string  `json:"sourceId"`
	Uploaded  string  `json:"uploaded"`
	Rows      *int64  `json:"rows"`
}

type Validated struct {
	Payload     []byte
	Manifest    Manifest
	RawManifest []byte
}

func digest(b []byte) string { h := sha256.Sum256(b); return hex.EncodeToString(h[:]) }
func kind(k string) string {
	if k == "" {
		return "wowcensus"
	}
	return k
}

// Check ports pull-companion-uploads.py's bundle contract. The caller selects
// the expected payload name from its supported add-on list, never a ZIP path.
func Check(rec Receipt, blob []byte, payloadName string) (Validated, error) {
	var result Validated
	if len(blob) > MaxZIP || digest(blob) != rec.ZIPHash {
		return result, fmt.Errorf("bundle size or SHA-256 mismatch")
	}
	if payloadName == "" || payloadName == "manifest.json" || bytes.ContainsAny([]byte(payloadName), `/\`) {
		return result, fmt.Errorf("invalid payload name")
	}
	z, err := zip.NewReader(bytes.NewReader(blob), int64(len(blob)))
	if err != nil {
		return result, fmt.Errorf("open bundle: %w", err)
	}
	if len(z.File) != 2 {
		return result, fmt.Errorf("expected exactly manifest and payload")
	}
	members := map[string]*zip.File{}
	for _, f := range z.File {
		if (f.Name != "manifest.json" && f.Name != payloadName) || members[f.Name] != nil {
			return result, fmt.Errorf("unexpected or duplicate member %q", f.Name)
		}
		members[f.Name] = f
	}
	raw, err := read(members["manifest.json"], MaxManifest, false)
	if err != nil {
		return result, err
	}
	if !utf8.Valid(raw) || len(bytes.TrimSpace(raw)) == 0 || bytes.TrimSpace(raw)[0] != '{' {
		return result, fmt.Errorf("manifest must be a UTF-8 JSON object")
	}
	m := Manifest{Mode: "full"}
	if err = json.Unmarshal(raw, &m); err != nil {
		return result, fmt.Errorf("manifest: %w", err)
	}
	// JSON null is not a valid mode; unlike an absent mode it must not default.
	var fields map[string]json.RawMessage
	if err = json.Unmarshal(raw, &fields); err != nil {
		return result, err
	}
	if v, ok := fields["mode"]; ok && bytes.Equal(bytes.TrimSpace(v), []byte("null")) {
		return result, fmt.Errorf("null mode")
	}
	mk := ""
	if m.Kind != nil {
		mk = *m.Kind
	}
	if m.SHA256 != rec.SHA256 || m.Edition != rec.Edition || kind(mk) != kind(rec.Kind) || (m.Mode != "full" && m.Mode != "session") {
		return result, fmt.Errorf("manifest does not match receipt")
	}
	payload, err := read(members[payloadName], MaxPayload, true)
	if err != nil {
		return result, err
	}
	if digest(payload) != rec.SHA256 {
		return result, fmt.Errorf("payload SHA-256 mismatch")
	}
	if payloadName == "WoWCensus.lua" && !bytes.HasPrefix(bytes.TrimSpace(payload), []byte("WoWCensusDB")) {
		return result, fmt.Errorf("not a WoWCensus save")
	}
	return Validated{Payload: payload, Manifest: m, RawManifest: raw}, nil
}

func read(f *zip.File, limit uint64, ratio bool) ([]byte, error) {
	if f == nil {
		return nil, fmt.Errorf("missing bundle member")
	}
	compressed := f.CompressedSize64
	if compressed == 0 {
		compressed = 1
	}
	if f.UncompressedSize64 > limit || (ratio && f.UncompressedSize64/compressed > MaxRatio) || (ratio && f.UncompressedSize64 > compressed*MaxRatio) {
		return nil, fmt.Errorf("member %q exceeds size or inflation limit", f.Name)
	}
	r, err := f.Open()
	if err != nil {
		return nil, err
	}
	defer r.Close()
	b, err := io.ReadAll(io.LimitReader(r, int64(limit)+1))
	if err != nil {
		return nil, err
	}
	if uint64(len(b)) > limit || uint64(len(b)) != f.UncompressedSize64 {
		return nil, fmt.Errorf("member size mismatch")
	}
	return b, nil
}
