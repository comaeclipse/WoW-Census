// Command wccutover automates the serial cutover steps in docs/go-native/cutover.md §3-§5.
//
// Subcommands:
//
//	wccutover lsn           print live's WAL LSN and wait until target catches up and feed_pending drains
//	wccutover validate      serially compare count(*) and published-column row hashes, smallest table first
//	wccutover sequences     advance marketlens_import sequences on target to live's last_value + 1000 and verify
//	wccutover single-writer disable and drop the target subscription (requires -yes and passed validate state)
//
// The -live connection is always opened with default_transaction_read_only=on using
// a single connection so nothing ever writes to or runs in parallel against live.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/jackc/pgx/v5"
)

const (
	defaultPub         = "wc_staging"
	defaultSub         = "wc_staging"
	defaultSchema      = "marketlens_import"
	defaultStateFile   = "wccutover-state.json"
	defaultStmtTimeout = 15 * time.Minute
	sequenceMargin     = int64(1000)
)

type config struct {
	liveURL     string
	targetURL   string
	pubName     string
	subName     string
	schema      string
	statePath   string
	stmtTimeout time.Duration
	// validate flags
	tablesFlag string
	resume     bool
	// lsn flags
	pollInterval time.Duration
	waitTimeout  time.Duration
	// single-writer flags
	yes bool
}

type tableResult struct {
	OK          bool      `json:"ok"`
	LiveCount   int64     `json:"live_count"`
	TargetCount int64     `json:"target_count"`
	LiveHash    string    `json:"live_hash"`
	TargetHash  string    `json:"target_hash"`
	Columns     []string  `json:"columns"`
	Bytes       int64     `json:"bytes"`
	CheckedAt   time.Time `json:"checked_at"`
	DurationMS  int64     `json:"ms"`
}

type cutoverState struct {
	Publication      string                 `json:"publication"`
	Subscription     string                 `json:"subscription"`
	UpdatedAt        time.Time              `json:"updated_at"`
	LastLSN          string                 `json:"last_lsn,omitempty"`
	LastLSNAt        *time.Time             `json:"last_lsn_at,omitempty"`
	AllTables        []string               `json:"all_tables,omitempty"`
	Validated        map[string]tableResult `json:"validated,omitempty"`
	ValidatePassed   bool                   `json:"validate_passed"`
	SingleWriterDone bool                   `json:"single_writer_done,omitempty"`
	SingleWriterAt   *time.Time             `json:"single_writer_at,omitempty"`
}

func main() {
	if err := runCLI(context.Background(), os.Args[1:], os.Stdout, os.Stderr); err != nil {
		fmt.Fprintf(os.Stderr, "wccutover: %v\n", err)
		os.Exit(1)
	}
}

