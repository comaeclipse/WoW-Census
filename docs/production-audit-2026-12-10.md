# Production work and write-amplification audit, wowcensus.io (162.243.9.180), 2026-12-10

Read-only. Nothing was reset, reconfigured or benchmarked.

**Sources:**
- `pg_stat_statements`: cumulative since 2026-11-16 17:53 UTC (24.1 days). `track=top`, so the statements inside a function count toward the function's call.
- `pg_stat_user_tables`, `pg_stat_wal`, `pg_stat_bgwriter`: cumulative since 2026-11-05.
- `pg_stat_database`, `server_health_samples`.
- The job scripts and SQL function bodies.
- The heavy-job and data-refresh logs.
- One 16 MB WAL segment decoded with `pg_waldump --stats`.
- A passive `pg_waldump --follow` trace from 18:40 to 19:45 UTC, attributed per table.
- A before/after snapshot of `pg_stat_statements` from 18:58 to 19:46.

**Labels:**
- **M** = measured.
- **E** = estimated from measurements.
- **A** = assumption.

## 1. Headline numbers

| | Value | |
|---|---|---|
| WAL since 2026-11-05 | 1,847 GB in 35 days = 53 GB/day | M |
| WAL today, 04:50→18:58 UTC | 82.9 GB in 14.1 h = 140 GB/day pace (replica LSNs) | M |
| WAL in a quiet hour (18:40→19:37) | ~0.4 GB/h ≈ 10–12 GB/day | M |
| WAL in an Armory-import burst (19:37→19:45) | ~1.5 GB in 8 min | M |
| WAL by statement since 11-16 | 1,119 GB | M |
| Full census rebuilds (`CREATE TABLE census_*_next` + their indexes) | ≈ 640 GB = **57 %** of statement WAL | M |
| `population_sweep_queries` single-row inserts (statement trigger fan-out) | 110 GB = **9.9 %** for 141,538 rows (≈ 800 KB of WAL per row) | M |
| Armory profile/snapshot upserts (all variants) | ≈ 90 GB ≈ 8 % | M |
| `characters` upserts | ≈ 40 GB ≈ 3.5 % | M |
| Temp files, lifetime | 7.5 TB | M |
| Temp files on 12-09 | 128 GB | M |
| Temp files on 12-10, first 18.7 h | 392 GB | M |
| DB execution time on 12-10 | 18.7 h in 18.7 h of wall time: one of the 2 vCPUs saturated by SQL alone | M |
| Disk reads on 12-10 | 2.75 TB in 18.7 h. The 51 GB database cannot be cached in 4 GB RAM; every full scan goes to disk. | M |
| Checkpoints since 11-05 | 12,365 (one every 4.1 min); 2,979 (24 %) forced by `max_wal_size` | M |
| Full-page images since 11-05 | 141.7 M | M |
| Full-page images as a share of WAL bytes | at ~6–8 KB each ≈ 45–60 % of all WAL bytes | E |
| Full-page-image share in the census-time segment | 81 % | M |
| Full-page-image share in the quiet-hour trace | 10 % | M |

**Config (M):**
- `checkpoint_timeout=5min`, `max_wal_size=1GB`, `wal_compression=off`, `full_page_writes=on`.
- `shared_buffers=640MB`, `work_mem=16MB`, `maintenance_work_mem=128MB`, `temp_file_limit=6GB`, `jit=on`.

**Conclusion:** most of the work and WAL is recomputation of whole derived tables and whole-table scans, not incoming data.

The incoming data itself is small:
- 30–80 k changed characters per census pass (M, from the build logs).
- 400 Armory characters per 15 min (M).

Most of the cost follows the size of the database, not the volume of changes.

## 2. Scheduled jobs

These are wall times from the logs over the last 24–48 h, and DB-side figures from `pg_stat_statements`.

### 2.1 Census refresh
**Runs:** `wowcensus-data-refresh` (cron, every 5 min) → `build-census-cache.php` → `wowcensus-rollout`.

