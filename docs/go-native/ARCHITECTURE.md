# WoWCensus Go-native architecture contract

**Status:** binding for all agents from branch `go-native` onward. Changes to this file go through Claude (lead architect and integration owner).

**Background:** [../go-architecture-audit-2026-12-10.md](../go-architecture-audit-2026-12-10.md).

## 1. Goal

**The goal:** retire the PHP site and every PHP/Python job. One Go web binary (`wowcensus`), one Go worker (`wcworker`) and one Go ingest service (`wcingest`). PostgreSQL stays the authoritative store.

**The rule:** processing cost scales with incoming changes, not with database size.

Not allowed as routine work:
- global census rebuilds;
- truncate-and-reload;
- global rebuild locks;
- unconditional rewrites of unchanged documents;
- analytical queries in HTTP handlers;
- mass page regeneration.

Exceptional reconciliation or recovery is allowed only as a job with a row/time budget. It runs in batches, under the area lock, with the disk guard.

## 2. Ownership

| Owner | Owns | Code | Migrations |
|---|---|---|---|
| **Claude** | shared identity resolution, census statistics, activity tracking, rolling unique counts, the change feed, scheduling, migrations runner, retention, shared aggregation infrastructure, test kit, integration and cutover | `db/`, `internal/worker/feed`, `internal/worker/census`, `internal/worker/identity`, `internal/worker/sched`, `internal/testkit`, `cmd/wcworker` | 1000–1999 |
| **Codex** | authoritative ingestion: add-on/companion uploads, Discord submissions, Armory, Blizzard, Raider.IO, auctions, professions, combat logs, receipts and acknowledgements | `internal/ingest/**`, `cmd/wcingest` | 2000–2999 |
| **Grok** | public serving tables and specialised summaries (talents, gear, professions, auctions, combat logs, dungeons, admin), HTTP rendering, pagination, caching, crawler protection, cache invalidation | `internal/web/**`, `internal/store/**`, `internal/worker/serve/**`, `cmd/wowcensus` | 3000–3999 |

**Rules:**
- **One pipeline per statistic.** A number is computed in exactly one place. Grok's serving tables read Claude's census aggregates; they never recount census data. Codex never writes derived tables.
- **Schema changes:** an agent changes another owner's schema only by asking that owner.
- **Shared contract:** `wc.*` (feed, scheduler, outbox) and `db/migrations.go` are Claude's. Others call them through `internal/worker/feed`.
- **Legacy tables** (`marketlens_import.*`): authoritative tables are written only by Codex's ingest after cutover. Legacy derived tables stay readable and are not dropped until their replacement passes the parity checks in §8, and then only with the user's approval.

## 3. Schemas

| Schema | Content | Writer |
|---|---|---|
| `marketlens_import` | authoritative source data (characters, observations, Armory, auctions, receipts…) plus legacy derived tables | Codex ingest (PHP until cutover) |
| `wc` | feed, scheduler, outbox, identity map, census aggregates and applied-state tables | Claude workers |
| `wc_serve` | page-ready serving tables | Grok workers |
| `wcsite` database | poll, shoutbox, comments, sessions | Grok (web) |

**Typed columns** for everything that is indexed or analysed. JSONB only for raw source documents kept as received (Armory responses, upload payloads), never as the store a page reads.

## 4. Change feed

Implemented in `db/migrations/1000_wc_core.sql` and `internal/worker/feed` (tests: `internal/worker/feed/feed_test.go`).

**1. Atomic emission.**
- Every authoritative write calls `feed.Emit(tx, kind, edition, keys)` in the same transaction.
- During the transition, legacy PHP writers are covered by statement triggers (with transition tables) that call `wc.feed_emit`. Claude installs these; they replace the `census_dirty` triggers.
- A committed write therefore always has its feed rows; a rolled-back one never does.

**2. Per-consumer acknowledgement.**
- `wc.feed_consumer` lists consumers and the kinds each subscribes to.
- `feed_emit` writes one `wc.feed_pending` row per subscribed consumer.
- Each consumer claims and acknowledges its own rows. One consumer's lag or failure never blocks another.

**3. Deduplication without loss.**
- A pending (consumer, kind, edition, key) is one row; another emit bumps `version`.
- `Ack` deletes only rows whose version still equals the claimed version. A change that arrived during processing keeps the row pending.

**4. State-based deltas, no double counting.**
- A consumer never trusts the event. It locks its applied-state row for the key (`FOR UPDATE`, keys sorted), reads current authoritative state, subtracts its previous contribution, adds the new one, and stores the new contribution.
- Apply, applied-state write and `Ack` are one transaction (`Consumer.Process`).
- **Crash:** rollback; the lease expires; the item is retried.
- **Duplicates, reordering and overlap after lease expiry:** these produce a zero difference.

**5. Short transactions.**
- The claim transaction is tiny.
- Batches are sized so processing stays under 5 s; the worker role's `statement_timeout` is shorter than the lease.
- Emitters never wait on aggregation.