func runCLI(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	if len(args) == 0 {
		printUsage(stderr)
		return fmt.Errorf("subcommand required: lsn, validate, sequences, single-writer")
	}
	subcmd := args[0]
	fs := flag.NewFlagSet("wccutover "+subcmd, flag.ContinueOnError)
	fs.SetOutput(stderr)

	var cfg config
	fs.StringVar(&cfg.liveURL, "live", os.Getenv("WC_CUTOVER_LIVE_URL"), "live PostgreSQL URL (read-only, via SSH tunnel)")
	fs.StringVar(&cfg.targetURL, "target", os.Getenv("WC_CUTOVER_TARGET_URL"), "target Go server PostgreSQL URL")
	fs.StringVar(&cfg.pubName, "pub", defaultPub, "logical publication name on live")
	fs.StringVar(&cfg.subName, "sub", defaultSub, "logical subscription name on target")
	fs.StringVar(&cfg.schema, "schema", defaultSchema, "schema for sequences subcommand")
	fs.StringVar(&cfg.statePath, "state", defaultStateFile, "path to local cutover state JSON file")
	fs.DurationVar(&cfg.stmtTimeout, "timeout", defaultStmtTimeout, "per-table statement_timeout (must be > 0)")

	switch subcmd {
	case "lsn":
		fs.DurationVar(&cfg.pollInterval, "poll", 2*time.Second, "poll interval while waiting on target")
		fs.DurationVar(&cfg.waitTimeout, "wait-timeout", 30*time.Minute, "maximum time to wait for sync and feed drain")
	case "validate":
		fs.StringVar(&cfg.tablesFlag, "tables", "", "comma-separated subset of tables to validate")
		fs.BoolVar(&cfg.resume, "resume", false, "skip tables already recorded OK in the state file")
	case "sequences":
	case "single-writer":
		fs.BoolVar(&cfg.yes, "yes", false, "confirm disabling and dropping the subscription")
	case "-h", "--help", "help":
		printUsage(stdout)
		return nil
	default:
		printUsage(stderr)
		return fmt.Errorf("unknown subcommand %q", subcmd)
	}

	if err := fs.Parse(args[1:]); err != nil {
		return err
	}
	if cfg.stmtTimeout <= 0 {
		return fmt.Errorf("-timeout must be > 0")
	}

	switch subcmd {
	case "lsn":
		return cmdLSN(ctx, cfg, stdout)
	case "validate":
		return cmdValidate(ctx, cfg, stdout)
	case "sequences":
		return cmdSequences(ctx, cfg, stdout)
	case "single-writer":
		return cmdSingleWriter(ctx, cfg, stdout)
	default:
		return fmt.Errorf("unknown subcommand %q", subcmd)
	}
}

func printUsage(w io.Writer) {
	fmt.Fprintln(w, "usage: wccutover <lsn|validate|sequences|single-writer> [flags]")
	fmt.Fprintln(w, "  lsn           -live URL -target URL [-sub wc_staging] [-poll 2s] [-wait-timeout 30m]")
	fmt.Fprintln(w, "  validate      -live URL -target URL [-pub wc_staging] [-tables a,b] [-resume] [-state FILE] [-timeout 15m]")
	fmt.Fprintln(w, "  sequences     -live URL -target URL [-schema marketlens_import] [-timeout 15m]")
	fmt.Fprintln(w, "  single-writer -target URL [-sub wc_staging] [-state FILE] -yes")
}

// connectLive opens a single, strictly read-only connection to live and verifies
// default_transaction_read_only = on before returning.
func connectLive(ctx context.Context, rawURL string, stmtTimeout time.Duration) (*pgx.Conn, error) {
	if strings.TrimSpace(rawURL) == "" {
		return nil, fmt.Errorf("-live URL is required")
	}
	pc, err := pgx.ParseConfig(rawURL)
	if err != nil {
		return nil, fmt.Errorf("parse -live URL: %w", err)
	}
	if pc.RuntimeParams == nil {
		pc.RuntimeParams = map[string]string{}
	}
	pc.RuntimeParams["default_transaction_read_only"] = "on"
	pc.RuntimeParams["application_name"] = "wccutover-live-ro"

	conn, err := pgx.ConnectConfig(ctx, pc)
	if err != nil {
		return nil, fmt.Errorf("connect live: %w", err)
	}
	var ro string
	if err := conn.QueryRow(ctx, `SHOW default_transaction_read_only`).Scan(&ro); err != nil {
		conn.Close(ctx)
		return nil, fmt.Errorf("verify live read-only: %w", err)
	}
	if ro != "on" {
		conn.Close(ctx)
		return nil, fmt.Errorf("live connection is not read-only (default_transaction_read_only=%q)", ro)
	}
	if err := setStatementTimeout(ctx, conn, stmtTimeout); err != nil {
		conn.Close(ctx)
		return nil, fmt.Errorf("set live statement_timeout: %w", err)
	}
	return conn, nil
}

