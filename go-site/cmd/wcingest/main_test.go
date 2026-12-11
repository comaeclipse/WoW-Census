package main

import "testing"

func TestLocalDatabaseBoundary(t *testing.T) {
	for _, tc := range []struct {
		url string
		ok  bool
	}{
		{"postgres://wc_ingest@127.0.0.1:5433/wc_codex?sslmode=disable", true},
		{"postgres://skarz@localhost:5433/wc_test_example", true},
		{"postgres://skarz@127.0.0.1:5433/marketlens_local", false},
		{"postgres://wc_ingest@production.example/wc_codex", false},
		{"postgres://wc_ingest@127.0.0.1/wc_codex?host=production.example", false},
		{"postgres://wc_ingest@127.0.0.1/wc_codex?dbname=marketlens_local", false},
	} {
		t.Run(tc.url, func(t *testing.T) {
			t.Setenv("WC_INGEST_DATABASE_URL", tc.url)
			_, err := localDSN()
			if (err == nil) != tc.ok {
				t.Fatalf("allowed=%v error=%v", tc.ok, err)
			}
		})
	}
}

func TestProductionTarget(t *testing.T) {
	t.Setenv("WC_INGEST_TARGET", "production")
	for _, tc := range []struct {
		url string
		ok  bool
	}{
		{"postgres:///marketlens?host=/var/run/postgresql&port=5433&user=wc_ingest", true},
		{"postgres://wc_ingest@127.0.0.1:5433/marketlens", true},
		{"postgres://skarz@127.0.0.1:5433/marketlens_local", false},
		{"mysql://x@127.0.0.1/marketlens", false},
	} {
		t.Run(tc.url, func(t *testing.T) {
			t.Setenv("WC_INGEST_DATABASE_URL", tc.url)
			if _, err := localDSN(); (err == nil) != tc.ok {
				t.Fatalf("allowed=%v error=%v", tc.ok, err)
			}
		})
	}
}
