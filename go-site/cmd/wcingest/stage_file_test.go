package main

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"wowcensus.io/go-site/internal/ingest/staging"
)

func TestStageOfflineFileWithoutDatabase(t *testing.T) {
	dir := t.TempDir()
	f := filepath.Join(dir, "WoWCensus.lua")
	if err := os.WriteFile(f, []byte(`WoWCensusDB={realms={}}`), 0600); err != nil {
		t.Fatal(err)
	}
	root := filepath.Join(dir, "spool")
	if err := run(context.Background(), []string{"stage-file", "-file", f, "-edition", "retail", "-spool", root}); err != nil {
		t.Fatal(err)
	}
	s, err := staging.Open(root)
	if err != nil {
		t.Fatal(err)
	}
	count := 0
	if err = s.Walk(func(key string) error {
		in, e := s.Read(key)
		if e != nil {
			return e
		}
		if in.Edition != "retail" || in.Kind != "wowcensus_save_v1" {
			t.Fatal(in.Edition, in.Kind)
		}
		count++
		return nil
	}); err != nil || count != 1 {
		t.Fatal(count, err)
	}
}