// connectTarget opens a single connection to the Go server target database.
func connectTarget(ctx context.Context, rawURL string, stmtTimeout time.Duration) (*pgx.Conn, error) {
	if strings.TrimSpace(rawURL) == "" {
		return nil, fmt.Errorf("-target URL is required")
	}
	pc, err := pgx.ParseConfig(rawURL)
	if err != nil {
		return nil, fmt.Errorf("parse -target URL: %w", err)
	}
	if pc.RuntimeParams == nil {
		pc.RuntimeParams = map[string]string{}
	}
	pc.RuntimeParams["application_name"] = "wccutover-target"

	conn, err := pgx.ConnectConfig(ctx, pc)
	if err != nil {
		return nil, fmt.Errorf("connect target: %w", err)
	}
	if err := setStatementTimeout(ctx, conn, stmtTimeout); err != nil {
		conn.Close(ctx)
		return nil, fmt.Errorf("set target statement_timeout: %w", err)
	}
	return conn, nil
}

func setStatementTimeout(ctx context.Context, conn *pgx.Conn, d time.Duration) error {
	if d <= 0 {
		return fmt.Errorf("statement_timeout must be > 0")
	}
	ms := d.Milliseconds()
	if ms < 1 {
		ms = 1
	}
	_, err := conn.Exec(ctx, fmt.Sprintf("SET statement_timeout = '%dms'", ms))
	return err
}

// ---------------------------------------------------------------------------
// State file helpers
// ---------------------------------------------------------------------------

func loadState(path string) (*cutoverState, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return &cutoverState{Validated: map[string]tableResult{}}, nil
		}
		return nil, err
	}
	var st cutoverState
	if err := json.Unmarshal(b, &st); err != nil {
		return nil, fmt.Errorf("parse state %s: %w", path, err)
	}
	if st.Validated == nil {
		st.Validated = map[string]tableResult{}
	}
	return &st, nil
}

func saveState(path string, st *cutoverState) error {
	st.UpdatedAt = time.Now().UTC()
	b, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		return err
	}
	b = append(b, '\n')
	dir := filepath.Dir(path)
	if dir != "" && dir != "." {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return err
		}
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// ---------------------------------------------------------------------------
// Subcommand: lsn
// ---------------------------------------------------------------------------

type lsnStatus struct {
	Found        bool
	LatestEndLSN string
	CaughtUp     bool
	PendingOlder int64
}

func cmdLSN(ctx context.Context, cfg config, out io.Writer) error {
	shortTimeout := cfg.stmtTimeout
	if shortTimeout > time.Minute {
		shortTimeout = time.Minute
	}
	live, err := connectLive(ctx, cfg.liveURL, shortTimeout)
	if err != nil {
		return err
	}
	defer live.Close(ctx)

	target, err := connectTarget(ctx, cfg.targetURL, shortTimeout)
	if err != nil {
		return err
	}
	defer target.Close(ctx)

	return runLSNWait(ctx, live, target, cfg, out, queryTargetSyncStatus)
}

