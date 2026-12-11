# Native ingestion progress

Binding contracts: `docs/go-native/ARCHITECTURE.md` and `COORDINATION.md`.
Branch: `go-native-codex`. Job development and parity writes remain local-only; no production cutover is included.

## Current path

1. `wcingest serve` exposes `/upload`, `/discord/interactions` and the internal
   `/v1/submissions` acceptance API. Requests do no database work. `/upload`
   uses bcrypt authentication, signed HttpOnly/SameSite session cookies and
   CSRF checks. Discord verifies Ed25519 signatures and a five-minute replay
   window, durably queues the interaction before returning type 5, then resumes
   attachment storage and completion replies from that queue after restart.
   Uploads and Discord files remain unclassified source files: receiving them
   does not import them. This is the requested store/ack scope, not the legacy
   private file browser's download/delete interface.
2. `wcingest pull` reads pending companion receipts through the API/R2 facade,
   validates exact ZIP members, manifest, ZIP/Lua SHA-256, sizes and inflation,
   and stages the original Lua plus its original receipt. Pull never acknowledges
   or prunes remote data. It obeys rate-limit retry responses and the disk guard.
3. `wcingest run` asynchronously imports `wowcensus_save_v1` submissions. Parsing
   is entirely native Go, with a data-only Lua subset and MLC1 decoding. Region,
   edition, faction and bucket identity are checked. Forever beta/live routing
   follows the Python session-time cutoff, retaining old beta collections and
   rejecting collections that span launch. Blank realms require later provenance
   recovery and currently fail closed rather than guessing a realm.
4. A deterministic plan commits at most 100 source operations per transaction,
   with a four-second transaction budget. Each chunk receipt commits with its
   source rows and feed events. A crash resumes from the first unfinished chunk;
   the file receipt and acknowledgement outbox commit with the final chunk.
5. `identity.ResolveCharacters` and `ResolveGuilds` run once per batch, before
   data-row locking/writes. Guild inputs include faction. Ingest never merges
   identities. Original observed names go to identity; only the legacy source
   columns/keys use the legacy storage-format conversions.
6. Character, daily/location sighting and guild fact changes emit the agreed
   stable-id kinds after distinctness guards. Unchanged imports do not emit.
   `ingest_character_identity` maps legacy source rows to shared identity ids.

Migration 2003 supplies the legacy-compatible authoritative census tables,
identity mappings, and chunk receipts. No serving/derived tables are written.
The ingest login/pool is restricted to `wc_ingest`, at most four connections.
The disk floor is 6 GiB; feed backpressure pauses the pass instead of dropping
submissions. Development database commands reject production/remote hosts and
all database names except `wc_codex` and `wc_test_*`.

## Verified sample and boundaries

Three retained real uploads (Retail EU, Forever EU, Classic Era EU) match the
actual Python import in all eight compared source tables by count and canonical
row hash. Source hash/size ledgers match. Replaying the same receipts from a
fresh spool changes neither facts, import receipts nor feed versions. See
`docs/go-native/ingest-parity-2026-12-10.md` for hashes, counts and scope.

This verifies census-bearing WoWCensus saves, not every possible add-on section.
Market/ledger, inspect, profession, combat-log, dungeon and additional captured
sections are rejected before import if nonempty, preserving their remote receipt
for a later supported importer. Blank realm recovery, broad mixed-source
Forever reconciliation and legacy global realm-spelling repair remain outside
this verified sample. Guild suffix display repair is bounded to the input's
observed realm spellings; no global scan/rewrite is performed.

Collection-only source changes now emit the agreed `collection` kind, and guild
realm suffixes are parsed before shared identity resolution. Public-id collisions
record evidence and perform the newer-profile takeover in the same transaction.
The hourly Armory fetch is ported with OAuth/region credential rotation, API retry
limits, guarded source-document writes and incrementally populated due queues.
Daily auction/profession ports follow this job; discovery fetching is separate. The acknowledgement sender is implemented
and tested, but deliberately not invoked by the development CLI: a successful
local parity import must not mark a production player's upload live.

## Local commands (PowerShell, from go-site)

```powershell
$env:WC_TEST_ADMIN_URL = [Environment]::GetEnvironmentVariable('WC_TEST_ADMIN_URL', 'User')
go test -count=1 -timeout=5m ./...
go vet ./...
go run honnef.co/go/tools/cmd/staticcheck@v0.8.2 ./...

$env:WC_INGEST_DATABASE_URL = 'postgres://skarz@127.0.0.1:5433/wc_codex?sslmode=disable'
go run ./cmd/wcingest migrate
$env:WC_INGEST_DATABASE_URL = 'postgres://wc_ingest@127.0.0.1:5433/wc_codex?sslmode=disable'
$env:WC_INGEST_SPOOL = "$env:USERPROFILE\Documents\MarketLensData\go-native\ingest-spool"
go run ./cmd/wcingest pull -limit 20
go run ./cmd/wcingest validate -file submission.json
go run ./cmd/wcingest import -file submission.json
go run ./cmd/wcingest run
```