1. **Frequency:** a pass runs when there is a new import (no more than one per 15 min), or every 180 min while `census_dirty` has rows. There were 14 passes today (M).
2. **Time:**
   - The build takes 177–922 s, typically 250–450 s (M).
   - "Rebuilt in" with lock waits is 341–7,506 s (M).
   - The rollout afterwards renders the 100 busiest pages and takes 542–1,442 s, holding the shared lock (M).
3. **Rows:**
   - The delta part is proportional to changes: 519 → 212,101 changed characters, finishing in seconds (M).
   - Every pass then rebuilds `census_combos`, `census_race_windows`, `census_guild_counts` (937 k rows), `census_zones` and `census_latest` from scratch. Each is a separate full scan of `census_characters`, reading ~3.5 GB per scan, ≈ 14 GB per pass (M).
   - Every 3 h it also rebuilds `census_seen_rows` (393 s) and `census_realm_rows` (317 s) (M).
   - A pass with **519 changed characters took 872 s**; the delta itself took 0.2 s (M).
4. **WAL:**
   - Historically ≈ 640 GB of full rebuilds (M).
   - Incremental passes are smaller per pass; `census_guild_counts` alone writes ~105 MB per pass (M).
   - The VACUUM after each pass writes another ~320 MB per pass (M).
5. **CPU and disk:** the slow tables account for ~700 s of single-core time every 3 h, and the other aggregates ~100 s per pass (M).
6. **Necessary?** The delta is necessary. The aggregate rebuilds are not: they are sums over characters and can be maintained by adding and subtracting the changed characters' old and new rows.
7. **Change:**
   - Maintain every aggregate as counters updated from the delta (the old row is subtracted, the new row added) in the same transaction.
   - Compute `seen_rows` and `realm_rows` per realm only for dirty realms.
   - Drop the 3 h and 6 h "slow"/"extras" cadences.
   - Replace the rollout render with purging the changed pages only; the Go cache renders on demand.

### 2.2 `census_dirty` change tracking (triggers) + `wowcensus-census-dirty-compact` (every 10 min)
1. **Frequency:** every write to `characters`, `character_observations`, `character_location_observations`, `population_sweeps` and `population_sweep_queries`.
2. **Rows:** 172 M inserts into `census_dirty` (lifetime) (M).
   - The triggers on `population_sweep_queries` and `population_sweeps` join `character_location_observations` for every inserted query row. 258,920 single-row inserts touched 982 M buffers and wrote 110 GB of WAL (M).
   - The `characters` update trigger marks a character dirty even when the upsert changed nothing (A for the rate; M that there is no guard).
   - The cleanup job then deletes duplicates and rewrites the table above 256 MB.
3. **Necessary?** Change tracking is. The fan-out and the no-op marking are not.
4. **Change:**
   - Mark dirty only `WHERE old IS DISTINCT FROM new`.
   - Batch the sweep-query inserts.
   - Key dirtiness by (edition, realm, character) without duplicates: `INSERT … ON CONFLICT DO NOTHING` on a primary key instead of an append log plus compaction.

### 2.3 `wowcensus-hourly-armory` (every 15 min)
1. **Frequency:** 96 runs/day.
2. **Time:** ~6 min wall; 14 s client CPU; 55 MB RAM (M).
3. **Rows:** up to 400 characters plus their pages per run (M).
4. **WAL:**
   - The Armory profile/snapshot upserts (this job, the discovery jobs and the Armory crawlers) total ≈ 90 GB since 11-16 (M).
   - In the 19:37–19:45 burst, 464 MB came from `character_armory_profiles` and 520 MB from `character_pull_receipts` (M).
5. **Necessary?** Fetching is. Rewriting unchanged data is not:
   - Every upsert rewrites the whole row, including the JSON, when `fetched_at` is newer, whether or not anything changed (M, from the statement text).
   - In a sample of 254 consecutive Forever snapshot pairs (M), equipment and specs were identical in **100 %**, statistics and achievements in 77 %, and **30 % had no change at all**.
   - `forever_armory_items` has received 4.8 M updates for 9,137 rows. Item definitions are near-static (A), so ≈ 99.8 % of those updates were no-ops (E).
6. **Change:**
   - Hash each fetched document. Write only when the hash differs; otherwise update a narrow `checked_at` (better: a separate small `armory_fetch_log`).
   - Upsert items with `DO NOTHING`, or only when the hash changes.