func runLSNWait(
	ctx context.Context,
	live, target *pgx.Conn,
	cfg config,
	out io.Writer,
	probe func(ctx context.Context, target *pgx.Conn, subName, wantLSN string, cutoff time.Time) (lsnStatus, error),
) error {
	var liveLSN string
	if err := live.QueryRow(ctx, `SELECT pg_current_wal_lsn()::text`).Scan(&liveLSN); err != nil {
		return fmt.Errorf("read live pg_current_wal_lsn: %w", err)
	}
	// Capture target clock at the moment live LSN was observed so feed_pending
	// changed_at comparisons use target's own clock.
	var cutoff time.Time
	if err := target.QueryRow(ctx, `SELECT now()`).Scan(&cutoff); err != nil {
		return fmt.Errorf("read target clock: %w", err)
	}
	fmt.Fprintf(out, "live WAL LSN: %s (target cutoff: %s)\n", liveLSN, cutoff.UTC().Format(time.RFC3339))

	if cfg.statePath != "" {
		st, err := loadState(cfg.statePath)
		if err == nil {
			st.LastLSN = liveLSN
			t := cutoff.UTC()
			st.LastLSNAt = &t
			if st.Subscription == "" {
				st.Subscription = cfg.subName
			}
			_ = saveState(cfg.statePath, st)
		}
	}

	poll := cfg.pollInterval
	if poll <= 0 {
		poll = 2 * time.Second
	}
	waitCtx := ctx
	if cfg.waitTimeout > 0 {
		var cancel context.CancelFunc
		waitCtx, cancel = context.WithTimeout(ctx, cfg.waitTimeout)
		defer cancel()
	}

	var lastMsg string
	for {
		status, err := probe(waitCtx, target, cfg.subName, liveLSN, cutoff)
		if err != nil {
			return err
		}
		if !status.Found {
			return fmt.Errorf("subscription %q not active in pg_stat_subscription on target", cfg.subName)
		}
		msg := fmt.Sprintf("subscription %s: latest_end_lsn=%s (caught_up=%t), feed_pending<=cutoff=%d",
			cfg.subName, status.LatestEndLSN, status.CaughtUp, status.PendingOlder)
		if msg != lastMsg {
			fmt.Fprintln(out, msg)
			lastMsg = msg
		}
		if status.CaughtUp && status.PendingOlder == 0 {
			fmt.Fprintf(out, "sync complete: target passed %s and wc.feed_pending drained\n", liveLSN)
			return nil
		}
		select {
		case <-waitCtx.Done():
			return fmt.Errorf("waiting for %s sync/drain: %w", liveLSN, waitCtx.Err())
		case <-time.After(poll):
		}
	}
}

func queryTargetSyncStatus(ctx context.Context, target *pgx.Conn, subName, wantLSN string, cutoff time.Time) (lsnStatus, error) {
	var st lsnStatus
	err := target.QueryRow(ctx, `
		SELECT coalesce(latest_end_lsn::text, ''), coalesce(latest_end_lsn >= $2::pg_lsn, false)
		  FROM pg_stat_subscription
		 WHERE subname = $1 AND relid IS NULL`, subName, wantLSN).
		Scan(&st.LatestEndLSN, &st.CaughtUp)
	if errors.Is(err, pgx.ErrNoRows) {
		return st, nil
	}
	if err != nil {
		return st, fmt.Errorf("query pg_stat_subscription: %w", err)
	}
	st.Found = true

	var hasPending bool
	if err := target.QueryRow(ctx, `SELECT to_regclass('wc.feed_pending') IS NOT NULL`).Scan(&hasPending); err != nil {
		return st, err
	}
	if hasPending {
		if err := target.QueryRow(ctx, `SELECT count(*)::bigint FROM wc.feed_pending WHERE changed_at <= $1`, cutoff).
			Scan(&st.PendingOlder); err != nil {
			return st, fmt.Errorf("query wc.feed_pending: %w", err)
		}
	}
	return st, nil
}

// ---------------------------------------------------------------------------
// Subcommand: validate
// ---------------------------------------------------------------------------

type pubTable struct {
	Schema  string
	Table   string
	Columns []string
	Bytes   int64
}

func (p pubTable) fullName() string { return p.Schema + "." + p.Table }

func cmdValidate(ctx context.Context, cfg config, out io.Writer) error {
	live, err := connectLive(ctx, cfg.liveURL, cfg.stmtTimeout)
	if err != nil {
		return err
	}
	defer live.Close(ctx)

	target, err := connectTarget(ctx, cfg.targetURL, cfg.stmtTimeout)
	if err != nil {
		return err
	}
	defer target.Close(ctx)

	return runValidate(ctx, live, target, cfg, out)
}

