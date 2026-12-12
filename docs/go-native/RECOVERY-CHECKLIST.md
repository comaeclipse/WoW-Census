# Architecture recovery: shared contract and acceptance checklist

**Binding for every coding agent** (Claude, Codex, Antigravity, Grok), together
with [ARCHITECTURE.md](ARCHITECTURE.md). One copy lives on `go-native`; agents
merge it into their branches and update it in the same commit as the work it
describes. Evidence for Codex's December 11 recovery is in
[../architecture-recovery-2026-12-11.md](../architecture-recovery-2026-12-11.md).

**Objective:** a change-driven Go/PostgreSQL system that runs comfortably on
the existing 2 vCPU / 4 GB / 77 GB Go server (107.170.47.7).

**Rule:** query-level speedups never count as completing an item below. An
item is done only when the routine recomputation is gone and its replacement
has passed parity and the production observation listed for it.

## 1. Rules every change follows

1. **No routine full work.** No timer recomputes a whole table, window or
   collection when nothing relevant changed. Rows are written only where they
   differ (`IS DISTINCT FROM`). No serving-table DELETE-all / INSERT-all.
2. **Change capture is append-only or keyed.** Writers append to a log
   (`wc.serve_fresh_change`, `wc.job_input_event`) or upsert a keyed feed row
   (`wc.feed_pending`). Never a shared counter row updated by every import
   transaction: that is what blocked ingest on `wc.activity_tracked`.
3. **Consumers are state-based.** Recompute the changed key from current
   state by index, compare with what is stored, write the difference. Delete or
   ack only the change rows actually read; later commits stay queued.
4. **Bounded everything.** Every job has a row budget per transaction and a
   time budget per run. No unbounded queue, cache, transaction or goroutine
   pool. Transactions stay under 5 s. Bootstraps use bounded commits, a durable
   cursor/high-water mark and concurrent transactional change capture; they
   never require one long snapshot or locks writers need. Measure their disk
   footprint and reserve headroom before enabling them.
5. **Ingest first.** Background work never makes ingest wait: no long locks on
   source tables, lock order by key, worker `lock_timeout` ≤ ingest's.
6. **Disk safeguards stay.** The 12 GiB start / 6 GiB hard guards are never
   lowered or disabled to make room for avoidable work. No new hardware.
7. **Statistics stay exact.** Every replacement has a parity test against the
   old computation on randomized data, and a production comparison before the
   old path is removed. Intentional differences go in `stat-corrections.md`.
8. **Deploys are guarded.** Apply only reviewed migrations by version (never
   `wcworker migrate` on production while draft migrations exist), check the
   expected hash of the binary being replaced, keep the rollback binary, and
   record the new hash here.

## 2. Workstreams, owners and status

Status: `open` · `in progress (agent)` · `built` (tested locally) · `deployed`
· `accepted` (passed parity + production observation).

| # | Item | Owner | Status | Evidence / next |
|---|---|---|---|---|
| 1.1 | Exact rolling membership + contribution counters + indexed expiry (`internal/worker/rolling`, mig. 1032/1035) | Codex | in progress, not deployed | Compact identity payload implemented; 200k-identity storage fixture 128.57 B/identity vs. original 701.24. Indexed due contributions and bounded daily-bin retirement; source/deletion/provenance coverage and serving readiness remain gates |
| 1.2 | Incremental bootstrap of 1.1 under disk guard, no long locks | Codex | in progress | Durable bounded cursor built; measure full-state disk budget before production |
| 0.1 | **P0: free disk sits at 11.7–12.0 GiB, under the 12 GiB ingest start guard, so ingest jobs are refused (6 of 11 `ingest_submissions` runs in 30 min on 2026-12-12 03:30 UTC).** Not temp spill: `pgsql_tmp` empty. No reclaimable bloat in the big tables (reltuples match size). Legacy derived tables total < 1 GB. | Claude | open | Needs a decision: see §5 |
| 2.1 | `serve_page_fresh` → change log + per-key fold (mig. 3012) | Claude | built, deploy waiting on the 12 GiB start guard | `fresh_incremental_test.go` parity vs. full refresh, 12 random rounds; idle run writes 0 rows; full suite passes. Production read-only timing: 10 largest TBC Anniversary collections' zone rows in ~85 ms, no temp. Branch `claude/serving-incremental` `5e636148`; installer `go-site/deploy/install-serve-fresh.py` |
| 2.2 | `serve_pack_pages` → incremental talent/gear page rows | Claude | open | next after 2.1 |
| 2.3 | `serve_guild_roster_active` → affected-guild processing, rolling cutoff | Claude | open | |
| 2.4 | `census_seen_windows`, `census_realm_windows`, `home_activity_windows` → rolling engine (1.1) | Codex | open | blocked on 1.1 |
| 2.5 | `serve_item_wear_backfill` finishes and stops | Codex | in progress | |
| 2.6 | Guild roster rescans (`serve_roster_step`) → change-driven | Claude | open | with 2.3 |
| 2.7 | Collection definition reconciliation: separate consumer, indexed source-key cursors, skip timestamp/sample-only changes | Codex | in progress, local only | Draft migrations 1034/2041; component parity tests pass. Feed progress now distinguishes committed pages from final acknowledgements; production validation, migration rollback procedure and alias dependencies remain |
| 3 | Local Go companion ingestion on the PC: R2 download, parse, validate, normalize, dedup, bounded authenticated batches, durable receipts, resume | Codex | in progress | Preserve original hashes and transactional remote receipts; no raw-payload parsing on remote writer |
| 4 | Server-wide PG budget: pools, heavy-query semaphore, temp, txn duration, locks, worker throughput | Claude | open | ARCHITECTURE §6 table is the target; production still `max_connections=100` |
| 5.1 | Public-route audit: every uncached route indexed reads only | Codex (items), Claude (census, guild, Forever equipment) | in progress | `pg_stat_statements` top web statements |
| 5.2 | Restore item comparison fields; statistical completeness | Codex | open | Recovery doc: item handlers no longer fill the detailed model |
| 6 | Legacy tables, triggers, jobs, indexes: remove after replacement proven | Claude | open | `census_dirty` triggers removed (Codex); table (98 MB) has no writer or reader. Still firing with no Go reader: `record_home_guild_observation` (→ `homepage_guild_observations`, replaced by `wc.home_activity_stats`). `character_cleanup_*` triggers feed `character_cleanup_evidence` (588 MB, 1.1 M inserts since cutover) for `tools/character-cleanup.py` only; keep until that tool has a Go owner or is retired |

