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
| 1.1 | Exact rolling membership, contributions and indexed expiry | Codex | three editions live | [Automatic renewal and post-import comparisons](../recovery-evidence/rolling-renewal-2026-12-14.md). First live UTC boundary pending. |
| 1.2 | Incremental bootstrap under disk guard | Codex | three complete, Classic Progression private | Guarded standard-edition rollout active. Preserve finished cursors. |
| 1.1a | Historical identity binding and change capture | Codex | v8 active, seven walks closed | [Sustained rates, unresolved records and rolling gates](../recovery-evidence/production-review-2026-12-14.md). [Frozen baseline](../recovery-evidence/binding-slices-2026-12-12.md). Keep the old Armory seed off. |
| 0.1 | Disk under the 12 GiB start guard refused ingest and stalled the collection bootstrap (hourly free averages 11.6–12.6 GB on 2026-12-12) | Claude | **mitigated 2026-12-12 18:46**: volume + auction table move, free 17.9 GB; all jobs ok since. Persistent fix still needs 1.1 to retire `census_seen`/members (6.3 GB) | §4, §5 |
| 2.1 | `serve_page_fresh` → change log + per-key fold (mig. 3012) | Claude | **deployed 12-12 21:16, serving, legacy full refresh retired**; production parity exact (0 diffs, 6 outputs) | PG 16.16: parity vs full refresh (12 random rounds), resumable item bootstrap, every-game bootstrap, rollback SQL round-trip; production parity `…/serve-fresh/parity-2.txt`. Item-bootstrap bug found live and fixed (`0d99ff92`, see §4 21:30); 24 h measurement pending |
| 2.2 | `serve_pack_pages` → incremental talent/gear page rows (mig. 3013) | Antigravity (branch `go-native-antigravity-pack-guild`, built on Claude's `d43f027d`) | **deployed 12-13 00:23, published 00:31, legacy `serve_pack_pages` retired 00:32**; production parity exact (7/8 byte-identical SHA-256 hash; retail 0/0/0/0 missing/extra outside in-flight queue) | Bounded per-phase cursor bootstrap finished in 4 min (`00:23:56`–`00:28:04 UTC`, 225 MB total storage, 15 GiB free on `/`). First 4 steady-state runs under active ingest: `79–539 ms`, `0.21–0.87 MB` cluster WAL, **`0.00 MB` temp** (vs. retired `serve_pack_pages` 24 h: 101 runs, 16.6 s avg / 93.5 s max, 7.48 GB WAL, 5.76 GB temp). Live HTTP (`X-WoWCensus-Refresh: 1`): 4.8–21.2 ms. [PG 16.16 validation report](../recovery-evidence/serve-pack-pg16-2026-12-12.md); 24 h observation pending |
| 2.3 | `serve_guild_roster_active` → affected-guild processing, exact removals, incremental profile active deltas (mig. 3014) | Antigravity (branch `go-native-antigravity-pack-guild`) | published, legacy disabled | Migration 3014 published December 13 at 03:19:52 UTC. Incremental fold active. See December 14 evidence below. |
| 2.4 | Seen, realm and home windows | Codex | conditional skips for Hardcore, SoD and Classic | Keep schedules for other editions, expiry and rollback. Measure sustained savings before retirement claims. |
| 2.5 | `serve_item_wear_backfill` finishes and stops | Codex | retired December 14 at 01:47 UTC | Seven completed markers retained. Live item changes continue through serve_armory_sample. |
| 2.6 | Guild roster rescans (`serve_roster_step`) → change-driven (mig. 3014) | Antigravity (branch `go-native-antigravity-pack-guild`) | legacy idle | Old cursor stopped. Incremental roster and profile queues active. |
| 2.7 | Collection definition reconciliation | Codex | Bootstrap finished 2026-12-13 11:08 UTC | All 290 applied definitions matched. Isolated PG16.16 replay of 434 members across eight editions passed. Full statistical acceptance remains open. Keep the old collection recount unsubscribed. |
| 3 | Local Go companion ingestion on the PC: R2 download, parse, validate, normalize, dedup, bounded authenticated batches, durable receipts, resume | Claude (session `pc-ingest-preprocess`, branch `claude/pc-ingest-prep` from `codex/production-integration`); Codex prior owner | **deferred, not required** (user decision 2026-12-12, on current workload measurements); nothing built or deployed | 2026-12-12 measurement (§6 note 3): companion parsing costs ~1 CPU-min/day on the server (65 saves/48 h; wc_ingest 1,778 s PG exec vs. worker 41,837 s since 12-11 23:32); normalized bucket JSON is 1.3–3× larger and 2–6× slower to decode than the Lua. Recommend not building as specified |
| 4.1 | Scheduler: guard/backpressure refusals are deferrals (retry 30 s, no failure count); a pause with no success for 30 min raises a job alert (`paused_since`, mig. 1036); root and tablespace volume guarded separately (`WC_VOLUME_PATH=/mnt/pgdata`, 5 GiB) and sampled (`server_health_sample.vol_free_mb`) | Claude | **deployed 2026-12-12 19:19** | worker `0405c7f8…`, ingest `bcd855ec…`, source `5ab73d93`; also ships Codex's compressed-archive reader to ingest (live ingest predated it) |
| 4.2 | **`daily_auctions` fails at the 45-min timeout every run** (30+ in a row; 2026-12-12 18:04 run: 290,016 rows, 6.4 GB WAL, `context deadline exceeded`). Fix: durable cursor per source/region/house, bounded commits (< 5 s), skip unchanged snapshots, progress kept across runs, `sched.ErrDeferred` on guard waits; 45-min timeout unchanged | Claude (daily-auctions session) | in progress | branch `claude/daily-auctions-bounded-71a1e9` |
| 4 | Server-wide PG budget: pools, heavy-query semaphore, temp, txn duration, locks, worker throughput | Claude (pg-resource-budgets session) | **deployed 2026-12-12 20:20**, not accepted | Per-role CONNECTION LIMIT + pool sizes (limits sum 32 of 100); worker logs in as non-superuser `wc_worker_su`/`wc_maint_su` (role setting `role=postgres`) so limits and timeouts bind; cross-process heavy semaphore (2 advisory-lock slots) + exactly-one bootstrap (`sched.HoldBootstrap`, `sched.Yield`); pressure admission (live temp ≥ 4 GiB, connections ≥ 80 %, ingest lock waits / overdue ingest, feed lag ≥ 2 min) defers heavy work and pauses background consumers; ingest never admitted through it; lock_timeout ingest 5 s ≥ maint 5 s ≥ worker 2 s; census window jobs now Heavy (so also disk-guarded). Tests on PG 16.16: `budget_test.go` (4), `TestRoleSettingsAndPrivileges`; role round-trip apply → rollback exact. Source `795657e6`, migration 1037 (§4, §6) |
| 5.1 | Public-route audit: every uncached route indexed reads only | Codex (items), Claude (census, guild, Forever equipment) | in progress | `pg_stat_statements` top web statements |
| 5.1a | Public-route temp spills: web statements with temp writes → indexed reads of incrementally maintained serving rows. Measured (log_temp_files, pid-correlated, since 12-10): `SavedItemNames` (professions market pages, `local_auction_snapshots` DISTINCT ON) 120 GB, 420 runs, every one cancelled at 10 s; `census_realm_rows` view (merge join filtering 7.2 M rows + 17 MB external sort, 1.9 s); `census_cnt_combo` C-collation sort (13 MB). Migration **3020** reserved. Not touching `serve/fresh.go`, `serve_page`/zone/realm-games (2.1), talent/gear (2.2), roster (2.3) | Claude (pg-resource-budgets session) | in progress | `serve_talent_page_rows` spill (1.1 MB/call) left to 2.2 |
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
| 2026-12-12 20:20 | Claude | Item 4 PG budget: wcworker + wcingest from `795657e6` (= `5ab73d93` + daily_auctions `830a6fca`/`b46b47b5`, live ingest at deploy, + budget `77d13034`); migration **1037** (sha256 `0427453c…2721`) by version/checksum + `apply-pg-budget.sql` (`71bcf3d9…a3ba`) in one transaction; pg_hba/pg_ident peer map `wcworker` (+3 lines), reload only, no restart; `/srv/wcstaging/env` `DATABASE_URL` user postgres → `wc_worker_su`, new `WC_MAINT_URL` (`wc_maint_su`); `worker-budget.env` + `WC_POOL_MAX=4 WC_MAINT_POOL_MAX=3 WC_HEAVY_SLOTS=2 WC_TEMP_BUDGET_GIB=4`. Restart cancelled one `census_seen_windows` and a 21-min `daily_auctions` run (resumable; next run ok). Artifacts, `before-state.json` (`e054900d…`), `rollback.sql` (`fa63e4bc…`), `*.before-budget`: `…/architecture-recovery/pg-budget/release/` | worker `0a9668eb…6496`, ingest `88c50c35…a99f` | `cd /var/lib/wowcensus-maintenance/architecture-recovery/pg-budget/release && python3 install-pg-budget.py --rollback` under the data-refresh lock: restores worker `0405c7f8…` / ingest `c54b8d0a…`, env files, pg_hba/pg_ident (reload), runs `rollback.sql` (exact inverse of every role change, drops `wc_worker_su`/`wc_maint_su`, deletes the 1037 row) |
| 2026-12-12 21:16 | Claude | 2.1 incremental freshness: wcworker from `4cd3f4fa` (go-native = live `795657e6` + freshness), migration **3012** (sha256 `4a134d91…15eb`) by version/checksum, 1.5 s lock timeout with retries; worker + ingest stopped for the migration only. Bootstrap change log (4,766 keys) drained in one 15 s run. Artifacts `…/architecture-recovery/serve-fresh/` (manifest, `pgss-before.csv`, `parity-*.txt`) | worker `942b43b5…5602` | `cd /var/lib/wowcensus-maintenance/architecture-recovery/serve-fresh && python3 install-serve-fresh.py --rollback` under the data-refresh lock: restores `0a9668eb…` and runs `rollback-serve-fresh.sql` (`a3a2db09…`; exact inverse of 3012, restores the 3011 input triggers and the 5-min timer; round-trip tested on PG 16.16). Note: later workers replaced this one, so roll back the newer release first |
| 2026-12-12 21:30 | Claude | Repair: the 3012 item bootstrap had counted 4 of 285 games (`LIMIT 1` over a hashed anti-join returned an arbitrary next game; tests ran on plans that kept index order) and dropped the other 281 `wc.serve_item_game` rows at 21:18. Restored by one REPEATABLE READ recount (285 games, 1,670,937 items = direct count); parity then 0 diffs on all six outputs. Item lists on cached pages could have been short for up to the cache TTL (21:18–22:30). Fix `0d99ff92` (reads the whole game list); latent on live because the bootstrap state is set | unchanged | none |
| 2026-12-12 21:34 | Claude | `marketlens_import.hourly_armory_queue` (ingest-only, no web reader) + its 2 indexes moved to `vol_pgdata`, 2 s lock timeout; locks held 3.8 / 2.9 / 2.2 s. Free on `/` 14.47 → 16.18 GB. Every job ok after. Log `…/production-integration/armory-queue-tablespace-move.log`. `history` (2.5 GB) not moved: 4.8 M index scans from web pages would fail for the ~30 s copy; move it only when the rolling bootstrap is ready to start | unchanged | `ALTER TABLE/INDEX … SET TABLESPACE pg_default` (needs ~1.9 GB free on `/`) |
| 2026-12-13 12:39 + 12:47 | Claude | Recurring web refresher timeouts. `md:retail:index` (`RaceWindows`): all-time race counts from `census_cnt_combo` (equal by construction; both drop zero rows), 7-day sums by per-pair index probe, one edge probe for both windows; old vs new output identical for all 8 editions on production; Retail 6.5 s → 0.7–2 s. `gear:retail`: one pass over packed rows (no record expansion, 17 passes → 1). `talents:retail`: same, 670 MB → 9 MB allocated at Retail scale; randomized parity tests vs. old functions. Built on web `3f1f12cd`; blue/green swap via standby :8095 (zero dropped requests). Next cycles: talents 48 s → 2.5–3.3 s, gear 13 s → 1.2–1.7 s, no `statement timeout`. Artifacts `…/architecture-recovery/timeouts-20261213{,b}/` | web `092377f4…06fcc1` | `cat …/timeouts-20261213b/ROLLBACK.txt` (restores `43f86e36…`; that dir's ROLLBACK restores `f3af2049…`) |
| 2026-12-13 14:31 | Claude | PG16 `wal_compression = lz4` (`/etc/postgresql/16/replica/conf.d/20-wal-compression.conf`, reload only). Before: full-page images 91% of WAL bytes (23 segments). First 11 segments after: 67%. `max_wal_size` 1 GB and `checkpoint_timeout` 5 min unchanged (extra pg_wal would sit on the root disk). Baseline LSN/stats: `…/architecture-recovery/wal-compression-enabled.txt`; judge WAL/hour over a comparable day | n/a | `rm …/conf.d/20-wal-compression.conf && sudo -u postgres psql -p 5433 -c 'select pg_reload_conf()'` |
| 2026-12-13 14:56 | Claude | Migration **3023** (`e2a3f9d2…a65a97`): the two `character_cleanup_evidence` trigger functions write only when the merged evidence changes (census trigger also skips Forever rows whose level/last_seen did not change); `tools/character-cleanup.py remote_record` skips unchanged rows. Replay before: 3 of 19,389 profiles and 46 of 15,432 census rows changed evidence, while the writes cost ≈930 MB WAL and ≈270 s since 12-11. After: 21,300 trigger calls wrote 21 kB WAL. Triggers kept (legacy bundle tools still read and write the evidence; no Go reader); all 1,117,021 rows preserved | n/a (functions only) | `…/architecture-recovery/cleanup-evidence-3023/rollback.sql` |
| 2026-12-13 15:09 | Claude | wcingest ack release + migration **3024** (`84faec04…72340c`): remote acknowledgements are queued only for `companion` uploads (receipts and dedup unchanged for every source); delivery index is now partial on `source='companion' AND sent_at IS NULL`. 12,733 never-sent internal ack rows (hourly-armory, professions, daily-auctions, discovery) deleted in 2,000-row batches after a CSV copy (`internal-acks-removed.csv.gz`) | `12f81482…756e` | `…/architecture-recovery/ingest-ack-20261213/ROLLBACK.txt` |
| 2026-12-13 15:16 | Claude | PG16 `max_wal_size` 1 GB → 4 GB, `checkpoint_timeout` 5 → 10 min (ALTER SYSTEM + reload). Before: 43 WAL-forced checkpoints in the 14:00 hour, each ≈540 MB apart, with lz4 FPIs still 67% of WAL bytes. pg_wal can grow to ≈4–5 GB on the root disk (24 GB free at change; worker guard 12 GiB) | n/a | `…/architecture-recovery/checkpoint-tuning-20261213/ROLLBACK.txt` |
| 2026-12-13 17:15 | Claude (Codex staging) | Web 303efda7 Forever professions fetch: Codex's staged `close-90da6a45/web.prof-fetch` on the 9f06d259 base, via Codex's guarded standby procedure (job `20261213-171432-prof-fetch-303efda7`, data-refresh lock, feed 27 at admission). Before: `prof:forever` failed with 57014 on every cycle since 14:21 (stale model, ≈18 statement timeouts/hour from go_replica). Standby `wc-prof-fetch` stored `prof:forever` in 23.5 s before traffic moved; zero failed public probes | web `cdedd126…c2c54dc9` | `cat …/close-90da6a45/ROLLBACK-prof.txt` (restores `9f06d259…`) |
| 2026-12-13 16:02 | Claude / Codex | Deployed cdae6ad0 in wcworker a3a777ad. Armory rebalance reads up to 20,000 indexed rows. First 398 production calls averaged 35 ms. Shadow off. | `5caa12ca…4b5fa` | `/srv/wcstaging/wcworker.before-a3a777ad` |
| 2026-12-13 14:25 | Claude | Guild page 500s (5 today: uncached `/mop/guilds/…`, `/retail/guilds/…`): `ClassicGuildArmorySpecs` Retail and default branches compared `char(12)` `public_id` with `text[]`, so a full table scan of `character_armory_profiles` (~1 GB, 6.2 s cold) on every roster miss. Now bpchar plus exact text check, as the Mists branch already did. Production old vs new on 300 IDs each: 0 diff; Retail 6.6 s → 0.25 s, default 1.5 s → 0.05 s. Blue/green via standby :8095. Artifacts `…/architecture-recovery/guildspec-20261213/` | web `9f06d259…73d41` | `cat …/guildspec-20261213/ROLLBACK.txt` (restores `092377f4…`) |
| 2026-12-13 13:59 | Claude | Migration **3022** `feed_ack` (`834995ca…f4b72`): locks its own leased rows in key order with SKIP LOCKED, then deletes rows still at the claimed version and releases changed ones; never waits on `feed_pending`. Today's 6 deadlocks were all `feed_ack` vs ingest statement triggers re-emitting `legacy_character` in no global order; one test run made ingest the victim. Scratch-DB test reproduced the old deadlock; new function: none, worker did not wait, held row stayed leased (re-claimed after the 2 min lease). | n/a | `sudo -u postgres psql -p 5433 -d marketlens -v ON_ERROR_STOP=1 -1 -f …/architecture-recovery/feed-ack-3022/rollback-feed_ack.sql` |
| 2026-12-13 14:20 | Claude | Maintenance restarts bounded: a held deploy/data-refresh lock defers only the first two windows; from the third, waits up to 3 h for the locks, then fails the unit (pending since `/var/lib/wowcensus-maintenance/restart-pending-since`). Timer `Persistent=true`, unit timeout 3 h 30 min. Stubbed test of all four paths on the server | script `7dbb4ec3…8f78` | previous script in git `c19f08db` |
| 2026-12-13 12:55 | Claude | Security-update restarts: `/etc/needrestart/conf.d/60-wowcensus-maintenance.conf` stops unattended-upgrades from restarting PostgreSQL, redis, nginx and WoWCensus units (updates still install). `wowcensus-maintenance-restart.timer` daily 08:30 UTC restarts only what needrestart flags: defers if the web-deploy or data-refresh lock is held; stops wcbind timer, worker and ingest; CHECKPOINT; restart; pg_isready; resume; site probe | n/a | `rm /etc/needrestart/conf.d/60-wowcensus-maintenance.conf; systemctl disable --now wowcensus-maintenance-restart.timer` |
| 2026-12-13 00:01 | Codex | wcbind-v6 `8ded1b6b` edition keyset seek. No migration or service restart. [Measurements, full hash and rollback](../recovery-evidence/binding-v6-2026-12-13.md) | `5ece70db…db05` | Restore wcbind.before6.service and daemon-reload. Preserve all cursors. |
| 2026-12-12 22:22–22:34 | Codex | Capture 2049 `aa02d85a`, independent wcbind-v3 `6ffa8b6d`, provenance 2050 `75640629`. New state on vol_pgdata. Both old services unchanged. [Checksums and measurements](../recovery-evidence/binding-production-2026-12-12.md) | `38388d7c…aab9` | `systemctl disable --now wcbind.timer`. After current invocation finishes, follow linked 2050 rollback. Keep 2049 queue and ledger. |
| 2026-12-13 00:23–00:32 | Antigravity | 2.2 incremental pack fold: integrated `wcworker` + `wowcensus` from `42730817` (`go-native 9e0530a7` + live 5.1a `0f14e969` + 2.2), migration **3013** (`88d5bc36…f623e6`), staged rollout under `/run/wowcensus-data-refresh.lock`: install (00:23, `serve_pack_pages` kept active, `published=false`) → bounded bootstrap finished 00:28 (225 MB storage, 15 GiB free) → live parity verified (`parity-live*.txt`, 7/8 exact hash + retail 0/0/0/0 outside in-flight queue) → `--publish` (00:31, 16 pages, HTTP 200 in 4.8–21.2 ms) → `--retire` (00:32, `serve_pack_pages` disabled + 4 pack-only 3011 triggers dropped). Artifacts: `…/architecture-recovery/serve-pack/` | worker `e4eee288…4959b`, web `3267d996…5c7c2` | `cd /var/lib/wowcensus-maintenance/architecture-recovery/serve-pack && flock -w 60 /run/wowcensus-data-refresh.lock python3 install-serve-pack.py --rollback` (restores worker `77282068…` / web `a4d5a5cf…`, runs `rollback-serve-pack.sql`, re-enables `serve_pack_pages` and 4 `job_input_*` triggers, removes 3013) |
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

**Direction (user, 2026-12-12): measured bottlenecks first.** The objective is
to remove systemic CPU, memory, disk, WAL and locking waste on production, not
to use the gaming PCs for their own sake. PC companion preprocessing (3) is
deferred and not required. Development priority, in order:
(1) production rolling membership bootstrap and publication (1.1/1.2);
(2) retire `census_seen_windows`, `census_realm_windows`,
`home_activity_windows` (2.4); (3) incremental `serve_page_fresh` deployment
(2.1); (4) incremental talent/gear and guild statistics (2.2, 2.3, 2.6);
(5) fix `daily_auctions` timeouts; (6) coordinated PostgreSQL resource budgets
(4); (7) production end-to-end acceptance (A1–A12).

**Follow-ups from the item 3 measurement (Claude, 2026-12-12, read-only).**

- *5,400 "uploads" a day vs. 65 saves in 48 h.* `companion_pull` counts
  receipts downloaded and verified per run, not new uploads. The companion API
  keeps listing receipts until they are acknowledged, and quarantined ones never
  are, so every successful run re-downloaded the same 22 (21 Auctionator files
  quarantined for missing region, 1 retail save with an unimplemented
  `population.census` section). Over 24 h the per-run count was 22 in 113 runs
  and 20–34 in 134 more; 211 runs pulled nothing, nearly all refused by the
  disk guard (before the volume). Real new companion imports in 24 h: 65
  `wowcensus_save_v1`, 0 add-on files. Cost of the re-downloads: ~2 s wall a
  run, small files, negligible CPU; skipping receipts whose submission is
  already in the spool or quarantined would remove it, but it is not a measured
  bottleneck. The 22 quarantined inputs need a source decision (repair or
  remote fail), not more pulls.
- *Repeated preparation of auction snapshots.* `ingest_chunks` already makes
  a resumed import skip committed chunks; only `Prepare` re-runs. Measured on
  the real 39 MB Forever snapshot `c6dc…` (160 chunks): envelope decode 89 ms +
  Prepare 250–265 ms on the PC, 80 MB allocated (estimate ~3–4× slower on the Go
  server, within wcingest's 384 MiB `GOMEMLIMIT`). In 24 h, 241 of 375
  snapshots had 43–157 chunks and each finished inside one slice (~15 s span),
  so re-preparation happens only after a yield or a failure. The observed repeat
  was `c6dc…` failing its final chunk (documents → jsonb over 3.5 s), which
  `claude/daily-auctions-bounded-71a1e9` `b46b47b5` fixes. A durable prepared
  plan would write ~the snapshot again into PG (WAL) to save ~1 s of CPU per
  resume, so it is not recommended; an unbounded in-memory cache isn't either.
  Revisit if production shows more than a few resumes per snapshot.
- *Local compute, where it pays.* Good fits: parity and statistical
  reconciliation (already on the PC's PG 16.16 with the production schema),
  reference replays, and archive verification — read-only on production, no
  second write path. Conditional fit: the 1.2 rolling bootstrap, *only if* it is
  computed from a consistent snapshot taken at a recorded change-log high-water
  mark, loaded as bounded keyed COPY batches (~1.05 GB state, WAL as for an
  on-box bootstrap) and then caught up by the normal consumer from that mark.
  That moves the bootstrap's reads and temp off production, but the snapshot
  export itself reads ~6.3 GB once. Decide on measured on-box bootstrap
  read/temp cost (Codex, 1.2). Poor fit: anything whose output must be
  re-derived from production state at write time (blank-realm placement,
  identity resolution), and routine ingest.

## 6. Production tracking (six stages)

Stages: **L** implemented locally · **C** tested on production-compatible
infrastructure (PG 16.16, production schema/collation/data sample) · **D**
deployed · **S** serving production traffic · **R** legacy computation retired
· **A** production acceptance passed.

| # | Item | L | C | D | S | R | A | Blocker |
|---|---|---|---|---|---|---|---|---|
| 2.7 | Collection reconciliation | yes | yes (sample) | yes 12-12 17:09 | yes | yes (census-consumer collection recount unsubscribed) | no | Bootstrap complete. Post-bootstrap production sample passed. A6 remains open. |
| 1.1 / 1.2 | Rolling membership + bootstrap | yes | pilot | yes | three editions | partial | no | Classic Progression private. Other editions await independent gates. |
| 2.4 | Windows → rolling engine | yes | pilot | yes | three editions | partial | no | Conditional skips only. Keep fallback for other scopes and certificate lapse. |
| 2.1 | `serve_page_fresh` incremental | yes | yes (PG 16.16) | yes 12-12 21:16 (`4cd3f4fa`, mig. 3012 `4a134d91…15eb`) | yes | **yes**: full `serve_refresh_zones` / `serve_refresh_realm_games` / item, pop, inspect GROUP BYs no longer run (functions kept only for parity checks) | no | 24 h measurement; next worker build must include `0d99ff92` |
| 2.2 | `serve_pack_pages` → incremental pack fold (mig. 3013) | yes (`go-native-antigravity-pack-guild`) | yes (PG 16.16, 25k-profile scale + rollback) | yes 12-13 00:23 (`42730817`, mig. 3013 `88d5bc36…`) | yes 12-13 00:31 (16 pages published) | **yes** 12-13 00:32 (`serve_pack_pages` disabled + 4 pack-only 3011 triggers dropped) | no | 24 h production observation |
| 2.3 / 2.6 | Guild roster and rescans (3014) | yes | yes | yes | yes | yes | no | Observe fold under normal ingestion. Retain publication marker. |
| 2.5 | Item-wear backfill | yes | count parity | yes | yes | yes | no | Observe incremental consumer after retirement. |
| 3 | PC ingestion preprocessing | partly | no | no | no | no | no | measured 12-12: server parse cost negligible, normalized JSON costlier; deferred, not required (user 12-12): no second ingestion path without a measured benefit |
| 4.1 | Deferred scheduling, pause alerts, volume guard | yes | yes (PG 16.16) | yes 12-12 19:19 | yes | — | no | 24 h observation |
| 4 | PG budget | yes | yes (PG 16.16; role apply/rollback round-trip) | yes 12-12 20:20 | yes | — | no | 24 h observation: deferral counts, census_apply 3.5 s timeouts, connections per role; `max_connections` 100 → 60 at next planned restart |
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

Retired so far: the collection recount inside the `census` consumer (2.7); the `serve_page_fresh` full refresh (2.1, 12-12 21:16). First 16 min after 2.1: 14 runs, 24 s total incl. the one-time 15 s bootstrap, 0 temp files, ~35 MB reads (old: ~23 s and ~320 MB temp per run, 57 GB temp / 280 GB reads / 4.8 GB WAL per 20 h top-level).

**Rolling bootstrap disk budget (1.2), superseded estimate.** Production counts: 8.72 M identities,
11.35 M legacy identities. Rolling state at the measured 128.57 B/identity:
~1.05 GB. Source indexes from 2039/2040/1032 (`rolling_location_identity_day`
on 4.5 M location rows ~0.45 GB; verified 3.9 M, Forever profiles 1.2 M, /who
0.4 M at ~30 B/row ~0.16 GB; merge-parent partial index small): ~0.62 GB,
built CONCURRENTLY one at a time (peak +~0.5 GB sort temp each). Bootstrap
WAL ~1.5–2 GB total, recycled at `max_wal_size=1GB`. Rollback needs nothing
extra while the legacy tables stay (they stay until A11/A12). Peak on `/`
~2.7 GB, persistent ~1.7 GB: from 16.8 GB free that leaves ~14 GB, ~1.2 GB
above the 12 GiB guard. Redistribution is complete. No further move
is planned. Use current capacity samples and the 4 GB max_wal_size setting
for admission. Measure actual canary growth and WAL before expanding.

**Build source.** Since 2.1 shipped (3012 applied 12-12 21:16), production
workers build from `go-native` at or after the live commit. The compact rolling
engine (draft 1035) in it is not wired into any binary; 1035 stays unapplied.

**Known test failures (pre-existing, unrelated to deployed changes; same on
`72ad3914`; root-causing claimed by Claude, session `pc-ingest-preprocess`, 2026-12-12):** `identity.TestNormalisationMatchesLegacyKey` on the Windows
PG 16.16 instance only (its database lowercases `Á` differently; production
C.UTF-8 gives the expected result); `armory.TestPublicIDTakeoverEvidenceAndStaleRetry`;
`dungeon.TestParitySampleFromMarketlensLocal` (Scholomance text in the local
fixture changed). `daily_auctions` on production has failed 30 times in a row at
its 45-minute timeout: open, unowned.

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

**4. PG budget: measured** (`go-site/deploy/measure-pg-budget.py`, two 30-min windows, 10 s samples,
isolated uncached origin crawled at 1 req/s; files `…/architecture-recovery/pg-budget/{before,after}.*`).
Not a matched comparison: the after window started 13 s after the restart (catch-up), committed 456
receipts / 387,916 rows vs. 182 / 618,534, and contains a full successful `daily_auctions` run (930 s,
407,768 rows; the before window's run failed). The daily_auctions release (`830a6fca`) went live 20 s into
the before window.

| Window (UTC) | Conns max (by role) | Lock waits / ingest waits / deadlocks | Temp | Live temp peak | WAL | CPU busy | Mem avail min | Feed lag max | Ingest overdue max | HTTP p50/p95/p99 |
|---|---|---|---|---|---|---|---|---|---|---|
| before 19:46–20:16 | 14 (postgres 7, go_replica 5, wc_ingest 4) | 0 / 0 / 0 | 6.94 GB | 532 MB | 2.51 GB | 81.4 % | 522 MB | 0 s | 42 s | 8 / 22 / 42 ms |
| after 20:20–20:50 | 18 (wc_worker_su 6, go_replica 5, wc_ingest 4, postgres 2, wc_maint_su 1) | 0 / 0 / 0 | 6.94 GB | 686 MB | 2.53 GB | 74.9 % | 1,267 MB | 5 s | 41 s | 8 / 25 / 47 ms |

PostgreSQL CPU 61 → 66 % of a core, wcingest 54 → 66 % (more receipts), worker 0.2 → 1.9 %; memory peaks
unchanged (PG 3.0 GB, web 0.5 GB, ingest 0.76 → 0.63 GB, worker 18 → 110 MB after restart). Budget locks held:
max 2; no job was deferred by the budget and none failed in the after window (all `wc.job.last_error` clear
at 20:51). No `too many connections` errors. The collection consumer's own 3.5 s `census_apply` statement
bound fired 5 times before and 18 after (11 in the first 11 min of catch-up, 7 in the remaining 19) — watch
in the 24 h observation. Found for 5.1: the web's `SELECT DISTINCT ON (item_id) item_id, name FROM
local_auction_snapshots …` hits the 10 s statement timeout ~20 times every hour all day, and public pages
spill up to ~800 MB temp per file (hence `go_replica` temp_file_limit 1 GB, not 256 MB).

What the budget does *not* change yet: heavy slots (2) equal the number of heavy-capable worker areas, so
they bind only when a bootstrap or one-off command joins; temp volume per day is the legacy jobs' (1.1/2.1/2.4).
Next: wrap the 2.1 and 1.2 bootstraps in `sched.HoldBootstrap` / `sched.Yield`; move the worker to plain
`wc_worker`/`wc_maint` once legacy jobs no longer need owner rights; `max_connections` 60 at a planned restart.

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

**Measured 2026-12-12 ~19:30 UTC (Claude, read-only), before building.**
Since 2026-12-11 23:32 UTC, `pg_stat_statements` execution time is postgres
(worker) 41,837 s, go_replica 7,297 s, wc_ingest 1,778 s. `wcingest` used
1.6 s of CPU in 14 min while ingesting. 48 h of receipts: 65 `wowcensus_save_v1`
saves (181,651 rows). PC profile of three real saves (2.8–6.6 MB Lua): parse
14–55 ms, Decode 37–47 ms, non-DB prepare 21–219 ms; their bucket JSON (the
`ingest_prepared_plan` form) is 7.0–8.6 MB and decodes in 90–166 ms. All three
were blank-realm Forever saves, whose placement reads production state and
cannot move to the PC. Conclusion: moving parsing off the server saves well
under 0.1 % CPU, and a normalized-batch endpoint would raise per-save CPU. The
server's CPU is the worker's legacy recomputation (1.1, 2.1, 2.4). Item 3 is
**deferred, not required** (user decision 2026-12-12, based on current
workload measurements); nothing was built or deployed. Companion parsing stays
in `wcingest`. Do not introduce a second ingestion path without a measured
benefit; revisit only if ingest CPU becomes a measured bottleneck.

## December 13 UTC recovery checkpoint

[Release ledger and acceptance gates](../recovery-evidence/closure-2026-12-13.md).
DEGRADED. Dictionary and item comparisons live. Guild shadow in progress,
rolling 2053 staged with 104 disabled triggers. No competing bootstrap.
Keep all three legacy window jobs enabled. Recheck coverage and guild
parity before publication. Final 24/72-hour observation has not started.
See [stabilization measurements](../recovery-evidence/closure-2026-12-13.md#stabilization-evidence-december-12-cst)
for overlapping resource counters, R2 retry evidence and remaining gates.
The [five queued R2 census saves](../recovery-evidence/closure-2026-12-13.md#r2-census-follow-up-december-13-utc)
were committed, acknowledged and verified on public pages. Retain the
older realm coverage exceptions separately. No change to cutover gates.

### December 13 UTC, cache and guild release

See [automatic invalidation evidence and rollback](../recovery-evidence/closure-2026-12-13.md#december-13-utc-automatic-census-cache-handoff).
3021 and 9aa1fe7d live. All 1,765 older candidate days accounted for.
One separate unplaced sighting stays excluded. Incremental guild counts
published at 03:19:52 with 618 changed guilds independently verified.
Legacy serve_guild_roster_active retired. Keep all three rolling window
jobs enabled pending coverage, validation and publication.

### December 13 UTC, collection closeout and gear refresh

See [collection replay and gear rollout](../recovery-evidence/closure-2026-12-13.md#collection-replay-and-gear-refresh).
The collection hold cleared. Preserve the automatic v6 ordering and the
Taiwan evidence hold. No rolling edition certified. Web 3f1f12cd uses
bounded gear reads. Three automatic Retail rebuilds succeeded by 12:49
UTC, closing the gear timeout incident. No new bootstrap or change to ingestion.

### December 13 UTC, Forever import

At 14:57 the timer picked up wcbind-v7 (7280e353,
`99db3ecfb5fd1877c001f0cd227a6d004092ac80e5513bf3cf75ea9f824fd238`).
See [batch evidence and rollback](../recovery-evidence/closure-2026-12-13.md#forever-profile-import-december-13-utc).
No restart or migration. The bulk profile changes take precedence over
historical slices. Missing verified owners remain visible and eligible
for peer rechecks. Preserve the foreground queue guard.

### December 13 UTC, Go database protection and foreground lag

- [x] Installed [catalog and filesystem monitoring](../../go-site/deploy/capacity/README.md).
  At 15:20 UTC the root had 24,643,780,608 bytes available and vol_pgdata
  29,650,624,512. Keep the existing admission thresholds. The 9 GiB/day
  projection spans migration. Wait for three complete settled days.
- [x] Applied 2055 (71c225ee) after a PG16 randomized comparison. The
  Armory contribution lookup uses the existing identity and profile keys.
  Pending armory_spec fell from 5,068 to one by 15:13:04 UTC. For regression
  review compare the prior function in 1009 with the guarded migration.
  No binding cursor reset. At 15:19:45 UTC the change queue still had
  233,015 pending tickets, separate from 645,838 historical examinations
  and 615,757 bindings. Keep incoming changes ahead of historical work.
- [x] Physical backup 20261213T145717Z of writable Go PG16 restored
  and verified at 16:25:20 UTC. See evidence below and the
  [recovery procedure](../../tools/go-recovery/README.md).
- [ ] Rolling capture, publication, legacy job retirement and post-cutover
  observation remain open. All three legacy windows were healthy at 15:20.

### December 13 UTC, change lane and recovery checkpoint

- [x] Preserve the [discovery comparison and cost estimate](../recovery-evidence/discovery-2026-12-13.md).
  The eight dated PHP totals are separate from live Go and from census
  survivors. No roster replay or homepage count change.
- [x] Go-only bundle pacing in cd100f94. The older uploaded bulk code
  produced a feed spike above 100,000, then the five-minute age guard.
  Submission checks recovered at 15:34:20 and 15:40:41 respectively.
  Verify future uploads use the paced version. Keep both safeguards.
- [x] Staged 2056 at 15:52 UTC. Scoped admission is still off. No
  edition passed all source coverage gates at inspection.
- [x] 2057 alone retained the name type's C collation. 2058 (eb1738ff)
  explicitly uses the index collation. First 544 production trigger calls
  averaged 0.494 ms and five shared hits versus 87.896 ms and 8,263.
  wcbind-v8 (1924a6ad) entered on the existing timer at 15:54 UTC.
  SHA-256 9cdb0c972956253eb18c56bad27554cc29183e6f1365903f914cae94c92b781a.
  Limit eight normal profile changes per transaction, same survivor,
  event and quarantine checks. For rollback disable only the
  80-profile-page.conf override and reload systemd for the next timer
  run. Keep checkpoints, audit and review rows. Function rollback requires
  a reviewed forward migration using the 2049 definition. Expect slower
  ticket clearance. Nine PG16 binding tests, 26 rolling, 16 scheduler
  and all feed tests passed locally.
- [x] [PC backup schedule and alerts](../../tools/go-recovery/README.md)
  registered. First native capture ended at 23E/5650D670 on timeline 2.
  Temporary slot and login gone. The copy predates 2056–2058. Check the
  migration ledger and capacity schema before restoring service.
  Do not count a completed transfer as a restore.

### December 13 UTC, 16:02 worker handoff and storage

- [x] [First full catalog interval and fastest 20 objects](../recovery-evidence/storage-hour-2026-12-13.md).
  Keep the five-minute alerts and hourly snapshots. No steady baseline yet.
- [x] At 15:57 UTC, repeatable-read EXCEPT ALL as wc_web matched eight
  home, 3,493 seen/cohort and 78,027 realm fallback rows both ways.
  This does not certify the shadow.
- [x] At 16:02:21 UTC wcstaging-worker moved to a3a777ad, SHA-256
  5caa12caf9656135aadd63c344a8cb575628896e137a8df65c2ac97d88e4b5fa.
  Prior 4d6c47eb retained as /srv/wcstaging/wcworker.before-a3a777ad.
  No live feed lease or census, serving or maintenance job lease at
  admission. The prior Armory sample count consumed 37.15 query seconds
  across 45 calls in 43.6 seconds. First 160 bounded calls averaged
  45.2 ms. Preserved disk probes, heavy slots, temp budget and all
  previous consumers. Worker run mode only. Do not use its embedded
  migration set for later migrations. No change to wcbind or ingestion
  units at handoff. No rolling capture or legacy skips. For rollback,
  confirm no later release or shadow activation, check leases, atomically
  install the previous binary and restart only wcstaging-worker.

### December 13 UTC, first verified production recovery

- [x] PC generation 20261213T145717Z contains the base, vol_pgdata
  5867957, streamed WAL, source inventory, configuration and manifest.
  Six files total 22,010,192,938 bytes. SHA-256 of SHA256SUMS matched
  the independent wc_capacity.backup_status receipt at 16:25:20 UTC,
  396beec5e55d61fcd3fea9707cd80da239d376cef29aee61a006ea9ffd68fac6.
  Physical recovery covers timeline 2 through the backup end only.
  Reapply later migrations and replay later inputs under the recovery
  procedure before resuming service. No ongoing WAL archive.
- [x] First attempt interrupted by PC memory pressure before startup.
  Failure alert reached the outbox with a delivery ID. Retried the same
  capture under a 1.5 GiB cgroup with direct loop I/O. All archive hashes,
  PG16 manifest checks and WAL parsing passed. Private socket PG16.16
  replayed 23C/66BBC778 to 23E/5650D670 in 468.31 seconds. Consistent at
  16:25:08. All 13 marketlens visibility maps implicated in 39 replay
  warnings had zero invalid visible or frozen tuples after recovery.
- [x] Valid and ready indexes. 128 primary key matches each on auction
  snapshots and hourly Armory queue on the remapped volume, observations
  and canonical identities on default storage. 128 of 128 audited source
  owners matched 128 survivor roots. Eight home editions tracked 8,787,217
  at the restored snapshot. Historical checkpoints matched 645,838 examined
  and 615,757 bound. Private role removed on the copy, server stopped
  cleanly, scratch released and reopened empty for a mount test, then
  closed. LATEST and VERIFIED present. No former backup relocation.
- [ ] Check first scheduled run December 14 at 02:15 Chicago. Requires
  signed-in operator and authenticated forward. Preserve this verified copy
  until the next passes. Daily task, local freshness check and independent
  36-hour server alert enabled. See 931ee282 and ed34a52b.

### December 13 UTC, pre-publication observation

- At 16:14 loopback homepage returned 15/15 HTTP 200, median 76 ms,
  maximum 176 ms. Both worker and web had zero restarts since launch.
  At 16:25 UTC 103/103 companion imports acknowledged in 24 hours,
  zero unsent. These samples cannot substitute for A1–A12.
- dbb8c60b observed on a new upload. Five old batches spanned 27.64 s
  from first to last receipt. The indexed age probe averaged 0.245 ms
  on the first 12 calls. The pending queue fell from 212,060 at 16:20:46
  to 207,052 at 16:25:50 as bulk writes eased. Five minutes through
  16:25:42 yielded 4,984 decisions, 4,976 bound, eight unresolved and
  five deferrals. No historical cursor reset. Enabled unvisited estimate
  7,333,915 plus 3,558 held Taiwan. All eight editions still have open
  required slices. No release rows. Preserve all three legacy jobs until
  coverage, concurrent change, expiry, parity and fallback gates pass.

### December 14 UTC, production review and item-wear retirement

[Production measurements, decision gates, rollback and remaining work](../recovery-evidence/production-review-2026-12-14.md). This checkpoint supersedes the earlier roster hold and identity counts.

- [x] At 02:01:08 seven editions had closed every required walk. History examined 2,019,210 of 7,983,311 planned targets, bound 1,443,946, left 575,166 unresolved and classified 98 ambiguous. Enabled unvisited estimate 5,957,843, plus 3,558 held Taiwan. Keep completed ranges closed.
- [x] Verified the fresh computation is incremental despite its old name. Pack and legacy guild schedules are disabled. The old roster cursor is idle. Do not rerun these bootstraps.
- [x] At 01:47:10 retired the completed item-wear timer under data-refresh in job `20261214-014714-retire-wear-backfill`. All 91,442 count groups matched. Seven cursors and the active Armory consumer were preserved. Incremental writes continued after retirement.
- [x] Superseded by the verified population pilot below. The original eight full-coverage holds remain historical evidence.
- [ ] Retain all three schedules for fallback and other editions. Do not renew expired certificates without parity.
- [ ] A11/A12 have not started. Observe 24 and 72 hours after final validated systemic cutover. Keep A1–A10 open pending evidence. No closure claim.

### December 14 UTC, verified population pilots

[Production counts, deployment records, numerical parity, expiration, costs and rollback](../recovery-evidence/verified-pilots-2026-12-14.md)

- [x] Replace the zero-review gate for explicitly verified character counts with disclosed source coverage. Keep unresolved evidence and legacy fallback. Pending changes, gaps and incomplete required inputs still block affected scopes.
- [x] Hardcore and SoD passed verified seen, exact-hour home and game-specific realm checks. Public Cloudflare HITs matched origin counts and disclosure. Conditional skips active. No global schedule disabled.
- [x] Start Classic privately without moving the shared cutoff. Leave Forever v8 automatic. Same-evidence source updates no longer reopen settled tickets.
- [ ] Revalidate at the UTC day boundary, confirm real incremental changes and sustained savings. Continue edition by edition. Keep Taiwan held and investigate the Forever datasets gap before its release.
- [ ] Close only after all eligible frozen keys have decisions or documented holds, material coverage is visible, active scopes pass parity and fallback, redundant legacy work stops and A1–A12 pass. No historical perfection requirement.

### December 14 UTC, automatic verification

[Production release, real Armory changes, automatic expiry checks and performance](../recovery-evidence/rolling-renewal-2026-12-14.md). This supersedes the pilot's manual daily renewal instructions. The public notices were removed at the owner's request. Keep coverage evidence internally.

- [x] Classic passed independent seen, home and realm comparisons. Hardcore, SoD and Classic passed the post-import comparison and public cache verification.
- [x] Migrations 2066–2067 and the worker are live. Check one standard edition at a time on the expiry schedule, renew only prior verified routes, and roll back on failed readiness. First 96 raw probes passed.
- [x] Start Classic Progression with automatic guarded follow-up for Classic Beta, MoP Classic and Retail. Job 20261214-041855-standard-editions-rollout. No second admission process.
- [ ] Verify the first UTC rollover from job 20261214-042235-verify-utc-boundary. Confirm sustained per-edition cost and all remaining releases before permanently retiring recounts. Preserve pruning and rollback.
- [ ] Forever remains on v8. Retain the dataset gap and post-cutoff keys until reconciled. A11/A12 cannot use pre-cutover history.

### December 14 UTC, daily discovery

- [x] [PC calculation and first public result](../recovery-evidence/daily-discovery-2026-12-14.md).
  Migration 2068 and web 1828962e, PC runner 4d6c2798. One snapshot
  tuple, eight editions, 25,314,529 discovered as of Dec 13 15:51:22 UTC.
  Origin and Cloudflare HIT verified. Keep live wc.read_home independent.
  This does not certify any rolling edition or replace any source evidence.
- [x] Discovery freshness check installed on the capacity timer. Both
  Windows tasks enabled. Backup 02:15 and discovery 04:45 Chicago time.
- [ ] Verify first unattended generation, independent restore, retention,
  discovery publication, visible date and alerts. Both tasks share the
  existing 08:30 PC follow-up. Never count a manual run as unattended.

### December 14, 15:18 UTC, standard rollout review

- [x] Job 20261214-041855-standard-editions-rollout ended at 15:17 UTC
  with two holds. Five rolling releases are recorded, including Classic
  Progression and Classic Beta. This does not certify every facet.
- [ ] MoP Classic capture is frozen. Identity 8861529 exceeds the shared
  cutoff 8856102 (migration 2064). Retail completed private bootstrap
  but has three gaps in character_location_observations (2160641) and
  character_observations (2160641, 2160651). Preserve evidence and the
  Forever datasets hold. Do not advance the cutoff or rerun admission
  unchanged. Keep all three legacy schedules and defer A11/A12.
- [x] 14–15 UTC hourly samples showed 280,640 fewer remaining keys
  (1,687,041 left). Binding, pull, import and ack were active. Root
  warning persists at 16.82 GiB free, volume 22.86 GiB. Retained WAL
  increased 1.14 GiB in that hour with unchanged spool allocation.