func runValidate(ctx context.Context, live, target *pgx.Conn, cfg config, out io.Writer) error {
	// Fetch publication tables on live, smallest first.
	tables, err := publishedTables(ctx, live, cfg.pubName)
	if err != nil {
		return err
	}
	if len(tables) == 0 {
		return fmt.Errorf("publication %q has no tables on live", cfg.pubName)
	}

	st, err := loadState(cfg.statePath)
	if err != nil {
		return err
	}
	if st.Publication != "" && st.Publication != cfg.pubName && cfg.resume {
		return fmt.Errorf("state file %s is for publication %q, not %q", cfg.statePath, st.Publication, cfg.pubName)
	}
	st.Publication = cfg.pubName
	st.Subscription = cfg.subName
	allNames := make([]string, len(tables))
	for i, tbl := range tables {
		allNames[i] = tbl.fullName()
	}
	st.AllTables = allNames
	if !cfg.resume && cfg.tablesFlag == "" {
		st.Validated = map[string]tableResult{}
	}

	filter := parseTableFilter(cfg.tablesFlag)
	var selected []pubTable
	for _, tbl := range tables {
		if len(filter) == 0 || filter[tbl.Table] || filter[tbl.fullName()] {
			selected = append(selected, tbl)
		}
	}
	if len(selected) == 0 {
		return fmt.Errorf("-tables %q matched no tables in publication %q", cfg.tablesFlag, cfg.pubName)
	}

	tw := tabwriter.NewWriter(out, 0, 4, 2, ' ', 0)
	fmt.Fprintln(tw, "TABLE\tSTATUS\tLIVE_ROWS\tTARGET_ROWS\tLIVE_HASH\tTARGET_HASH\tTIME")

	mismatches := 0
	for _, tbl := range selected {
		name := tbl.fullName()
		if cfg.resume {
			if prev, ok := st.Validated[name]; ok && prev.OK && equalStrings(prev.Columns, tbl.Columns) {
				fmt.Fprintf(tw, "%s\tSKIP(OK)\t%d\t%d\t%s\t%s\t%dms\n",
					name, prev.LiveCount, prev.TargetCount, prev.LiveHash, prev.TargetHash, prev.DurationMS)
				_ = tw.Flush()
				continue
			}
		}

		t0 := time.Now()
		// Strictly serial: live first, then target, with explicit per-table statement_timeout.
		if err := setStatementTimeout(ctx, live, cfg.stmtTimeout); err != nil {
			return fmt.Errorf("%s: live timeout: %w", name, err)
		}
		lCount, lHash, err := tableFingerprint(ctx, live, tbl)
		if err != nil {
			return fmt.Errorf("live %s: %w", name, err)
		}

		if err := setStatementTimeout(ctx, target, cfg.stmtTimeout); err != nil {
			return fmt.Errorf("%s: target timeout: %w", name, err)
		}
		tCount, tHash, err := tableFingerprint(ctx, target, tbl)
		if err != nil {
			return fmt.Errorf("target %s: %w", name, err)
		}
		dur := time.Since(t0)

		ok := lCount == tCount && lHash == tHash
		res := tableResult{
			OK:          ok,
			LiveCount:   lCount,
			TargetCount: tCount,
			LiveHash:    lHash,
			TargetHash:  tHash,
			Columns:     tbl.Columns,
			Bytes:       tbl.Bytes,
			CheckedAt:   time.Now().UTC(),
			DurationMS:  dur.Milliseconds(),
		}
		st.Validated[name] = res
		st.ValidatePassed = allTablesValidatedOK(st)
		if cfg.statePath != "" {
			if err := saveState(cfg.statePath, st); err != nil {
				return fmt.Errorf("save state %s: %w", cfg.statePath, err)
			}
		}

		status := "OK"
		if !ok {
			status = "MISMATCH"
			mismatches++
		}
		fmt.Fprintf(tw, "%s\t%s\t%d\t%d\t%s\t%s\t%s\n",
			name, status, lCount, tCount, lHash, tHash, dur.Round(time.Millisecond))
		_ = tw.Flush()
	}

	st.ValidatePassed = allTablesValidatedOK(st)
	if cfg.statePath != "" {
		if err := saveState(cfg.statePath, st); err != nil {
			return fmt.Errorf("save state %s: %w", cfg.statePath, err)
		}
	}
	if mismatches > 0 {
		return fmt.Errorf("validation failed: %d table(s) mismatched", mismatches)
	}
	fmt.Fprintf(out, "validate summary: %d checked, 0 mismatches (full publication validated=%t)\n",
		len(selected), st.ValidatePassed)
	return nil
}