### 2.4 `wowcensus-armory-spec-counts` (hourly at :41, but waits for the shared lock)
1. **Frequency:** hourly; it actually starts 15–25 min late because of the lock (M).
2. **Time:** 631–948 s, average 681 s (M).
3. **Rows:** three functions.
   - `armory_census_add(400000)`: 44.6 s mean, 10 GB of buffers, 2.1 GB of temp per call. It anti-joins all 2.8 M profiles against 3.9 M `armory_census_checked` rows every hour to find the new ones (M).
   - `refresh_armory_spec_counts`: 57 s, 10 GB of buffers. It fully scans profiles and the `character_armory_slim` JSON to produce ~a few hundred counts, then `DELETE` all and reinserts (M).
   - `refresh_guild_roster_active_counts`: **643 s, 370 GB of buffer touches and 7.8 GB of temp per call** (M).
     - It expands every guild roster's JSON members, joins every profile, and scans `characters` since a fixed date of 2026-09-23.
     - It then deletes and reinserts ~200 k rows. That is 2.8 M inserts and 2.7 M deletes so far (M); 57 MB of WAL in the traced hour (M).
4. **WAL:** small per run (~150 MB), but the temp and read cost is very large.
5. **Necessary?** The outputs are. The hourly full recompute is not.
6. **Change:**
   - `armory_census_add`: process only profiles inserted since the last high-water mark (sequence or `fetched_at` cursor). That removes the anti-join.
   - Spec counts: maintain counters on profile insert and update (old spec −1, new spec +1).
   - Guild active counts:
     - Store roster members typed, one row per member, at fetch time.
     - Keep a per-member "last active" value.
     - Recount only rosters whose membership or member activity changed.
     - Use a rolling window instead of a fixed date.

### 2.5 `wowcensus-forever-class-profiles` (hourly at :42)
1. **Frequency:** hourly.
2. **Time:** 226–371 s, average 240 s; 28 s PHP CPU; 283 MB of PHP RAM (M).
3. **Rows:** reads every Forever inspect plus the Armory talent rows for 9 classes into PHP, then writes **one JSONB row** (M). It then renders 9 pages and purges them at Cloudflare.
4. **WAL:** tiny.
5. **Necessary?** Only when Forever talents change, and those change rarely: 100 % of the specs sample was unchanged (M).
6. **Change:**
   - Run on talent change (dirty flag), not hourly.
   - Store the result typed per class and talent, not as JSONB. That also breaks the "database, not JSON" rule today.
   - Better: incremental counters per (class, talent, rank).

### 2.6 `wowcensus-home-observations` (00/06/12/18 at :23)
1. **Frequency:** 4/day. There have been 857 calls since 11-16, because it was more frequent earlier (M).
2. **Time:** 468–1,046 s, average 622 s (M); 271.7 s mean in SQL.
3. **Rows, per call (M):**
   - 94 GB of buffer touches, 11 GB read from disk, 2.6 GB of temp.
   - **16.4 % of all DB time** (64.7 h since 11-16).
   - Once a day it TRUNCATEs and reloads `homepage_observation_base` (8.7 M rows). That accounts for 1.0 B lifetime inserts into a table that has never had more than ~9 M rows.
   - Each run also rescans everything to produce ~8 output rows (per edition: tracked, seen 7 d, prior 7 d, a 14-day array): every Armory profile, 14 days of snapshots, every roster's JSON, all discoveries, and every seller's history JSON.
4. **WAL:** ~5.5 MB per overlay run (M). The daily baseline reload is ≈ 1 GB+ (E).
5. **Necessary?** The 7 d / prior 7 d / 14-day counts are. Recomputing them from all history is not.
6. **Change:**
   - Keep `identity_day(source_game, identity, day)`, written when an observation arrives (`ON CONFLICT DO NOTHING`), plus `daily_counts(source_game, day, n)` incremented only when a row is new.
   - 7 d, prior 7 d and the 14-day series are then sums over 14 rows. Days age out by simply not being summed.
   - Drop the old daily rows with a dropped partition, not a DELETE.
   - That removes the baseline, the overlay and the 6-hourly job.

