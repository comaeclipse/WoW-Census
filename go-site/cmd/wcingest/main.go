// wcingest accepts submissions without a database and imports them asynchronously.
// This development binary deliberately permits database connections only to
// local wc_codex / throwaway wc_test_* databases, never the shared snapshot.
package main

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"wowcensus.io/go-site/db"
	"wowcensus.io/go-site/internal/ingest"
	"wowcensus.io/go-site/internal/ingest/armory"
	"wowcensus.io/go-site/internal/ingest/auctionator"
	"wowcensus.io/go-site/internal/ingest/auctions"
	"wowcensus.io/go-site/internal/ingest/blizzard"
	"wowcensus.io/go-site/internal/ingest/classicplus"
	"wowcensus.io/go-site/internal/ingest/combatlog"
	"wowcensus.io/go-site/internal/ingest/companion"
	"wowcensus.io/go-site/internal/ingest/discovery"
	"wowcensus.io/go-site/internal/ingest/dungeoncatalog"
	"wowcensus.io/go-site/internal/ingest/dungeons"
	"wowcensus.io/go-site/internal/ingest/foreverpulse"
	"wowcensus.io/go-site/internal/ingest/inspects"
	"wowcensus.io/go-site/internal/ingest/jobs"
	"wowcensus.io/go-site/internal/ingest/ledger"
	"wowcensus.io/go-site/internal/ingest/raiderio"
	"wowcensus.io/go-site/internal/ingest/receive"
	"wowcensus.io/go-site/internal/ingest/routing"
	"wowcensus.io/go-site/internal/ingest/staging"
	"wowcensus.io/go-site/internal/ingest/tw"
	"wowcensus.io/go-site/internal/telemetry"
	"wowcensus.io/go-site/internal/worker/sched"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := run(ctx, os.Args[1:]); err != nil && !errors.Is(err, context.Canceled) {
		log.Fatal(err)
	}
}

