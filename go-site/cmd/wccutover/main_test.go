package main

import (
	"bytes"
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"wowcensus.io/go-site/internal/testkit"
)

func setupCutoverFixture(t *testing.T) (liveDB, targetDB *testkit.DB) {
	t.Helper()
	liveDB = testkit.New(t)
	targetDB = testkit.New(t)

	// Published authoritative tables on live.
	liveDB.Exec(t, `
		CREATE SCHEMA IF NOT EXISTS marketlens_import;
		CREATE TABLE marketlens_import.cut_small (
			id   serial PRIMARY KEY,
			name text NOT NULL
		);
		CREATE TABLE marketlens_import.cut_big (
			id      bigserial PRIMARY KEY,
			payload text NOT NULL
		);
		INSERT INTO marketlens_import.cut_small (name) VALUES ('alpha'), ('beta');
		INSERT INTO marketlens_import.cut_big (payload)
		SELECT repeat('x', 200) || g::text FROM generate_series(1, 200) g;
		CREATE PUBLICATION wc_staging FOR TABLE marketlens_import.cut_small, marketlens_import.cut_big;
	`)

	// Matching tables on target, PLUS extra Go-only columns that live does not publish.
	targetDB.Exec(t, `
		CREATE SCHEMA IF NOT EXISTS marketlens_import;
		CREATE TABLE marketlens_import.cut_small (
			id          serial PRIMARY KEY,
			name        text NOT NULL,
			identity_id bigint
		);
		CREATE TABLE marketlens_import.cut_big (
			id             bigserial PRIMARY KEY,
			payload        text NOT NULL,
			content_sha256 text NOT NULL DEFAULT 'go-only'
		);
		INSERT INTO marketlens_import.cut_small (id, name, identity_id) VALUES (1, 'alpha', 9001), (2, 'beta', 9002);
		INSERT INTO marketlens_import.cut_big (id, payload, content_sha256)
		SELECT g, repeat('x', 200) || g::text, 'sha-' || g::text FROM generate_series(1, 200) g;
	`)
	return liveDB, targetDB
}