### 2.7 `wowcensus-auction-retention` (daily at 09:20)
1. **Frequency:** daily.
2. **Time:** 60 s on the last run, after the backlog was cleared (M).
3. **Rows:**
   - Every night it scans ~38 days of `local_auction_snapshots` and `history` per realm with `row_number()`, although only the one day that crossed the 7-day line can have changed (M, from the function body).
   - It then VACUUMs 4 large tables (M).
4. **WAL:** the deletes plus the VACUUM; not separable in the trace (A: small now).
5. **Necessary?** Retention is. The 38-day rescan is not.
6. **Change:**
   - Partition `local_auction_snapshots` and `history` by day or month.
   - Retention becomes: compact one day-partition into the monthly table, then drop it. That needs no DELETE, no VACUUM and creates no bloat.

### 2.8 Daily API jobs
| Job | Time | Client CPU | Notes |
|---|---|---|---|
| `daily-auctions` (04:35 CT) | 17 min | 34 s | M |
| `daily-professions` (05:05) | 4.5 min | 14 s | M |
| `raiderio-discovery` (05:20) | 148 s | – | M |
| `blizzard-discovery` (05:35) | 212 s | 8 s | M |

**`raiderio-discovery` detail (M):** its `WITH discovered AS (…)` statement takes 11.8 s mean and has written 354 GB of temp in total.

**Necessary?** Yes: these jobs fetch new data.

**Change:** set-based dedupe against an index, not a hashed full-table diff; stream inserts with `DO NOTHING`.

### 2.9 Housekeeping
- `health-sample` (5 min), `disk-guard` (1 min), `prune-releases`, cert renew: negligible (M).
- `disk-guard` only exists because jobs spill gigabytes of temp.

## 3. Not jobs, but the biggest load: page rendering against raw tables (M)

| Query (PHP, role `wowcensus`) | Calls | DB time | Disk read | What it is |
|---|---|---|---|---|
| Armory talent/gear sweeps: newest 20,000 characters per edition, 500 per page, with JSON expansion | ~675 k | **≈ 115 h (28 % of all DB time)** | ≈ 6.8 TB | Rebuilt on every uncached talents/gear render outside Forever |
| `SELECT last_login_at … ORDER BY last_login_at DESC OFFSET 19999` | 28.7 k | 7.5 h | 5.2 TB | The cutoff for those sweeps |
| `SELECT COUNT(*) FROM characters WHERE source_game=$1` | 11.2 k | 4.9 h | 4.8 TB | A total recomputed per render |
| Retail saved item names (`DISTINCT ON (item_id)` over `local_auction_snapshots`) | 499 | 6.1 h | 1.4 TB (+675 GB temp) | Recomputed per render |
| Forever talent/gear source queries | 3.1 k | 19.9 h | 3.7 TB | Partially precomputed since 12-01 |

**Change:** precompute per edition when that edition's data changes, into typed tables, the way Forever's talents and gear already are. Pages then read a few KB.

## 4. Cross-job redundancy (M, from the function bodies)

- **`character_armory_profiles` (2.8 M rows) is fully scanned by four separate jobs:** `armory_census_add` (hourly), spec counts (hourly), guild profile active counts (hourly) and the homepage overlay (6-hourly). The page sweeps also read it.
- **Guild roster JSON is expanded member-by-member twice:** by `refresh_guild_roster_active_counts` (hourly) and by the homepage overlay (6-hourly). Neither stores the result.
- **`census_characters` is scanned once per aggregate per census pass:** combos, race windows, guild counts, zones, latest, and every 3 h seen rows and realm rows. That is 5–7 full scans of the same 3.5 GB table when one grouped pass, or none with counters, would do.
- **Census "seen" logic and homepage "observations" both derive per-character activity days from the same observation tables:**
  - the census tables (`census_seen`, `census_sightings`);
  - `home_observation_add_census_rows`, from the same `characters`, `character_observations` and `character_location_observations`.

  One shared `identity_day` table would serve both.
- **Last-login information is kept in three places,** each with its own upsert path: `character_armory_profiles.last_login_at`, `guild_roster_activity`, and `forever_armory_profiles`.

