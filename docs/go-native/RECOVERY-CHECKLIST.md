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
| 0.1 | Disk under the 12 GiB start guard refused ingest and stalled the collection bootstrap (hourly free averages 11.6–12.6 GB on 2026-12-12) | Claude | **mitigated 2026-12-12 18:46**: volume + auction table move, free 17.9 GB; all jobs ok since. Persistent fix still needs 1.1 to retire `census_seen`/members (6.3 GB) | §4, §5 |
| 2.1 | `serve_page_fresh` → change log + per-key fold (mig. 3012) | Claude | built, deploy waiting on the 12 GiB start guard | `fresh_incremental_test.go` parity vs. full refresh, 12 random rounds; idle run writes 0 rows; full suite passes. Production read-only timing: 10 largest TBC Anniversary collections' zone rows in ~85 ms, no temp. Branch `claude/serving-incremental` `5e636148`; installer `go-site/deploy/install-serve-fresh.py` |
| 2.2 | `serve_pack_pages` → incremental talent/gear page rows | Claude | open | next after 2.1 |
| 2.3 | `serve_guild_roster_active` → affected-guild processing, rolling cutoff | Claude | open | |
| 2.4 | `census_seen_windows`, `census_realm_windows`, `home_activity_windows` → rolling engine (1.1) | Codex | open | blocked on 1.1 |
| 2.5 | `serve_item_wear_backfill` finishes and stops | Codex | in progress | |
| 2.6 | Guild roster rescans (`serve_roster_step`) → change-driven | Claude | open | with 2.3 |
| 2.7 | Collection definition reconciliation | Codex | deployed 2026-12-12 17:09; bootstrap running | 7 scopes left (~1.24 M identities) at ~2,400 identities/min, bound by `census_apply` (~22 ms/identity): ETA ~04:00 UTC 2026-12-13. Then production parity (capture + isolated replay, as for the sample) and acceptance (§6). Legacy path = `census` consumer recounting whole collections; unsubscribed at deploy, stays retired once rollback is no longer needed |
| 3 | Local Go companion ingestion on the PC: R2 download, parse, validate, normalize, dedup, bounded authenticated batches, durable receipts, resume | Codex | in progress | Preserve original hashes and transactional remote receipts; no raw-payload parsing on remote writer |
| 4.1 | Scheduler: guard/backpressure refusals are deferrals (retry 30 s, no failure count); a pause with no success for 30 min raises a job alert (`paused_since`, mig. 1036); root and tablespace volume guarded separately (`WC_VOLUME_PATH=/mnt/pgdata`, 5 GiB) and sampled (`server_health_sample.vol_free_mb`) | Claude | **deployed 2026-12-12 19:19** | worker `0405c7f8…`, ingest `bcd855ec…`, source `5ab73d93`; also ships Codex's compressed-archive reader to ingest (live ingest predated it) |
| 4.2 | **`daily_auctions` fails at the 45-min timeout every run** (30+ in a row; 2026-12-12 18:04 run: 290,016 rows, 6.4 GB WAL, `context deadline exceeded`). Fix: durable cursor per source/region/house, bounded commits (< 5 s), skip unchanged snapshots, progress kept across runs, `sched.ErrDeferred` on guard waits; 45-min timeout unchanged | Claude (daily-auctions session) | **deployed 2026-12-12 19:47 / 19:58**; first ok run 20:27 | Cursor `ingest_auction_cursor`/`_catalog` (mig. 2042), hourly wake, 30-min run budget, house due every 23 h, staged-key resume of committed chunks, unchanged snapshots skipped, guard → `sched.ErrDeferred`, failing house backs off alone; captures > 8 MiB raw store a spool reference instead of jsonb bodies. Source `830a6fca` + `b46b47b5`, now live inside the PG-budget release `795657e6` (ingest `88c50c35…`). Root cause and measurements in §6 |
| 4 | Server-wide PG budget: pools, heavy-query semaphore, temp, txn duration, locks, worker throughput | Claude (pg-resource-budgets session) | in progress | branch `claude/pg-resource-budgets-681f9f`; ARCHITECTURE §6 table is the target; production still `max_connections=100` |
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
| 2026-12-12 17:09 | Codex | 2.7 collection reconciliation: migrations 1034 + 2041, separate `census_collections` consumer, source commit `72ad3914` | `064da527…bfd2` | `install-collection-reconcile.py --rollback` (see §6) |
| 2026-12-12 18:45 | Claude | User approved a 50 GB DigitalOcean volume `wowcensus-pgdata` (id `31640091-f65c-11f1-ae58-36a3d5f3ddc4`, NYC2, ext4) attached to wowcensus-go, mounted at `/mnt/pgdata` (fstab `nofail`; `postgresql@16-replica` drop-in `RequiresMountsFor=/mnt/pgdata`), tablespace `vol_pgdata` | unchanged | see §5 |
| 2026-12-12 18:46 | Claude | `local_auction_snapshots` + its 3 indexes moved to `vol_pgdata` (one `ALTER … SET TABLESPACE` each, 2 s lock timeout; locks held 1/1/5/14 s). Free on `/` 12.86 → 17.88 GB; volume 5.0 GB used. Log: `…/production-integration/auction-tablespace-move.log` | unchanged | `ALTER TABLE/INDEX … SET TABLESPACE pg_default` (needs ~5 GB free on `/`) |
| 2026-12-12 18:53 | Claude | `ingest_submissions` `next_run` reset to now: it was parked until 19:46 by exponential failure backoff after guard/backpressure refusals. First run imported 3,789 rows in 41 s | unchanged | none |
| 2026-12-12 19:19 | Claude | 4.1 release: wcworker + wcingest from `5ab73d93`, migration 1036; env `WC_VOLUME_PATH=/mnt/pgdata`, `WC_VOLUME_MIN_FREE_GIB=5` in `/etc/wowcensus/worker-budget.env` and `/srv/wcstaging/wcingest.env` (`.before-volume` copies kept). First 4 min: every job ok, ingest 58/58 runs ok | worker `0405c7f8…cb`, ingest `bcd855ec…57` | `cd /var/lib/wowcensus-maintenance/architecture-recovery/sched-release && python3 install-sched-defer.py --rollback` (restores `064da527…` / `b6e03ff3…`; 1036 stays, additive) |
| 2026-12-12 19:47 | Claude | 4.2 `daily_auctions` cursor release: wcingest from `830a6fca` (base `5ab73d93`, live hash re-checked `bcd855ec…` before install), migration 2042 only (checksum `571feebc…cb10`, 500 ms lock / 3.5 s statement timeouts): cursor + catalog tables, job `every` 1 day → 1 hour. Under the data-refresh lock, readiness on :8093 | ingest `ecb113b1…5135` | `cd …/production-integration/auction-release && python3 install-daily-auctions.py --rollback` (restores `bcd855ec…`, `every` back to 1 day; 2042 tables stay, additive) |
| 2026-12-12 19:58 | Claude | 4.2 follow-up: wcingest from `b46b47b5` (expected live `ecb113b1…`): auction captures > 8 MiB raw store `{"stored":"spool","submission_key",documents:[{sha256,bytes,last_modified}]}` in `ingest_auction_documents` (no reader) instead of ~50 MB of jsonb, which exceeded the final chunk's 3.5 s budget for every Forever house. `next_run` reset to now after the install (cancelled run had parked it 1 h) | ingest `c54b8d0a…9d5f` | `…/auction-release-2 && python3 install-daily-auctions.py --rollback` restores `ecb113b1…` (then `UPDATE wc.job SET every='1 hour' WHERE name='daily_auctions'`, the script resets it to 1 day) |
| 2026-12-12 20:20 | Claude (pg-budgets) | PG-budget release `795657e6` merges `b46b47b5`; it replaced `c54b8d0a…` and cancelled the running auction import (resumed from the cursor; `next_run` reset to now 20:22) | ingest `88c50c35…a99f` | see item 4 |
| 2026-12-12 17:19 | Codex | Worker start guard override 6 → 12 GiB (`production-start-guard.conf`, `WC_MIN_FREE_GIB=12`); binary unchanged; 6 GiB hard floor unchanged | `064da527…bfd2` | remove the drop-in, `systemctl daemon-reload` |