func TestLiveConnectionIsStrictlyReadOnly(t *testing.T) {
	liveDB := testkit.New(t)
	ctx := context.Background()
	live, err := connectLive(ctx, liveDB.URL, 30*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer live.Close(ctx)

	if _, err := live.Exec(ctx, `CREATE TEMP TABLE should_fail (x int)`); err == nil {
		t.Fatal("expected write on live connection to fail under default_transaction_read_only=on")
	} else if !strings.Contains(err.Error(), "read-only") {
		t.Fatalf("unexpected error on read-only live write: %v", err)
	}
}

func TestValidateMatchesWithExtraGoColumnsAndSmallestFirst(t *testing.T) {
	liveDB, targetDB := setupCutoverFixture(t)
	statePath := filepath.Join(t.TempDir(), "state.json")

	var out, errBuf bytes.Buffer
	err := runCLI(context.Background(), []string{
		"validate",
		"-live", liveDB.URL,
		"-target", targetDB.URL,
		"-state", statePath,
		"-timeout", "2m",
	}, &out, &errBuf)
	if err != nil {
		t.Fatalf("validate failed: %v\nstdout:\n%s\nstderr:\n%s", err, out.String(), errBuf.String())
	}

	// Verify smallest table (cut_small) was validated before cut_big.
	txt := out.String()
	iSmall := strings.Index(txt, "marketlens_import.cut_small")
	iBig := strings.Index(txt, "marketlens_import.cut_big")
	if iSmall < 0 || iBig < 0 || iSmall >= iBig {
		t.Fatalf("expected cut_small before cut_big in output:\n%s", txt)
	}

	st, err := loadState(statePath)
	if err != nil {
		t.Fatal(err)
	}
	if !st.ValidatePassed || len(st.Validated) != 2 {
		t.Fatalf("state = %+v, want ValidatePassed=true with 2 tables", st)
	}

	// -resume skips both already-OK tables.
	var out2 bytes.Buffer
	if err := runCLI(context.Background(), []string{
		"validate", "-live", liveDB.URL, "-target", targetDB.URL, "-state", statePath, "-resume",
	}, &out2, &errBuf); err != nil {
		t.Fatalf("resume failed: %v", err)
	}
	if strings.Count(out2.String(), "SKIP(OK)") != 2 {
		t.Fatalf("expected 2 SKIP(OK) lines on resume, got:\n%s", out2.String())
	}
}

func TestValidateCatchesChangedAndMissingRows(t *testing.T) {
	liveDB, targetDB := setupCutoverFixture(t)
	statePath := filepath.Join(t.TempDir(), "state.json")

	// 1. Mutate one row's published column on target -> must fail and mark validate_passed = false.
	targetDB.Exec(t, `UPDATE marketlens_import.cut_small SET name = 'BETA_DRIFT' WHERE id = 2`)
	var out, errBuf bytes.Buffer
	err := runCLI(context.Background(), []string{
		"validate", "-live", liveDB.URL, "-target", targetDB.URL, "-state", statePath,
	}, &out, &errBuf)
	if err == nil {
		t.Fatalf("expected validate to fail on changed row; output:\n%s", out.String())
	}
	if !strings.Contains(out.String(), "MISMATCH") {
		t.Fatalf("expected MISMATCH in output:\n%s", out.String())
	}
	st, err := loadState(statePath)
	if err != nil {
		t.Fatal(err)
	}
	if st.ValidatePassed || st.Validated["marketlens_import.cut_small"].OK || !st.Validated["marketlens_import.cut_big"].OK {
		t.Fatalf("unexpected state after changed row: %+v", st)
	}

	// 2. Fix cut_small and resume -> cut_big is skipped, cut_small re-checked and passes.
	targetDB.Exec(t, `UPDATE marketlens_import.cut_small SET name = 'beta' WHERE id = 2`)
	out.Reset()
	if err := runCLI(context.Background(), []string{
		"validate", "-live", liveDB.URL, "-target", targetDB.URL, "-state", statePath, "-resume",
	}, &out, &errBuf); err != nil {
		t.Fatalf("validate -resume after fix failed: %v\n%s", err, out.String())
	}
	if !strings.Contains(out.String(), "SKIP(OK)") {
		t.Fatalf("expected cut_big SKIP(OK) on resume:\n%s", out.String())
	}
	st, err = loadState(statePath)
	if err != nil || !st.ValidatePassed {
		t.Fatalf("expected ValidatePassed=true after resume, got %+v (%v)", st, err)
	}

	// 3. Delete one row on target and validate subset -tables cut_big -> must catch missing row.
	targetDB.Exec(t, `DELETE FROM marketlens_import.cut_big WHERE id = 42`)
	out.Reset()
	err = runCLI(context.Background(), []string{
		"validate", "-live", liveDB.URL, "-target", targetDB.URL, "-state", statePath, "-tables", "cut_big",
	}, &out, &errBuf)
	if err == nil {
		t.Fatalf("expected validate to fail on missing row; output:\n%s", out.String())
	}
	st, err = loadState(statePath)
	if err != nil || st.ValidatePassed {
		t.Fatalf("expected ValidatePassed=false after missing row, got %+v (%v)", st, err)
	}
}

func TestSequencesAdvanceAndVerifyOwnerMax(t *testing.T) {
	liveDB, targetDB := setupCutoverFixture(t)

	// Add an unused sequence on both sides to verify NULL last_value -> 1001.
	for _, db := range []*testkit.DB{liveDB, targetDB} {
		db.Exec(t, `CREATE SEQUENCE marketlens_import.cut_unused_seq`)
	}

	var out, errBuf bytes.Buffer
	if err := runCLI(context.Background(), []string{
		"sequences", "-live", liveDB.URL, "-target", targetDB.URL, "-schema", "marketlens_import",
	}, &out, &errBuf); err != nil {
		t.Fatalf("sequences failed: %v\n%s", err, out.String())
	}

	// Verify target sequences were advanced to live + 1000 (2->1002, 200->1200, unused->1001).
	ctx := context.Background()
	want := map[string]int64{
		"cut_small_id_seq": 1002,
		"cut_big_id_seq":   1200,
		"cut_unused_seq":   1001,
	}
	for seq, wantLast := range want {
		var got int64
		if err := targetDB.Pool.QueryRow(ctx, `SELECT last_value FROM pg_sequences WHERE schemaname = 'marketlens_import' AND sequencename = $1`, seq).Scan(&got); err != nil {
			t.Fatalf("sequence %s: %v", seq, err)
		}
		if got != wantLast {
			t.Errorf("target sequence %s last_value = %d, want %d", seq, got, wantLast)
		}
	}

	// Safety check: if target has a row whose id exceeds live + 1000, sequences must fail.
	targetDB.Exec(t, `INSERT INTO marketlens_import.cut_small (id, name) VALUES (5000, 'ahead')`)
	out.Reset()
	if err := runCLI(context.Background(), []string{
		"sequences", "-live", liveDB.URL, "-target", targetDB.URL, "-schema", "marketlens_import",
	}, &out, &errBuf); err == nil {
		t.Fatalf("expected sequences to fail when owner max exceeds nextval; output:\n%s", out.String())
	} else if !strings.Contains(err.Error(), "does not exceed max") {
		t.Fatalf("unexpected error: %v", err)
	}
}

func TestSingleWriterGuardsAndDDLOrder(t *testing.T) {
	statePath := filepath.Join(t.TempDir(), "state.json")

	// 1. Refuses without -yes.
	if err := checkSingleWriterGuards(config{subName: "wc_staging", statePath: statePath, yes: false}); err == nil {
		t.Fatal("expected refusal without -yes")
	}
	// 2. Refuses when state file does not exist.
	if err := checkSingleWriterGuards(config{subName: "wc_staging", statePath: statePath, yes: true}); err == nil {
		t.Fatal("expected refusal without state file")
	}
	// 3. Refuses when validate_passed is false.
	if err := saveState(statePath, &cutoverState{
		Publication:    "wc_staging",
		Subscription:   "wc_staging",
		AllTables:      []string{"marketlens_import.cut_small"},
		Validated:      map[string]tableResult{"marketlens_import.cut_small": {OK: false}},
		ValidatePassed: false,
	}); err != nil {
		t.Fatal(err)
	}
	if err := checkSingleWriterGuards(config{subName: "wc_staging", statePath: statePath, yes: true}); err == nil {
		t.Fatal("expected refusal when validate_passed=false")
	}

	// 4. Succeeds with -yes and validate_passed=true; verifies exact 3 DDL statements in order.
	if err := saveState(statePath, &cutoverState{
		Publication:    "wc_staging",
		Subscription:   "wc_staging",
		AllTables:      []string{"marketlens_import.cut_small"},
		Validated:      map[string]tableResult{"marketlens_import.cut_small": {OK: true}},
		ValidatePassed: true,
	}); err != nil {
		t.Fatal(err)
	}
	var ran []string
	var out bytes.Buffer
	err := runSingleWriter(context.Background(), nil, config{
		subName:   "wc_staging",
		statePath: statePath,
		yes:       true,
	}, &out, func(_ context.Context, stmt string) error {
		ran = append(ran, stmt)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	wantDDL := []string{
		`ALTER SUBSCRIPTION "wc_staging" DISABLE`,
		`ALTER SUBSCRIPTION "wc_staging" SET (slot_name = NONE)`,
		`DROP SUBSCRIPTION "wc_staging"`,
	}
	if !equalStrings(ran, wantDDL) {
		t.Fatalf("ran DDL = %v, want %v", ran, wantDDL)
	}
	st, err := loadState(statePath)
	if err != nil || !st.SingleWriterDone {
		t.Fatalf("expected SingleWriterDone=true, got %+v (%v)", st, err)
	}
}

func TestLSNWaitReadsLiveLSNAndWaitsForDrain(t *testing.T) {
	liveDB := testkit.New(t)
	targetDB := testkit.New(t)
	ctx := context.Background()

	live, err := connectLive(ctx, liveDB.URL, 30*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer live.Close(ctx)
	target, err := connectTarget(ctx, targetDB.URL, 30*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer target.Close(ctx)

	statePath := filepath.Join(t.TempDir(), "state.json")
	calls := 0
	var out bytes.Buffer
	err = runLSNWait(ctx, live, target, config{
		subName:      "wc_staging",
		statePath:    statePath,
		pollInterval: 10 * time.Millisecond,
		waitTimeout:  5 * time.Second,
	}, &out, func(_ context.Context, _ *pgx.Conn, _, wantLSN string, _ time.Time) (lsnStatus, error) {
		calls++
		switch calls {
		case 1:
			return lsnStatus{Found: true, LatestEndLSN: "0/1", CaughtUp: false, PendingOlder: 5}, nil
		case 2:
			return lsnStatus{Found: true, LatestEndLSN: wantLSN, CaughtUp: true, PendingOlder: 2}, nil
		default:
			return lsnStatus{Found: true, LatestEndLSN: wantLSN, CaughtUp: true, PendingOlder: 0}, nil
		}
	})
	if err != nil {
		t.Fatalf("runLSNWait: %v", err)
	}
	if calls != 3 {
		t.Fatalf("expected 3 polls until caught up + drained, got %d", calls)
	}
	st, err := loadState(statePath)
	if err != nil || st.LastLSN == "" {
		t.Fatalf("expected LastLSN saved in state, got %+v (%v)", st, err)
	}
}