func allTablesValidatedOK(st *cutoverState) bool {
	if len(st.AllTables) == 0 {
		return false
	}
	for _, name := range st.AllTables {
		r, ok := st.Validated[name]
		if !ok || !r.OK {
			return false
		}
	}
	return true
}

func publishedTables(ctx context.Context, live *pgx.Conn, pubName string) ([]pubTable, error) {
	rows, err := live.Query(ctx, `
		SELECT pt.schemaname,
		       pt.tablename,
		       pt.attnames::text[],
		       pg_relation_size(c.oid)::bigint
		  FROM pg_publication_tables pt
		  JOIN pg_namespace n ON n.nspname = pt.schemaname
		  JOIN pg_class c ON c.relnamespace = n.oid AND c.relname = pt.tablename
		 WHERE pt.pubname = $1
		 ORDER BY pg_relation_size(c.oid) ASC, pt.schemaname ASC, pt.tablename ASC`, pubName)
	if err != nil {
		return nil, fmt.Errorf("read pg_publication_tables(%s): %w", pubName, err)
	}
	defer rows.Close()
	var out []pubTable
	for rows.Next() {
		var pt pubTable
		if err := rows.Scan(&pt.Schema, &pt.Table, &pt.Columns, &pt.Bytes); err != nil {
			return nil, err
		}
		if len(pt.Columns) == 0 {
			return nil, fmt.Errorf("published table %s has no columns in pg_publication_tables", pt.fullName())
		}
		out = append(out, pt)
	}
	return out, rows.Err()
}

func tableFingerprint(ctx context.Context, conn *pgx.Conn, tbl pubTable) (int64, string, error) {
	cols := make([]string, len(tbl.Columns))
	for i, c := range tbl.Columns {
		cols[i] = "t." + pgx.Identifier{c}.Sanitize()
	}
	q := fmt.Sprintf(
		`SELECT count(*)::bigint, coalesce(sum(hashtext(ROW(%s)::text)::bigint), 0)::text FROM %s t`,
		strings.Join(cols, ", "),
		pgx.Identifier{tbl.Schema, tbl.Table}.Sanitize(),
	)
	var count int64
	var hash string
	if err := conn.QueryRow(ctx, q).Scan(&count, &hash); err != nil {
		return 0, "", err
	}
	return count, hash, nil
}

func parseTableFilter(flagVal string) map[string]bool {
	out := map[string]bool{}
	for _, part := range strings.Split(flagVal, ",") {
		p := strings.TrimSpace(part)
		if p != "" {
			out[p] = true
		}
	}
	return out
}