Storage work on the same day (all under the data-refresh lock, artifacts in
`/var/lib/wowcensus-maintenance/architecture-recovery/production-integration/`
on the Go server):

| What | Reclaimed | Rollback |
|---|---|---|
| Receipt-verified compression of retained spool archives (submissions kept) | 497 MB | archives decompress byte-identical (hash-checked) |
| `census_dirty` dropped (no writer, 23 Go feed triggers active) | 102 MB | `census-dirty-rollback.sql.gz`, restore tested on PG 16.16: 9,396 rows |
| 27,663 inactive release files retired (old binaries, duplicate assets); `releases/20261209220044/resources` kept, still read by production | 667 MB incl. archive | PC archive `a9d72cc9…`, every file verified |
| Duplicate release binary hard-linked | 43 MB | none needed (same bytes) |
| Prefix indexes `characters_source_game`, `local_auction_snapshots_item` dropped; wider `(source_game, name)` / `(source_game, item_id, captured_at)` cover them, plans recorded before/after | 245 MB | DDL in `covered-index-retirement.json`; `CREATE INDEX CONCURRENTLY` |

## 5. Open decisions

**Disk (0.1), measured 2026-12-12.** 77 GB disk: PostgreSQL 16 cluster 58 GB
(`marketlens` 57 GB, `pg_wal` ~0.8 GB at `max_wal_size=1GB`, no replication
slots), PG 18 site cluster 0.4 GB (`wcsite` in use; `wowcensus_demo` 273 MB),
swap 2.1 GB, `/usr` 2.4 GB, spool 0.7 GB. Free space with no temp files is
11.6–12.0 GiB; the start guard is 12 GiB (12,288 MB). Legacy full
recomputations write 11–18 GB of temp files per hour (last 70 min:
`census_seen_windows` 6.6 GB, `serve_page_fresh` 4.7 GB, `census_realm_windows`
1.2 GB), which pushes free space below the guard in bursts. Retiring them (2.1,
2.4) stops the bursts but does not give back persistent space; persistent space
comes back from retiring `wc.census_seen`, `census_member_s`,
`census_realm_member_s` (6.3 GB together) after 1.1 is accepted, which itself
needs ~1.1 GB of state plus bootstrap WAL headroom first.