## 5. Bloat and indexes

**Table bloat (E, from a `pg_stats` width estimate):**
- Moderate on most tables: 6–25 %.
- High on `forever_armory_equipped` (54 %), `character_armory_equipped` (58 %) and `items` (37 %). These are delete-and-reinsert patterns.

**Indexes (M):**
- Indexes are larger than the heap on `characters`: 3.7 GB of indexes vs 3.1 GB of heap.
- Rarely used large indexes:

| Index | Size | Scans |
|---|---|---|
| `external_verified_characters_blizzard_id` | 160 MB | 3 |
| `character_pull_receipts_received` | 102 MB | 12 |
| `census_dirty_key` | 85 MB | 217 |
| `character_armory_profiles_last_login` | 127 MB | 405 |
| `idx_character_location_observations_zone` | 275 MB | 10,924 |

Each one is written on every insert.

## 6. Configuration (M) and what to change

**Checkpoints:**
- `checkpoint_timeout=5min` and `max_wal_size=1GB` make a checkpoint run every ~4 min.
- Every first touch of a page after a checkpoint writes a full 8 KB image.

**Change:**
- `checkpoint_timeout=30min`, `max_wal_size=8GB` (bounded by disk), `wal_compression=lz4`. On FPI-heavy WAL this typically halves bytes or better (A).
- `jit=off` for this OLTP-plus-batch mix (A: JIT compile costs on the big analytic queries).

These are multipliers. The structural fixes above remove the work itself.

## 7. Derived tables that can go

| Table | Replace with |
|---|---|
| `homepage_observation_base`, `_base_histogram`, `_base_version` | Daily counters (§2.6) |
| `census_dirty` as an append log, plus its compaction cron | A deduplicated key set (§2.2) |
| `forever_class_profile_rollup` (JSONB) | Typed per-class talent counts (§2.5) |
| `armory_census_checked` (3.9 M rows) | A high-water mark (§2.4) |
| `guild_roster_active_counts`, `guild_profile_active_counts` delete-and-reinsert | Incrementally maintained counts (§2.4) |
| `census_seen_rows` / `census_realm_rows` "slow" rebuilds | Per-realm counters (§2.1) |

## 8. Target architecture: cost follows incoming changes

1. **Ingest writes only what changed.** Hash-compare fetched documents, use `IS DISTINCT FROM` guards on every upsert, and batch inserts.
2. **One change feed.** Every ingest writes deduplicated (edition, realm, character) keys.
3. **One incremental worker** (`wcworker`, Go) consumes the feed in batches and, for each changed character:
   - subtracts its old contribution and adds its new one to every counter table: combos, race windows, guild counts, zones, realm rows, spec counts, class talent counts, guild active counts;
   - updates `identity_day` and the daily counters.

   Each table is read once per batch, not once per aggregate.
4. **Rolling windows** come from daily counter rows. Aging out means a sum skips the old day, and old partitions are dropped.
5. **Partition** the append-only history (`local_auction_snapshots`, `history`, `character_observations`, `character_pull_receipts`, the Armory snapshots) by time. Retention becomes `DROP PARTITION`.
6. **Pages read precomputed rows only.** Publishing purges the changed URLs, and no rollout re-render is needed.
7. **Postgres settings:** longer checkpoints and WAL compression.

**Expected effect (E):**
- Census-side WAL and temp drop by about two orders of magnitude. A 500-character change costs seconds, not 15 minutes.
- Hourly jobs fall from ~15–25 min of a vCPU to seconds.
- The 4 GB / 2 vCPU droplet is then dominated by page reads, which the precompute in §3 removes.

## 9. Not measured

- WAL attribution per job inside import bursts. The trace window caught one Armory burst (§2.3) but no census pass with a large delta. Those figures come from cumulative `pg_stat_statements`.
- The exact share of `characters` upserts that changed nothing. There is no guard, so this would need either sampling the import input or adding a counter.
- Precise bloat. `pgstattuple` isn't installed, so the figures are estimates.
- Process-level CPU and memory for jobs whose systemd units don't log resource usage (spec counts, homepage observations, retention). Their DB-side time is in `pg_stat_statements` and quoted above.