func equalStrings(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// ---------------------------------------------------------------------------
// Subcommand: sequences
// ---------------------------------------------------------------------------

type seqInfo struct {
	Schema    string
	Name      string
	LastValue int64
	IsCalled  bool
}

type seqOwner struct {
	Schema string
	Table  string
	Column string
}

func cmdSequences(ctx context.Context, cfg config, out io.Writer) error {
	live, err := connectLive(ctx, cfg.liveURL, cfg.stmtTimeout)
	if err != nil {
		return err
	}
	defer live.Close(ctx)

	target, err := connectTarget(ctx, cfg.targetURL, cfg.stmtTimeout)
	if err != nil {
		return err
	}
	defer target.Close(ctx)

	return runSequences(ctx, live, target, cfg.schema, cfg.stmtTimeout, out)
}

func runSequences(ctx context.Context, live, target *pgx.Conn, schema string, stmtTimeout time.Duration, out io.Writer) error {
	if err := setStatementTimeout(ctx, live, stmtTimeout); err != nil {
		return err
	}
	rows, err := live.Query(ctx, `
		SELECT schemaname, sequencename, coalesce(last_value, 1)::bigint, last_value IS NOT NULL
		  FROM pg_sequences
		 WHERE schemaname = $1
		 ORDER BY sequencename`, schema)
	if err != nil {
		return fmt.Errorf("read live sequences: %w", err)
	}
	seqs, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (seqInfo, error) {
		var s seqInfo
		return s, r.Scan(&s.Schema, &s.Name, &s.LastValue, &s.IsCalled)
	})
	if err != nil {
		return err
	}
	if len(seqs) == 0 {
		fmt.Fprintf(out, "no sequences found in schema %q on live\n", schema)
		return nil
	}

	tw := tabwriter.NewWriter(out, 0, 4, 2, ' ', 0)
	fmt.Fprintln(tw, "SEQUENCE\tLIVE_LAST\tSET_TO\tNEXT_WOULD_BE\tOWNER_MAX\tSTATUS")

	for _, s := range seqs {
		if err := setStatementTimeout(ctx, target, stmtTimeout); err != nil {
			return err
		}
		fq := s.Schema + "." + s.Name
		setTo := s.LastValue + sequenceMargin

		var prevTarget int64
		if err := target.QueryRow(ctx, `SELECT setval($1, $2, true)`, fq, setTo).Scan(&prevTarget); err != nil {
			return fmt.Errorf("setval(%s, %d): %w", fq, setTo, err)
		}

		// Compute what nextval() would return without advancing the sequence.
		var curLast, inc int64
		if err := target.QueryRow(ctx, `
			SELECT coalesce(last_value, 0)::bigint, increment_by::bigint
			  FROM pg_sequences
			 WHERE schemaname = $1 AND sequencename = $2`, s.Schema, s.Name).
			Scan(&curLast, &inc); err != nil {
			return fmt.Errorf("inspect target sequence %s: %w", fq, err)
		}
		nextWouldBe := curLast + inc

		owner, hasOwner, err := findSequenceOwner(ctx, target, s.Schema, s.Name)
		if err != nil {
			return fmt.Errorf("find owner of %s: %w", fq, err)
		}
		ownerMaxText := "-"
		if hasOwner {
			q := fmt.Sprintf(`SELECT coalesce(max(%s), 0)::bigint FROM %s`,
				pgx.Identifier{owner.Column}.Sanitize(),
				pgx.Identifier{owner.Schema, owner.Table}.Sanitize())
			var ownerMax int64
			if err := target.QueryRow(ctx, q).Scan(&ownerMax); err != nil {
				return fmt.Errorf("max(%s.%s.%s): %w", owner.Schema, owner.Table, owner.Column, err)
			}
			ownerMaxText = fmt.Sprintf("%d", ownerMax)
			if nextWouldBe <= ownerMax {
				fmt.Fprintf(tw, "%s\t%d\t%d\t%d\t%s\tFAIL\n", fq, s.LastValue, setTo, nextWouldBe, ownerMaxText)
				_ = tw.Flush()
				return fmt.Errorf("sequence %s next value %d does not exceed max(%s.%s.%s)=%d",
					fq, nextWouldBe, owner.Schema, owner.Table, owner.Column, ownerMax)
			}
		}
		fmt.Fprintf(tw, "%s\t%d\t%d\t%d\t%s\tOK\n", fq, s.LastValue, setTo, nextWouldBe, ownerMaxText)
		_ = tw.Flush()
	}
	return nil
}