Claim an item by putting your name in **Owner** and `in progress` in one
commit on `go-native` before starting. Don't edit files of an item another
agent holds; ask in [COORDINATION.md](COORDINATION.md).

## 3. Acceptance tests (all required, none done yet)

| Test | Status |
|---|---|
| A1 Zero aggregate recomputation without relevant change or due expiry (job_run rows = 0, WAL/temp ≈ 0 over an idle hour) | open |
| A2 No routine full census rebuild in `wc.job` / timers | open |
| A3 No rewrite of unchanged rows (`n_tup_upd`/`n_tup_del` on serving tables track changes, not runs) | open |
| A4 Every queue, cache, transaction and pool bounded (listed with its bound) | open |
| A5 No ingestion starvation: feed and submission lag p99 < 60 s while every background job runs | open |
| A6 Exact statistics across editions, regions, collections and rolling windows (parity report) | open |
| A7 200,000-sighting end-to-end test: R2 → PC ingest → PG → consumers → published page | open (source-write part only, Codex) |
| A8 Second test with many distinct changed identities | open |
| A9 Concurrent cold-cache crawler traffic during A7/A8 | open |
| A10 Crash recovery, duplicate delivery, concurrent imports | open (unit level only) |
| A11 24 h production observation under normal ingest | open |
| A12 72 h production observation under normal ingest | open |

Every test reports: CPU, memory, WAL, temp files, physical disk reads, lock
waits, queue depth, processing latency, HTTP p95/p99. Sources:
`wc.server_health_sample`, `wc.job_run`, `pg_stat_statements`,
`pg_stat_io`, `/proc`, the `wowcensus` journal.

A11/A12 start only after the final validated systemic rollout, with normal
ingestion and representative concurrent traffic. A short sample, a fixture
benchmark or retirement of PHP processes never substitutes for elapsed 24/72 h.

## Approved statistical contract (December 12 clarification of existing scope)

**Realm transfer clarification (user, December 12):** 7/30/60-day realm
population counts a canonical character only on its current realm. Historical
activity within the window follows that character to the current realm;
retained sightings on former realms do not add current realm memberships.
Edition totals count the identity once. Current-realm evidence must have
provenance; unknown or conflicting current location is incomplete coverage.

- Public 7/30/60-day windows use current UTC calendar day D: [D-N+1,D],
  inclusive. Quiet periods expire automatically; observation-anchored results
  may remain only as explicitly labelled historical snapshots.
- Each canonical identity contributes once per edition. Region, realm and
  canonical collection scopes are independent. Never add overlapping collection
  uniques or daily uniques to compute an edition/window unique total.
- Preserve distinct identities. Only explicit canonical merges reconcile roots;
  names never imply a merge. Alias chains, transfers, source corrections,
  deletions, late observations and concurrent writes must retract old and apply
  current contributions transactionally.
- Keep known/listed coverage separate from observed activity. A fetch/listing
  time is not play; unknown or incomplete statistics never become zero.
- Maintain indexed identity state, applied contributions and actual expiration
  deadlines. Process changed identities and due expirations only, in bounded
  transactions. Counter updates belong to consumers; imports must not contend
  for a single edition-wide aggregate row.
- Serving readiness is explicit during bootstrap and expiration catch-up;
  never publish an incomplete counter as a complete current statistic.
- These definitions override conflicting legacy reference semantics. Parity
  tests must record intentional corrections separately from accidental changes.

## 4. Production deploy log

| UTC | Agent | What | Binary sha256 now live | Rollback |
|---|---|---|---|---|
| 2026-12-12 02:43 | Codex | wcworker v5 (bounded collection pages) | `fa95d152…f379` | `architecture-recovery/wcworker.previous` |

## 5. Open decisions

**Disk (0.1).** The 2 vCPU / 4 GB / 77 GB droplet holds 57 GB of PostgreSQL
data; free space is about 11.7 GiB with no temp files, so the 12 GiB ingest
start guard refuses ingest whenever nothing else frees space. The guards stay
as they are unless the user decides otherwise. Removing recomputation (2.1,
2.4) removes temp spills but does not return persistent space. Persistent
space comes back only from retiring stored data after its replacement is
proven: `wc.census_seen` + spans (1.7 GB, replaced by 1.1), auction snapshot
partitioning (`local_auction_snapshots` 5.1 GB, 1.35 M dead rows), and
unused indexes after a 7-day `idx_scan` check (~1 GB listed in the Go audit).