**Decision (user, 2026-12-12): option 1, the volume.** Done 18:45–18:46 UTC
(§4). Free on `/` 17.9 GB, 5.6 GB above the start guard; volume 42 GB free for
future moves. Candidates if more is needed, each one `ALTER … SET TABLESPACE`
with seconds-long locks: `history` (2.2 GB), `character_armory_profiles`
(2.2 GB), `hourly_armory_queue` (1.8 GB). Keep hot census/serving tables
(`characters`, `census_member_s`, `legacy_identity`) on the local disk.
Within 5 minutes of the move, every guarded job ran ok, the stalled collection
scopes advanced, and ingest resumed once its backoff was cleared (4.1).

The gaming PC already does bootstrap preparation and validation (PG 16.16
checksum-verified instance, production schema restore, reference replays,
archive verification). It cannot hold production state the site reads, so it
does not solve 0.1.

## 6. Production tracking (six stages)

Stages: **L** implemented locally · **C** tested on production-compatible
infrastructure (PG 16.16, production schema/collation/data sample) · **D**
deployed · **S** serving production traffic · **R** legacy computation retired
· **A** production acceptance passed.

| # | Item | L | C | D | S | R | A | Blocker |
|---|---|---|---|---|---|---|---|---|
| 2.7 | Collection reconciliation | yes | yes (sample) | yes 12-12 17:09 | yes | yes (census-consumer collection recount unsubscribed) | no | bootstrap ETA ~04:00 UTC 12-13, then production parity |
| 1.1 / 1.2 | Rolling membership + bootstrap | yes | partly (codec, lock, write-count evidence) | no | no | no | no | source/identity provenance gates; bootstrap disk budget; 0.1 |
| 2.4 | Windows → rolling engine | no | no | no | no | no | no | 1.1 |
| 2.1 | `serve_page_fresh` incremental | yes (branch `claude/serving-incremental`) | no | no | no | no | no | bounded bootstrap (no long RR txn / DELETE-all), committed-ingest freshness signal, PG16 replay; 0.1 |
| 2.2 / 2.3 / 2.6 | pack pages, guild roster | no | no | no | no | no | no | after 2.1 |
| 2.5 | item-wear backfill | yes | — | yes | yes | no | no | finish and stop |
| 3 | PC ingestion preprocessing | partly | no | no | no | no | no | see below |
| 4.1 | Deferred scheduling, pause alerts, volume guard | yes | yes (PG 16.16) | yes 12-12 19:19 | yes | — | no | 24 h observation |
| 4.2 | `daily_auctions` cursor | yes | yes (PG 16.16) | yes 12-12 19:47, 19:58 | yes, every house ≤ 23 h old 20:43 | n/a (old full walk replaced in the same binary) | no | 24 h: hourly runs ok, no house older than 24 h; then 72 h |
| 4 | PG budget | no | no | no | no | no | no | |
| 6 | Legacy removal | — | — | `census_dirty` dropped | — | partly | no | each needs its replacement accepted |

**Legacy full-window jobs still running** (last 24 h to 2026-12-12 19:10 UTC,
from `wc.job_run`). These are what the remaining replacements must retire:

| Job | Every | Temp | WAL | Runtime | Replaced by |
|---|---|---|---|---|---|
| `census_seen_windows` | 15 min | 119 GB | 21 GB | 3.2 h | 1.1 / 2.4 |
| `serve_page_fresh` | 5 min | 93 GB | 16 GB | 1.6 h | 2.1 |
| `census_realm_windows` | 15 min | 19 GB | 7.2 GB | 42 min | 1.1 / 2.4 |
| `serve_pack_pages` | 15 min | 12 GB | 16 GB | 58 min | 2.2 |
| `serve_item_wear_backfill` | 1 min | 12 GB | 12 GB | 51 min | 2.5 (finish and stop) |
| `home_activity_windows` | 15 min | 5.4 GB | 1.6 GB | 16 min | 1.1 / 2.4 |
| `serve_guild_roster_active` | 1 min | 3.0 GB | 8.3 GB | 20 min | 2.3 |

Retired so far: the collection recount inside the `census` consumer (2.7).

**Rolling bootstrap disk budget (1.2).** Production counts: 8.72 M identities,
11.35 M legacy identities. Rolling state at the measured 128.57 B/identity:
~1.05 GB. Source indexes from 2039/2040/1032 (`rolling_location_identity_day`
on 4.5 M location rows ~0.45 GB; verified 3.9 M, Forever profiles 1.2 M, /who
0.4 M at ~30 B/row ~0.16 GB; merge-parent partial index small): ~0.62 GB,
built CONCURRENTLY one at a time (peak +~0.5 GB sort temp each). Bootstrap
WAL ~1.5–2 GB total, recycled at `max_wal_size=1GB`. Rollback needs nothing
extra while the legacy tables stay (they stay until A11/A12). Peak on `/`
~2.7 GB, persistent ~1.7 GB: from 16.8 GB free that leaves ~14 GB, ~1.2 GB
above the 12 GiB guard. Before starting, move `history` (2.2 GB) to
`vol_pgdata` for margin (seconds-long lock, as with the auction table).

**Build source.** Production binaries come from `codex/production-integration`
until 2.1 ships: merged `go-native` also contains the 3012 freshness code and
the compact rolling engine (draft 1035), and a worker built from it would run
the new `serve_page_fresh` without 3012 applied.

**Known test failures (pre-existing, unrelated to deployed changes; same on
`72ad3914`):** `identity.TestNormalisationMatchesLegacyKey` on the Windows
PG 16.16 instance only (its database lowercases `Á` differently; production
C.UTF-8 gives the expected result); `armory.TestPublicIDTakeoverEvidenceAndStaleRetry`;
`dungeon.TestParitySampleFromMarketlensLocal` (Scholomance text in the local
fixture changed). `daily_auctions`: fixed, see 4.2 below.

**4.2 `daily_auctions`: root cause and measurements (2026-12-12).**
Root cause, from `wc.job_run`, `ingest_receipts`/`ingest_chunks`, `pg_stat_statements` and the
`wcingest` journal: (1) every run started over at the top, walking retail US (catalog plus 85
connected realms) first, so in 30 runs `ingest_auction_state` only ever held 58 retail US houses;
retail EU/KR/TW and MoP Classic were last updated before the cutover (12-11 ~10:15) and Forever
was never reached; (2) `Runner.wait` blocked inside the run on the disk guard: the 18:04 run
imported 31 houses by 18:09:31, then waited until 18:46:52 (37 of its 45 min); (3) importing is
not the cost: 5–20 s per house, 100-item chunks of 0.1–0.8 s, snapshot INSERT 0.1 ms mean, no
lock waits in `db_activity`; (4) once reached, every Forever house failed in its final chunk:
~50 MB of house + commodities JSON parsed into jsonb (`ingest_auction_documents`) exceeds the
3.5 s chunk statement budget. `job_run` WAL/temp are server-wide deltas over the run, not the
job's own (its 8.8 GB "temp" was other jobs; auction statements wrote 0 temp blocks).

| | Before (12-11 22:06 → 12-12 19:47) | After (cursor) |
|---|---|---|
| Runs | 30 consecutive failures, 0 ok, each 45 min | 19:49 (v1) and 19:59 (v2) runs cancelled by installs, progress kept; 20:27 run **ok in 15.5 min**, ended early with nothing due |
| Rows | 290,016 in the last run | 93,895 + 582,317 + 407,768 (all houses once) |
| Server WAL in run window | 6.4 GB (18:04 run) | 1.92 GB (20:27 run); job statements: snapshot INSERT 2.2 GB, history 1.1 GB, documents 127 MB for 256 captures (before: 235 MB for 203 retail captures) |
| Temp | 8.8 GB server-wide | 0 blocks from auction statements |
| Physical reads | — | name lookup 2.25 M blocks (598 s, 266 ms/call), snapshot INSERT 0.43 M |
| Idle run (nothing due) | — | 21:22: ok in 35 ms, 0 rows, 12.7 kB server WAL, no API request, no cursor row touched |
| Freshness | retail US only; retail EU/KR/TW, MoP stale ~34 h; Forever partly days old | 298/298 houses (retail 192, MoP 61, Forever 60) with a snapshot ≤ 23 h old, 0 errors, 0 pending |