func run(ctx context.Context, args []string) error {
	if len(args) == 0 {
		return fmt.Errorf("usage: wcingest serve|stage|pull|validate|import|run|migrate|replay [flags]")
	}
	flags := flag.NewFlagSet(args[0], flag.ContinueOnError)
	root := flags.String("spool", os.Getenv("WC_INGEST_SPOOL"), "durable local submission directory (required)")
	listen := flags.String("listen", "127.0.0.1:8091", "acceptance API address")
	file := flags.String("file", "", "submission JSON file; replay accepts a JSON array")
	rate := flags.Float64("rate", 1, "replay submissions per second; set to twice measured production rate")
	auctionLimit := flags.Int("auction-limit", 10000, "scheduled markets per edition/region (1..10000)")
	professionLimit := flags.Int("professions-limit", 1000, "scheduled profession batch (1..1000)")
	discoveryLimit := flags.Int("discovery-limit", 50, "scheduled guild batch per region (1..100)")
	hourlyLimit := flags.Int("hourly-limit", 400, "scheduled hourly Armory batch (1..1000)")
	limit := flags.Int("limit", 20, "maximum companion receipts to pull (1..200)")
	responses := flags.String("responses", "", "local API response replay JSON; missing resources fail without network")
	at := flags.String("at", "", "fixed capture timestamp for local API parity replay (RFC3339)")
	rateAPI := flags.Float64("api-rate", 8, "Blizzard requests per second per credential")
	sources := flags.String("source", "retail,mop-classic,forever", "comma-separated auction editions")
	pages := flags.Int("pages", 4, "Raider.IO pages per region (1..10)")
	expansion := flags.Int("expansion-id", 11, "Raider.IO expansion id")
	inputEdition := flags.String("edition", "", "source client/edition for stage-file")
	inputKind := flags.String("kind", "auto", "versioned adapter for stage-file, or auto")
	inputRegion := flags.String("input-region", "", "explicit region provenance for offline source files")
	accountID := flags.String("account-id", "", "original source account id for offline addon files")
	uploadTime := flags.String("uploaded-at", "", "original manifest upload timestamp")
	regions := flags.String("region", "us,eu,kr,tw", "comma-separated API regions")
	if err := flags.Parse(args[1:]); err != nil {
		return err
	}
	if args[0] == "run" && (*hourlyLimit < 1 || *hourlyLimit > 1000 || *professionLimit < 1 || *professionLimit > 1000 || *auctionLimit < 1 || *auctionLimit > 10000 || *discoveryLimit < 1 || *discoveryLimit > 100) {
		return fmt.Errorf("scheduled job limits are outside their documented budgets")
	}
	if args[0] == "migrate" {
		dsn, err := localDSN()
		if err != nil {
			return err
		}
		conn, err := pgx.Connect(ctx, dsn)
		if err != nil {
			return err
		}
		defer conn.Close(ctx)
		return db.Migrate(ctx, conn, log.Printf)
	}
	s, err := staging.Open(*root)
	if err != nil {
		return err
	}
	switch args[0] {
	case "stage-file":
		if *file == "" || *inputEdition == "" {
			return fmt.Errorf("stage-file requires -file and -edition")
		}
		if err := ingest.CheckDisk(s.Root); err != nil {
			return err
		}
		f, err := os.Open(*file)
		if err != nil {
			return err
		}
		defer f.Close()
		raw, err := io.ReadAll(io.LimitReader(f, staging.MaxPayload+1))
		if err != nil {
			return err
		}
		kind := *inputKind
		if kind == "auto" {
			kind, err = classify(raw, filepath.Base(*file))
			if err != nil {
				return err
			}
		}
		in := staging.Submission{Source: "offline", ID: staging.Hash(raw) + ":" + *inputEdition + ":" + kind, Edition: *inputEdition, Kind: kind, Filename: filepath.Base(*file), Payload: raw, Region: *inputRegion, AccountID: *accountID}
		if *uploadTime != "" {
			in.UploadedAt, err = time.Parse(time.RFC3339Nano, *uploadTime)
			if err != nil {
				return err
			}
		}
		contextKey, _ := json.Marshal([]string{staging.Hash(raw), in.Edition, in.Kind, in.Region, in.AccountID, in.UploadedAt.Format(time.RFC3339Nano)})
		in.ID = staging.Hash(contextKey)
		key, err := s.Put(in)
		if err != nil {
			return err
		}
		fmt.Println(key)
		return nil
	case "validate":
		if *file == "" {
			return fmt.Errorf("-file is required")
		}
		f, err := os.Open(*file)
		if err != nil {
			return err
		}
		defer f.Close()
		var in staging.Submission
		d := json.NewDecoder(io.LimitReader(f, staging.MaxEnvelope+1))
		d.DisallowUnknownFields()
		if err = d.Decode(&in); err != nil {
			return err
		}
		if err = d.Decode(new(any)); err != io.EOF {
			return fmt.Errorf("trailing submission data")
		}
		if err = in.Validate(); err != nil {
			return err
		}
		if in.Kind != companion.Kind {
			return fmt.Errorf("validate requires a companion save")
		}
		plan, err := companion.Prepare(ctx, in)
		if err != nil {
			return err
		}
		log.Printf("validated %s: %d bytes, %d bounded chunks", in.ID, len(in.Payload), len(plan))
		return nil
	case "pull":
		api := os.Getenv("WOWCENSUS_API")
		if api == "" {
			api = "https://api.wowcensus.io"
		}
		client := companion.Client{API: api, Token: config("WOWCENSUS_INGEST_TOKEN"), Guard: func() error { return ingest.CheckDisk(s.Root) }}
		keys, err := client.Pull(ctx, s, *limit)
		for _, key := range keys {
			log.Printf("pulled and verified %s; remote receipt remains pending", key)
		}
		return err
	case "serve":
		token := os.Getenv("WC_INGEST_ACCEPT_TOKEN")
		if token != "" && len(token) < 32 {
			return fmt.Errorf("WC_INGEST_ACCEPT_TOKEN must have at least 32 characters")
		}
		manual, err := staging.Open(s.Root + "/manual")
		if err != nil {
			return err
		}
		events, err := staging.Open(s.Root + "/discord-events")
		if err != nil {
			return err
		}
		pub, err := hex.DecodeString(os.Getenv("DISCORD_PUBLIC_KEY"))
		if err != nil {
			return fmt.Errorf("invalid Discord public key")
		}
		receiver := &receive.Server{Files: manual, Events: events, PasswordHash: config("UPLOAD_PASSWORD_HASH"), SessionKey: []byte(config("WC_INGEST_SESSION_KEY")), DiscordPublicKey: pub, Slots: make(chan struct{}, 2), Guard: func() error { return ingest.CheckDisk(s.Root) }}
		mux := http.NewServeMux()
		mux.Handle("/v1/submissions", staging.Handler{Spool: s, Token: token, Slots: make(chan struct{}, 2), Guard: receiver.Guard})
		mux.Handle("/upload", receiver)
		mux.Handle("/upload/", receiver)
		mux.Handle("/discord/interactions", receiver)
		go func() {
			for ctx.Err() == nil {
				if err := receiver.DrainDiscord(ctx); err != nil && ctx.Err() == nil {
					log.Printf("Discord queue retained: %v", err)
				}
				timer := time.NewTimer(time.Second)
				select {
				case <-ctx.Done():
					timer.Stop()
					return
				case <-timer.C:
				}
			}
		}()
		server := &http.Server{Addr: *listen, Handler: mux, ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 60 * time.Second, WriteTimeout: 60 * time.Second, IdleTimeout: 60 * time.Second, MaxHeaderBytes: 16 << 10}
		ended := make(chan error, 1)
		go func() { ended <- server.ListenAndServe() }()
		select {
		case err := <-ended:
			return err
		case <-ctx.Done():
			shutdown, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			return server.Shutdown(shutdown)
		}
	case "stage", "replay":
		if *file == "" {
			return fmt.Errorf("-file is required")
		}
		f, err := os.Open(*file)
		if err != nil {
			return err
		}
		defer f.Close()
		d := json.NewDecoder(f)
		d.DisallowUnknownFields()
		put := func(in staging.Submission) error {
			if err := ingest.CheckDisk(s.Root); err != nil {
				return err
			}
			key, err := s.Put(in)
			if err == nil {
				log.Printf("accepted %s (not yet imported)", key)
			}
			return err
		}
		if args[0] == "stage" {
			var in staging.Submission
			if err = d.Decode(&in); err != nil {
				return err
			}
			if err = d.Decode(new(any)); err != io.EOF {
				return fmt.Errorf("trailing submission data")
			}
			return put(in)
		}
		if *rate <= 0 || *rate > 10000 {
			return fmt.Errorf("-rate must be in (0,10000]")
		}
		tok, err := d.Token()
		if err != nil || tok != json.Delim('[') {
			return fmt.Errorf("replay requires an array of submission envelopes")
		}
		ticker := time.NewTicker(time.Duration(float64(time.Second) / *rate))
		defer ticker.Stop()
		for d.More() {
			var in staging.Submission
			if err = d.Decode(&in); err != nil {
				return err
			}
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-ticker.C:
			}
			if err = put(in); err != nil {
				return err
			}
		}
		if _, err = d.Token(); err != nil {
			return err
		}
		if err = d.Decode(new(any)); err != io.EOF {
			return fmt.Errorf("trailing replay data")
		}
		return nil
	case "run", "import", "hourly-armory", "daily-auctions", "daily-professions", "blizzard-discovery", "raiderio-discovery":
		dsn, err := localDSN()
		if err != nil {
			return err
		}
		cfg, err := pgxpool.ParseConfig(dsn)
		if err != nil {
			return err
		}
		cfg.MaxConns = 4
		cfg.MinConns = 0
		cfg.ConnConfig.RuntimeParams["statement_timeout"] = "30s"
		// Ingest waits longer for locks than any background role (worker 2 s,
		// maintenance 5 s): background work gives up first (checklist rule 5).
		cfg.ConnConfig.RuntimeParams["lock_timeout"] = "5s"
		cfg.ConnConfig.RuntimeParams["idle_in_transaction_session_timeout"] = "30s"
		pool, err := pgxpool.NewWithConfig(ctx, cfg)
		if err != nil {
			return err
		}
		defer pool.Close()
		if err := telemetry.Start(ctx, func() any { return telemetry.Pool(pool) }); err != nil {
			return err
		}
		var role string
		if err = pool.QueryRow(ctx, `SELECT current_user`).Scan(&role); err != nil {
			return err
		}
		if role != "wc_ingest" {
			return fmt.Errorf("worker requires the wc_ingest role (migration 1001); got %s", role)
		}
		archive, err := staging.Open(s.Root + "/api-documents")
		if err != nil {
			return err
		}
		w := &ingest.Worker{Pool: pool, Spool: s, Adapters: map[string]ingest.Prepare{armory.Kind: armory.Prepare, armory.ResponseKind: armory.PrepareResult}, Plans: map[string]ingest.PreparePlan{routing.Kind: routing.Prepared(pool), companion.Kind: companion.Prepared(pool), inspects.Kind: inspects.PrepareClient, ledger.Kind: ledger.Prepare, combatlog.Kind: combatlog.Prepare, classicplus.Kind: classicplus.Prepare, tw.Kind: tw.Prepare, auctionator.Kind: auctionator.Prepare, foreverpulse.VerifiedKind: foreverpulse.PrepareVerified, foreverpulse.WhoKind: foreverpulse.PrepareWho, dungeons.Kind: dungeons.Prepare, dungeoncatalog.Kind: dungeoncatalog.Prepare, dungeoncatalog.SaveKind: dungeoncatalog.PrepareSave, discovery.Kind: discovery.Prepare, auctions.CSVKind: auctions.PrepareCSV, auctions.Kind: auctions.WithArchive(archive)}, Logf: log.Printf}
		w.Guard = func(ctx context.Context) error {
			if _, err := pool.Exec(ctx, `SELECT marketlens_import.ingest_assert_single_writer()`); err != nil {
				return err
			}
			if err := ingest.CheckDisk(s.Root); err != nil {
				return err
			}
			return ingest.Backpressure(ctx, pool)
		}
		if args[0] == "hourly-armory" || args[0] == "daily-auctions" || args[0] == "daily-professions" || args[0] == "blizzard-discovery" || args[0] == "raiderio-discovery" {
			var api jobs.API
			if *responses != "" {
				b, err := os.ReadFile(*responses)
				if err != nil {
					return err
				}
				var replay jobs.ReplayAPI
				if err = json.Unmarshal(b, &replay); err != nil {
					return err
				}
				api = replay
			} else if args[0] == "raiderio-discovery" {
				api = &raiderio.Client{Key: config("RAIDERIO_API_KEY")}
			} else {
				client, err := blizzard.New(blizzard.CredentialsFromEnv(), *rateAPI)
				if err != nil {
					return err
				}
				client.BridgeURL = config("ARMORY_WORKER_URL")
				client.BridgeKey = config("ARMORY_WORKER_KEY")
				api = client
			}
			runner := jobs.Runner{Worker: w, API: api, StoragePath: s.Root}
			if *at != "" {
				captured, err := time.Parse(time.RFC3339, *at)
				if err != nil {
					return err
				}
				runner.Now = func() time.Time { return captured }
			}
			jobCtx, cancel := context.WithTimeout(ctx, 45*time.Minute)
			defer cancel()
			return runner.Exclusive(jobCtx, func() error {
				if args[0] == "blizzard-discovery" {
					return runner.BlizzardDiscovery(jobCtx, strings.Split(*regions, ","), *limit)
				}
				if args[0] == "raiderio-discovery" {
					return runner.RaiderIODiscovery(jobCtx, strings.Split(*regions, ","), *pages, *expansion)
				}
				if args[0] == "daily-auctions" {
					return runner.Auctions(jobCtx, strings.Split(*sources, ","), strings.Split(*regions, ","), *limit)
				}
				if args[0] == "daily-professions" {
					return runner.Professions(jobCtx, *limit)
				}
				return runner.Hourly(jobCtx, *limit)
			})
		}
		if args[0] == "import" {
			if *file == "" {
				return fmt.Errorf("-file is required")
			}
			f, err := os.Open(*file)
			if err != nil {
				return err
			}
			defer f.Close()
			var in staging.Submission
			d := json.NewDecoder(io.LimitReader(f, staging.MaxEnvelope+1))
			d.DisallowUnknownFields()
			if err = d.Decode(&in); err != nil {
				return err
			}
			if err = d.Decode(new(any)); err != io.EOF {
				return fmt.Errorf("trailing submission data")
			}
			key, err := s.Put(in)
			if err != nil {
				return err
			}
			return w.Process(ctx, key)
		}
		lazyAPI := func(raider bool) func() (jobs.API, error) {
			return func() (jobs.API, error) {
				if *responses != "" {
					b, err := os.ReadFile(*responses)
					if err != nil {
						return nil, err
					}
					var replay jobs.ReplayAPI
					if err = json.Unmarshal(b, &replay); err != nil {
						return nil, err
					}
					return replay, nil
				}
				if raider {
					return &raiderio.Client{Key: config("RAIDERIO_API_KEY")}, nil
				}
				client, err := blizzard.New(blizzard.CredentialsFromEnv(), *rateAPI)
				if err != nil {
					return nil, err
				}
				client.BridgeURL = config("ARMORY_WORKER_URL")
				client.BridgeKey = config("ARMORY_WORKER_KEY")
				return client, nil
			}
		}
		schedule := jobs.Schedule{Worker: w, Blizzard: lazyAPI(false), RaiderIO: lazyAPI(true), StoragePath: s.Root, Limit: *limit, Regions: strings.Split(*regions, ","), Sources: strings.Split(*sources, ","), Pages: *pages, Expansion: *expansion}
		schedule.HourlyLimit = *hourlyLimit
		schedule.AuctionLimit = *auctionLimit
		schedule.ProfessionLimit = *professionLimit
		schedule.DiscoveryLimit = *discoveryLimit
		schedule.ManualSpool, err = staging.Open(s.Root + "/manual")
		if err != nil {
			return err
		}
		schedule.Companion = func() (*companion.Client, error) {
			api := config("WOWCENSUS_API")
			if api == "" {
				api = "https://api.wowcensus.io"
			}
			token := config("WOWCENSUS_INGEST_TOKEN")
			if token == "" {
				return nil, fmt.Errorf("WOWCENSUS_INGEST_TOKEN is required")
			}
			return &companion.Client{API: api, Token: token, Guard: func() error { return ingest.CheckDisk(s.Root) }}, nil
		}
		schedule.Cache = func() (*jobs.CacheRefresher, error) {
			return &jobs.CacheRefresher{Origin: config("WC_INGEST_CACHE_ORIGIN"), Host: "wowcensus.io", Zone: config("CF_ZONE_ID"), Token: config("CF_API_TOKEN")}, nil
		}
		schedule.RemoteAcknowledgements = config("WC_INGEST_REMOTE_ACK") == "true"
		if *at != "" {
			captured, err := time.Parse(time.RFC3339Nano, *at)
			if err != nil {
				return err
			}
			schedule.Now = func() time.Time { return captured }
		}
		dataPath := config("WC_DATA_PATH")
		if dataPath == "" {
			dataPath = s.Root
		}
		var volumes []sched.Volume
		if path := config("WC_VOLUME_PATH"); path != "" {
			gib, err := strconv.Atoi(config("WC_VOLUME_MIN_FREE_GIB"))
			if err != nil || gib <= 0 {
				gib = 5
			}
			volumes = []sched.Volume{{Path: path, MinFree: uint64(gib) << 30}}
		}
		scheduler := sched.Scheduler{Pool: pool, Areas: []string{"ingest", "fetch", "transport"}, Jobs: schedule.Jobs(), DiskPath: dataPath, MinFree: 12 << 30, Volumes: volumes, Logf: log.Printf}
		return scheduler.Run(ctx)
	default:
		return fmt.Errorf("unknown command %q", args[0])
	}
}