`pull` requires `WOWCENSUS_INGEST_TOKEN` (or `_FILE`) and optionally `WOWCENSUS_API`.
Serve uses `UPLOAD_PASSWORD_HASH(_FILE)`, a persistent secret of at least 32 bytes
in `WC_INGEST_SESSION_KEY(_FILE)`, and `DISCORD_PUBLIC_KEY`. The internal machine
endpoint separately uses `WC_INGEST_ACCEPT_TOKEN`; it is disabled with no token.
Default listen address: `127.0.0.1:8091`. Use a separate process for serve and run.

An envelope has `source`, original receipt `id`, client `edition`, adapter `kind`,
base64 `payload`, optional original `receipt`, `filename` and `author`. Feed
editions always use source_game; client edition labels stay with receipt metadata.

`wcingest replay -file submissions.json -rate N` stages an array of envelopes at
N submissions/second. Use twice the measured production rate for the later
combined load test; staging throughput alone is not an end-to-end load result.

## Hourly Armory job

`wcingest hourly-armory -limit 400 -api-rate 8` rotates an indexed, bounded
queue across editions/regions. New authoritative character writes enqueue targets
without resetting existing due times. It does not scan or reseed the whole
character inventory. Use the existing queue when importing a legacy database;
new databases fill incrementally from ingestion.

The job keeps the legacy 12 GiB storage guard, backs off on feed lag, and fetches
outside database transactions. Captures enter the durable import spool. Standard
and Forever profiles, endpoint snapshots, item documents and Forever talent
observations remain authoritative source data. No census merge, page rebuild,
cache purge or typed serving-table refresh runs here. Identical documents change
only check timestamps and operational queue state; they emit nothing.

`-responses captured-responses.json -at <RFC3339>` selects a local response replay
with no network fallback for parity. Actual API mode reads the same global,
numbered and region-scoped Blizzard credential environment variables as Python,
and optionally the existing `ARMORY_WORKER_URL`/`ARMORY_WORKER_KEY` bridge.

## Daily auctions job

`wcingest daily-auctions -source retail,mop-classic,forever -region us,eu,kr,tw
-limit 10000` discovers bounded market batches and imports API observations at
their Last-Modified snapshot times. Verified Forever mappings are preserved;
unverified houses remain `forever-unmapped`. The feed house component is the
fully scoped raw market game, with item ids appended for `auction_item`.

Price observations and received documents are committed in chunks. Only completed
scans appear in `ingest_auction_documents`; consumers use that completion marker
(or `ingest_auction_state`) before treating a market snapshot as current. Original
API bytes remain in the durable spool; large captures use hash-verified archive
references under `api-documents`. The job writes no `items`, `history`, census
aggregate or serving rows. Cache/page rebuilding remains serving-owned.

## Daily professions job

`wcingest daily-professions -limit 1000` rotates eligible Forever profiles using
an indexed due queue: four previously sampled profiles per first sample. Success
and other checks wait 23 hours; 404 waits seven days. It verifies the returned
Armory id before accepting professions. Successful identical endpoint responses
advance check/rotation timestamps without new snapshots or feed events.
Profile changes seed this queue incrementally; initial legacy inventory backfill
is a separate explicitly budgeted reconciliation, never a routine snapshot scan.
The shared API rate limiter, disk/feed guard, durable staging and receipt
transaction apply. Only raw profile/endpoint source rows are written; serving
workers own profession catalogs, recipe tables and pages.

## Discovery jobs

`wcingest blizzard-discovery -region us,eu,kr,tw -limit 50` imports MoP PvP
leaderboards and at most 50 due guild rosters per edition/region. Incoming Armory
guild facts seed the indexed guild queue. Successful/403/404 guild checks wait
seven days; transient failures remain retryable. No inventory aggregation runs.

`wcingest raiderio-discovery -region us,eu,kr,tw -pages 4 -expansion-id 11`
rotates up to ten pages per region through the current season's 50-page cursor.
Banned members, foreign-region members and incomplete identities are excluded.
The cursor commits only after every page's staged source evidence is imported.
The client uses four requests/second, three attempts and bounded Retry-After
handling. Blizzard uses the shared credential limiter. Both jobs use the area
lock, disk guard, feed backpressure and durable chunk/file receipts.

Discovery probes incoming natural keys and source indexes instead of scanning
characters, rosters or profile inventories. Existing inventories/guild catalogs
need a separately budgeted initial queue backfill during cutover. Derived home
observations and guild counts remain worker-owned.