func findSequenceOwner(ctx context.Context, conn *pgx.Conn, schema, seqName string) (seqOwner, bool, error) {
	var o seqOwner
	err := conn.QueryRow(ctx, `
		SELECT n.nspname, c.relname, a.attname
		  FROM pg_class seq
		  JOIN pg_namespace sn ON sn.oid = seq.relnamespace
		  JOIN pg_depend d ON d.objid = seq.oid AND d.deptype IN ('a', 'i')
		  JOIN pg_class c ON c.oid = d.refobjid
		  JOIN pg_namespace n ON n.oid = c.relnamespace
		  JOIN pg_attribute a ON a.attrelid = c.oid AND a.attnum = d.refobjsubid
		 WHERE sn.nspname = $1 AND seq.relname = $2 AND seq.relkind = 'S'
		 LIMIT 1`, schema, seqName).
		Scan(&o.Schema, &o.Table, &o.Column)
	if errors.Is(err, pgx.ErrNoRows) {
		return o, false, nil
	}
	return o, err == nil, err
}

// ---------------------------------------------------------------------------
// Subcommand: single-writer
// ---------------------------------------------------------------------------

func cmdSingleWriter(ctx context.Context, cfg config, out io.Writer) error {
	if err := checkSingleWriterGuards(cfg); err != nil {
		return err
	}
	target, err := connectTarget(ctx, cfg.targetURL, cfg.stmtTimeout)
	if err != nil {
		return err
	}
	defer target.Close(ctx)

	return runSingleWriter(ctx, target, cfg, out, func(ctx context.Context, stmt string) error {
		_, err := target.Exec(ctx, stmt)
		return err
	})
}

func checkSingleWriterGuards(cfg config) error {
	if !cfg.yes {
		return fmt.Errorf("refusing to drop subscription %q without -yes", cfg.subName)
	}
	if strings.TrimSpace(cfg.statePath) == "" {
		return fmt.Errorf("refusing to drop subscription %q without -state file", cfg.subName)
	}
	if _, err := os.Stat(cfg.statePath); err != nil {
		return fmt.Errorf("refusing to drop subscription %q: state file %s not found (run validate first)", cfg.subName, cfg.statePath)
	}
	st, err := loadState(cfg.statePath)
	if err != nil {
		return err
	}
	if !st.ValidatePassed || !allTablesValidatedOK(st) {
		return fmt.Errorf("refusing to drop subscription %q: validate has not passed for all published tables in %s", cfg.subName, cfg.statePath)
	}
	return nil
}

func singleWriterSQL(subName string) []string {
	id := pgx.Identifier{subName}.Sanitize()
	return []string{
		fmt.Sprintf("ALTER SUBSCRIPTION %s DISABLE", id),
		fmt.Sprintf("ALTER SUBSCRIPTION %s SET (slot_name = NONE)", id),
		fmt.Sprintf("DROP SUBSCRIPTION %s", id),
	}
}

func runSingleWriter(
	ctx context.Context,
	target *pgx.Conn,
	cfg config,
	out io.Writer,
	execDDL func(ctx context.Context, stmt string) error,
) error {
	if err := checkSingleWriterGuards(cfg); err != nil {
		return err
	}
	if target != nil {
		var exists bool
		if err := target.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM pg_subscription WHERE subname = $1)`, cfg.subName).Scan(&exists); err != nil {
			return fmt.Errorf("check pg_subscription: %w", err)
		}
		if !exists {
			return fmt.Errorf("subscription %q not found on target", cfg.subName)
		}
	}
	for _, stmt := range singleWriterSQL(cfg.subName) {
		fmt.Fprintln(out, "exec:", stmt)
		if err := execDDL(ctx, stmt); err != nil {
			return fmt.Errorf("%s: %w", stmt, err)
		}
	}
	st, err := loadState(cfg.statePath)
	if err == nil {
		st.SingleWriterDone = true
		now := time.Now().UTC()
		st.SingleWriterAt = &now
		_ = saveState(cfg.statePath, st)
	}
	fmt.Fprintf(out, "single-writer complete: subscription %q disabled and dropped\n", cfg.subName)
	return nil
}