func config(name string) string {
	if v := os.Getenv(name); v != "" {
		return v
	}
	if path := os.Getenv(name + "_FILE"); path != "" {
		if b, err := os.ReadFile(path); err == nil {
			return strings.TrimSpace(string(b))
		}
	}
	return ""
}

func localDSN() (string, error) {
	dsn := os.Getenv("WC_INGEST_DATABASE_URL")
	u, err := url.Parse(dsn)
	if err != nil || u == nil || (u.Scheme != "postgres" && u.Scheme != "postgresql") {
		return "", fmt.Errorf("WC_INGEST_DATABASE_URL must be a PostgreSQL URL")
	}
	// WC_INGEST_TARGET=production names the authoritative database (the Go
	// server's marketlens, local socket or loopback) after cutover, or a trial
	// database. Without it only development databases are accepted.
	if os.Getenv("WC_INGEST_TARGET") == "production" {
		if strings.TrimPrefix(u.Path, "/") == "marketlens_local" {
			return "", fmt.Errorf("production ingest never targets marketlens_local")
		}
		return dsn, nil
	}
	switch u.Hostname() {
	case "127.0.0.1", "localhost", "::1":
	default:
		return "", fmt.Errorf("ingest development connections must be local")
	}
	name := strings.TrimPrefix(u.Path, "/")
	if name != "wc_codex" && !strings.HasPrefix(name, "wc_test_") {
		return "", fmt.Errorf("ingest development database must be wc_codex or wc_test_*, never marketlens_local")
	}
	for _, field := range []string{"host", "hostaddr", "port", "dbname", "service", "servicefile", "options"} {
		if u.Query().Has(field) {
			return "", fmt.Errorf("database URL cannot override %s via query parameters", field)
		}
	}
	return dsn, nil
}