**6. Deletes, merges, transfers, guild changes.**
- **Entity keys** are stable identities (§5).
- **Deletion:** no current state, so the previous contribution is subtracted.
- **Merge:** emits both the loser (contribution goes to zero) and the survivor (recomputed).
- **Realm transfer and guild change:** the same key with new dimensions; the applied state holds the old ones.

**7. Time-based expiration without new data.**
- The scheduler advances `wc.feed_clock` per consumer, tick by tick. It catches up after downtime and emits kind `clock`.
- **Windows defined by last-seen:** sums over hour/day buckets, so nothing needs reprocessing.
- **Interval windows** (for example, seen in the prior 7 days): the tick enqueues only the characters with sightings on the boundary days, found by index.

**8. Cache invalidation after commit.**
- Workers call `feed.Invalidate(tx, scope, keys)` in the transaction that writes serving rows. That writes `wc.page_invalidation` and sends `NOTIFY wc_invalidate`, which PostgreSQL delivers only after commit.
- The web tier drains the outbox, drops local cache entries and purges Cloudflare for those URLs.

**9. Failure handling.**
- **Bad batch:** retried item by item. A failing item backs off exponentially (`feed_fail`) with its error recorded.
- **Alerting:** `wc.feed_pending` rows with `attempts > 5` alert.

## 5. Identity and census (Claude)

| Area | Design |
|---|---|
| **Identity** | `wc.identity` maps natural keys (edition, region, realm, name; Armory ids; Forever name+region) to a stable `bigint` id. Merges are recorded in `wc.identity_merge(loser, survivor, at)` and emitted to the feed. Codex's ingest resolves identity through `identity.Resolve(tx, …)`. |
| **Collection aliases** | `wc.collection_alias(old_game, alias)` is maintained per collection. An alias change emits every character of that collection and both target collections: cost is the collection's size, not a full build. |
| **Current-row selection** | `wc.census_member(identity, edition, cgame, …dimensions, last_seen)` holds one row per identity, replacing the 6.6 GB `census_characters` copy. `census_characters` stays, read-only, until parity is proven. |
| **Aggregates** | counters per combination, per hour for the last 32 days and per day before that, all maintained by feed deltas: combos, race windows, guild counts, zones, seen rows, realm rows, guild views, homepage observations, spec composition. |
| **Rolling uniques** | window = sum of last-seen buckets ≥ cutoff (exact). Interval uniques come from per-identity day lists for the last 31 days, with boundary ticks. |

## 6. Scheduling, concurrency, resource budget

**Scheduling:**
- `wc.job` replaces the 13 systemd timers and the cron. `wcworker` runs one scheduler.
- Each job belongs to one area (`ingest`, `census`, `serving`, `maintenance`), and each area runs one job at a time under a lease.
- There is no global lock.
- Every run writes `wc.job_run` with its duration, rows processed, WAL bytes and temp bytes.

**Server-wide connection budget** (`max_connections = 60` on the 4 GB server):

| Role | Pool | statement_timeout | lock_timeout | idle_in_transaction |
|---|---|---|---|---|
| `wc_web` (read-only by default) | 12 | 3 s | 1 s | 10 s |
| `wc_ingest` | 4 | 30 s | 2 s | 30 s |
| `wc_worker` | 4 | 30 s | 5 s | 30 s |
| `wc_maint` | 2 | 30 min | 10 s | 60 s |
| superuser / replication / spare | 10 | — | — | — |

**Role settings** come from migration 1001 (`db/migrations/1001_roles.sql`, Claude):
- The roles are created without passwords. Production passwords are set separately and never committed.
- `CONNECTION LIMIT` is the pool size plus 2, which leaves room for an operator session.
- Each role has a `temp_file_limit`: web 256 MB, ingest and worker 1 GB, maintenance 6 GB.

**Pool sizes:** application pools never exceed their row. An agent needing more asks Claude.

**Access:**
- `wc_ingest` reaches the feed only through `wc.feed_emit`, which runs with its owner's rights.
- `wc_web` is read-only, except that it can delete drained rows from `wc.page_invalidation`.

**Concurrency limits:**
- **Heavy queries:** at most 2 concurrent heavy worker queries (semaphore in `wcworker`).
- **Web DB loads:** a semaphore per process, with excess requests served stale or 503 + `Retry-After`.

**Lock ordering:** all multi-row writes lock in key order (feed rows, applied state, aggregate rows). Deadlocks are retried once, then the batch is split.

**Backpressure:** `wcingest` slows down (sleep-and-retry, never dropping data) when a consumer's pending count or age passes a threshold, or when free disk is below the guard.

**Disk safeguards stay:** heavy and maintenance jobs refuse to start under the current free-space thresholds. They are never disabled.

**Cache:**
- **Default:** a bounded in-process cache (LRU by bytes) + singleflight + stale-while-refresh in the web binary, behind nginx and Cloudflare.
- **Redis is optional:** it stays only if measurements show a need, for example several web processes.

## 7. Repository and development workflow

