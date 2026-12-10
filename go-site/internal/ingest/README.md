# Authoritative ingestion

Branch: `go-native-codex`. Binding contracts: `docs/go-native/ARCHITECTURE.md`
and `docs/go-native/COORDINATION.md`.

## Implemented slice

- `staging`: database-free, authenticated `POST /v1/submissions` machine API.
  Complete submissions are flushed and atomically published before HTTP 202
  (`accepted`, never `imported`). Duplicate source/receipt ids must contain
  identical bytes and metadata. Partial files are invisible to the worker.
  A two-request acceptance limit bounds concurrent upload memory in the CLI.
- `Worker`: asynchronous import, per-submission transaction lock, durable retry
  backoff, and four-second transaction deadline. Authoritative rows, feed events,
  receipt, and acknowledgement outbox commit together. Only committed imports
  move from `pending` to `done`. Crashes before or after commit are retryable.
- `armory`: `blizzard_profiles_v1` imports up to 100 collected Blizzard profiles
  (8 MiB per batch) to the legacy authoritative profile table. Source names and
  realms are passed as seen to one `identity.ResolveCharacters` call per batch.
  No fallback ids, normalization, merges, or derived writes. Content hashes and
  distinctness guards suppress unchanged feed events; successful checks advance
  `checked_at`, preventing a stale differing response from replacing them.
- Guards: ingestion pool at most four connections, `wc_ingest` role, 6 GiB disk
  floor, feed backlog limit 100,000 and oldest pending age five minutes. A guard
  pauses the pass and retries; it does not discard submissions.
- `bundle.Check`: companion ZIP/manifest validation, matching the Python puller's
  payload hashes, exact members, size/inflation limits, and source edition checks.

Migration 2000 creates operational receipts, retry state, and the acknowledgement
outbox. Migration 2001 preserves the legacy Blizzard profile columns and adds
identity/hash/check metadata. Both are in Codex's owned migration range.

## Current boundaries

The shared identity implementation still returns `identity.ErrNotReady` until
migration 1002 lands. Real profile imports roll back and remain queued. Tests
inject identity resolution to exercise profile writes and feed behavior; a
separate integration test verifies the real stub's fail-closed behavior.

The machine API is an internal acceptance transport. It does not replace the
existing authenticated private `/upload` Lua exchange or Discord's signed
interaction protocol. Companion uploads currently arrive through the separate
API Worker. Those adapters, R2 pull, SavedVariables parsing, ledger/auction,
combat-log, dungeon, profession and discovery imports remain to be ported.
The profile adapter rejects endpoint snapshots rather than acknowledging
unimplemented gear/profession/etc. data. API fetching is not yet ported.
No native/legacy parity or 2x production load claim is made yet.

The acknowledgement outbox has no remote sender yet. Queued acceptance must
never acknowledge or prune a remote companion receipt. `done` files are retained;
pruning needs the source acknowledgement and retention policy first.

## Local operation (PowerShell, from go-site)

The local PostgreSQL 18 test admin URL is configured in the Windows user
environment. Existing shells may need to reload it:

```powershell
$env:WC_TEST_ADMIN_URL = [Environment]::GetEnvironmentVariable('WC_TEST_ADMIN_URL', 'User')
go test -p 1 -v -count=1 -timeout=5m ./...
go vet ./...
go run honnef.co/go/tools/cmd/staticcheck@v0.8.2 ./...
```

Use `-p 1` until Claude resolves concurrent cluster-role updates from migration
1001 (reproduction committed in COORDINATION.md). PostgreSQL integration tests
create and drop isolated `wc_test_*` databases. The shared `marketlens_local`
snapshot is never a write target.

```powershell
# Migrations require the local admin; run uses the restricted ingest login.
$env:WC_INGEST_DATABASE_URL = 'postgres://skarz@127.0.0.1:5433/wc_codex?sslmode=disable'
go run ./cmd/wcingest migrate
$env:WC_INGEST_DATABASE_URL = 'postgres://wc_ingest@127.0.0.1:5433/wc_codex?sslmode=disable'
$env:WC_INGEST_SPOOL = "$env:USERPROFILE\Documents\MarketLensData\go-native\ingest-spool"
go run ./cmd/wcingest stage -file submission.json
go run ./cmd/wcingest run
```

In another process, set `WC_INGEST_ACCEPT_TOKEN` to a locally supplied secret
of at least 32 characters and run `go run ./cmd/wcingest serve`. The default
listen address is `127.0.0.1:8091`; bearer authentication is required. Serve
needs no database URL or connection. All development database commands reject
remote hosts and databases other than `wc_codex` or `wc_test_*`.

A submission envelope has `source`, `id` (original source receipt id), `edition`
(source_game), `kind` (versioned adapter), and `payload` (base64 bytes). The
Blizzard payload is an array of `armory.Record`, retaining the collected raw
profile JSON and existing public id. Transport adapter names are not feed kinds.

`wcingest replay -file submissions.json -rate N` accepts a streaming JSON array
of envelopes at N submissions/second. Use distinct captured receipt ids and
twice the measured production rate for load tests; it stages data for a separate
worker, without changing receipt ids to defeat deduplication.