func classify(raw []byte, filename string) (string, error) {
	text := string(raw)
	if strings.HasPrefix(filename, "WoWCombatLog") && strings.HasSuffix(filename, ".txt") {
		return combatlog.Kind, nil
	}
	for _, known := range []struct{ marker, kind string }{{"NameplateInspectDB", inspects.Kind}, {"ClassicPlus_Database", classicplus.Kind}, {"AuctionatorPrices", auctionator.Kind}, {"DungeonJournal", dungeons.Kind}, {"WoWCensusDB", companion.Kind}, {"JournalatorEntries", ledger.Kind}, {"JOURNALATOR_ARCHIVE", ledger.Kind}, {"TSMAccounting", ledger.Kind}, {"TradeSkillMasterDB", ledger.Kind}} {
		if strings.Contains(text, known.marker+" =") || strings.Contains(text, known.marker+"=") {
			return known.kind, nil
		}
	}
	if strings.Contains(text, `"forever_pulse_id"`) && strings.Contains(text, `"verified_at_utc"`) {
		return foreverpulse.VerifiedKind, nil
	}
	if strings.HasPrefix(strings.TrimSpace(text), "{") {
		var fields map[string]json.RawMessage
		if json.Unmarshal(raw, &fields) == nil && fields["raw"] != nil && fields["summary"] != nil && fields["csv"] != nil {
			return foreverpulse.WhoKind, nil
		}
	}
	return "", fmt.Errorf("unknown offline source format; select a supported -kind explicitly")
}