**Branches:**
- **Baseline:** branch `go-native`, which contains this contract, the migrations runner, the feed and the test kit.
- Each agent works in its own worktree and branch from it, `go-native-claude`, `go-native-codex` or `go-native-grok`:
  `git worktree add ../MarketLens-<agent> -b go-native-<agent> go-native`
- Integration: Claude merges agent branches into `go-native` after review and tests.

**Databases:**
- **Integration tests:** `internal/testkit` creates a throwaway database per test (`WC_TEST_ADMIN_URL`, local PostgreSQL 18 on 127.0.0.1:5433).
- **Full-size work:** each agent uses its own database `wc_<agent>`, created from migrations plus the data it needs. `marketlens_local` (42 GB) is the shared **read-only** snapshot for parity comparisons; nobody writes to it.
- Nobody connects a worker or an ingester to production.

**Commits:** as `comaeclipse`, with no AI attribution. Never push to live servers.

## 8. Testing and parity

**Shared fixtures** (`internal/testkit`, Claude), used by every agent's integration tests:
- duplicate imports;
- simultaneous imports;
- worker crash mid-batch;
- retries;
- out-of-order events;
- deleted characters;
- identity merges;
- realm transfers;
- guild changes;
- alias changes;
- rolling-window expiry with no new data;
- entry into and exit from the newest-20,000-character samples.

The feed's own versions of these cases are in `feed_test.go`.

**Parity:**
- Old and new calculations run on the same snapshot, and each table is compared by count plus a hash of the rows (`census.Fingerprint`).
- Every intentional difference (a corrected legacy error) is written down in `docs/go-native/stat-corrections.md` before it ships.

**Combined load test:**
- **Inputs:** ingest replay at 2× production rate (Codex), crawler simulation (Grok, `cmd/wcload`) and all workers.
- **Hardware:** the Go server (2 vCPU / 4 GB) or an equivalent.
- **Measured:** WAL bytes, temp bytes, CPU, lock waits, uncached p50/p99 page latency and feed lag.

## 9. Acceptance criteria

These are measured against the production baselines in the audit. Nothing is assumed from Go.

| Metric | Baseline (live PHP) | Target |
|---|---|---|
| Census refresh | median 847 s per pass | feed lag p99 < 60 s; no pass |
| WAL per day | measured from `pg_stat_wal` before cutover | ≥ 70 % lower |
| Temp bytes per day | 137–500 GB (`server_health_daily`) | ≥ 90 % lower |
| CPU on DB | 2 vCPU saturated during passes | < 50 % average |
| Lock waits | hourly jobs 15–25 min late | no job waits > 1 min |
| Uncached page p99 (public pages) | seconds to minutes | < 300 ms, DB time < 50 ms |
| Database size | 53 GB | ≤ 40 GB after legacy derived tables are retired |

Cost scaling: doubling the database with the same change rate must not change worker time or WAL beyond 10 %. This is tested by replaying the same changes against a 1× and 2× fixture.

## 10. Migration and cutover

**Step 1. Develop and validate locally** (§7–8).

**Step 2. Staging with production change volume.**
- Production's `wal_level` is `replica`. Logical replication needs `wal_level=logical`, a production restart that needs the user's approval.
- With approval, publish authoritative tables only from production to a PostgreSQL 18 database on the Go server. The Go workers run there against real change volume and write their own derived tables. Production keeps running PHP with no second writer against it.
- **Preparation on production:**
  - the 25 tables without a primary key get one, or `REPLICA IDENTITY FULL`;
  - the initial copy runs one table at a time.
- **Disk on the Go server:** the physical replica (54 GB) is retired when the subscriber is in sync. Authoritative data is about 32 GB, so it fits.

**Step 3. Production validation.**
- the parity report;
- the acceptance metrics from the staging load;
- a paced page comparison against the live site.

**Step 4. Cutover.**
1. **Freeze:** disable PHP timers and cron on production.
2. **Preserve uploads:** companion uploads stay in R2 until acknowledged, so nothing is lost. `/upload` and `/discord/interactions` are switched to the Go server first, which only stores submissions until ingest starts.
3. **Final sync:** wait until the subscriber's received LSN equals production's current LSN after the freeze.
4. **Validate:**
   - row count and hash per authoritative table on both sides;
   - `setval` every sequence (logical replication does not carry sequences) to `max(id)` plus a margin, and check it.
5. **Single writer:** drop the subscription. Start `wcingest` and `wcworker` on the Go server. Production has no running writers.
6. **Switch:** point the Cloudflare origin at the Go server.
7. **Rollback path:** at the switch, create a reverse publication (Go server → production) for authoritative tables, with column lists so new Go-only columns are not required. Production then keeps receiving post-cutover data. Rolling back means stopping the Go writers, waiting for sync, re-enabling PHP and switching the origin back, with no data loss.

**Step 5. Retire PHP:** only after the Go system passes production validation for an agreed period and the user approves. Production is kept, stopped, as a backup until then.