Remaining cost: the item-name lookup (`LATERAL … name NOT LIKE 'item:%' ORDER BY captured_at
DESC LIMIT 1` per incoming item) is now the job's dominant cost (about 18 GB of physical reads
per daily cycle). Next step: a keyed `(source_game, item_id) → name` table maintained by the
import. Raw-body retention: captures above 8 MiB keep their byte-exact bodies only in the spool
submission, which `ingest_prune` removes 14 days after the receipt; smaller captures keep jsonb
bodies as before.

**2.7 runbook.** Artifacts: `…/production-integration/collection-release/`
(manifest pins every hash; source commit `72ad3914`).

- Deploy sequence (done): verify manifest hashes and live worker
  `fa95d152…` → stop worker (cancels its queries, releases temp) → check free ≥
  12 GiB + 128 MiB → stop `wcingest` → release leases held by the two stopped
  PIDs → apply 1034, 2041 by version and checksum (500 ms lock / 3.5 s
  statement timeouts) → atomic queue handoff `census` → `census_collections`
  → replace binary (old one hard-linked as `wcworker.before-collection`) →
  start both → `/metrics` ready or automatic rollback.
- Rollback: `python3 install-collection-reconcile.py --rollback` under the
  data-refresh lock. Verifies the live binary is `064da527…` and the backup is
  `fa95d152…`, stops both writers, runs `rollback-collection-reconcile.sql`
  (re-subscribes `census` to `collection`, moves pending keys back with bumped
  versions, keeps the new tables), restores the binary. Tested on PG 16.16
  including overlapping pending versions.
- Required headroom: 12 GiB start guard + 128 MiB reserve at deploy; each
  bounded page re-checks the guard, which is why it stalls now.
- Acceptance: (a) all scopes `native` with no pending `census_collections`
  rows older than 60 s outside an import; (b) a production comparison of
  `census_member_s` per collection against the reference recount, 0
  differences; (c) duplicate/timestamp-only notifications cause 0
  `census_apply` calls (passed on two canaries); (d) the legacy full
  collection recount removed from `wc.job`; (e) 24 h with feed lag p99 < 60 s,
  no deadlocks between ingest and the worker, and WAL/temp from collection
  work proportional to changed identities.

**Measured so far** (`observe-integration.py`, 240 s windows, uncached
loopback HTTP). Not a matched comparison: the baseline window committed 11
receipts / 37,065 changed source rows, the after window none.

| Window | WAL | Temp | Physical reads | CPU | Deadlocks | Queue max | HTTP p95/p99 |
|---|---|---|---|---|---|---|---|
| before 16:56 | 943 MB | 957 MB | 15.8 GB | 50 % | 1 | 7,762 | 28 / 52 ms |
| after 17:10 | 139 MB | 1.25 GB | 9.4 GB | 32 % | 0 | 23 | 16 / 24 ms |
| after guard fix 17:33 (120 s) | 61 MB | 376 MB | 5.2 GB | 32 % | 0 | 8 | 24 / 225 ms |

Memory peaks: PostgreSQL 3.0 GB, site 0.3–0.5 GB, wcingest 0.35 GB, worker
< 30 MB. Persistent DB size unchanged within the windows.

**3. PC ingestion preprocessing: why it is still open.** Production still
pulls raw companion saves from R2 (`companion_pull`) and parses, normalizes and
deduplicates them in `wcingest` on the 2 vCPU host; `/v1/submissions` accepts
raw payloads into the spool. Nothing on the PC runs yet. Dependencies before it
can deploy: (1) a server endpoint that accepts authenticated, bounded,
already-normalized batches and writes them with transactional receipts (today's
endpoint takes raw saves only); (2) original payload hashes carried end to end
so `local_source_files` dedup and receipts stay verifiable; (3) one owner per
upload: the server's `companion_pull` stands down for uploads the PC has
claimed, so nothing is ingested twice; (4) disk headroom (0.1), since batch
writes face the same guard. Its acceptance test is A7.
