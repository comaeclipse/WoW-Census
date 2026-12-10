# Go architecture audit vs the production efficiency audit, 2026-12-10

**Scope:** the current Go implementation (go-site), compared with the PHP production architecture and with [production-audit-2026-12-10.md](production-audit-2026-12-10.md).

**Method:** read-only throughout.
- Live figures come from `pg_stat_*`, `pg_class`, `pg_stats`, the data-refresh log and the job definitions.
- Go figures come from the go-site source.

**Labels:**
- **M** = measured.
- **E** = estimated from measurements.
- **A** = assumption.

## 0. Bottom line

**The Go implementation today is a read-side port.** It renders the same pages from the same tables. Every table it reads is still produced by the PHP/SQL pipeline: the census pass, 13 systemd timers, one cron, 19 trigger groups and about 60 SQL functions. It also still runs the same analytical queries the PHP pages ran, at request time, behind a cache. **None of the write-side or aggregation inefficiencies found in the production audit have been removed by the Go work itself.**

**Today's two changes were mitigations inside the old pipeline, not the redesign:**
- **Census counters:** these remove ~76 s of regrouping per pass. But they still sit on `census_characters`, a 6.6 GB copy of `characters`. Their covering index on live is **1.88 GB (M)**, far larger than measured locally. That is a cost I added and should be replaced (§5.3).
- **Talents/gear store:** a sweep now runs once per changed edition, not per page view. But it still re-sweeps 20,000 characters whenever any of them changes.

**The architecture this audit proposes:** one change feed, then incremental maintenance of every aggregate, then pages reading small rows. Under it, cost follows incoming changes rather than database size. It removes ~8 GB of derived storage and most daily churn (E, §4.6), and it lets the database fit on the target server without buying anything.

## 1. Infrastructure (M)

| | Production (162.243.9.180) | The Go server (107.170.47.7) |
|---|---|---|
| CPU / RAM | 2 vCPU / **1.9 GB** | 2 vCPU / 3.8 GB |
| Disk | 87 GB, 21 GB free | 77 GB, 14 GB free |
| Database | PostgreSQL 16, **53 GB** (primary) | PostgreSQL 16 replica, 54 GB on disk, plus PostgreSQL 18 site database (4.3 GB on disk; 300 MB of databases) |
| Serves | wowcensus.io (PHP-FPM + nginx) | the Go site (not public), Redis |

## 2. What the Go implementation still depends on

### 2.1 Legacy producers of the tables Go reads (M: go-site SQL vs live jobs and triggers)

| Go reads | Produced by (legacy) | Cost of producing it today |
|---|---|---|
| `census_characters`, `census_guilds`, `census_sightings`, `census_seen`, `census_latest` | census pass, `build-census-cache.php` (every 5 min if dirty, ≤ every 180 min) | 41 incremental passes in the log: median **847 s**, p90 1,161 s, 8.8 h in total (M) |
| `census_combos`, `_race_windows`, `_guild_counts`, `_zones` | census pass, now via `census_cnt_*` counters | ~76 s per pass before today; counters now. The 1.88 GB index is the remaining cost |
| `census_seen_rows`, `census_realm_rows` | census pass, full rebuild every 3 h | 205 s and 180 s on average (M, 207 and 169 runs) |
| `census_guild_views`, `census_guild_active` | `build-guild-views.php`, **full rebuild after every pass** | 272 s on average (M, 178 runs) |
| `census_item_wearers*`, `forever_race_profile_*` | census extras, every 6 h | in the production audit |
| `talent_page_*`, `gear_page_*` | `build-talent-gear.php`, per changed edition | 256 s for all 8 editions on the first build (M) |
| `armory_spec_counts/meta`, `armory_composition` | `wowcensus-armory-spec-counts` (hourly): `armory_census_add` + `refresh_armory_spec_counts` + `refresh_guild_roster_active_counts` | 681 s on average; `refresh_guild_roster_active_counts` alone does 370 GB of buffer touches and 7.8 GB of temp per call (M) |
| `guild_roster_active_counts`, `guild_profile_active_counts` | same timer: delete all rows, then reinsert | 3.2 M and 3.0 M rows deleted since 11-05 for ~100 k live rows (M) |
| `homepage_observation_stats` | `wowcensus-home-observations` (4× a day) plus a daily TRUNCATE+reload of `homepage_observation_base` | **27.9 M rows inserted per day** into an 8.7 M-row table (M); 16 % of DB time |
| `forever_class_profile_rollup` | hourly, one JSONB row | 240 s per run (M) |
| `items` (auction summaries) | the auction import, as upserts | 407 k updates/day on 1.6 M rows (M) |
| Armory typed tables (`character_armory_*`, `forever_armory_*`) | triggers on snapshot/profile upserts (`*_typed_trg`, `*_slim_trg`, `*_details_trg`) | full rewrite per fetch; 30 % of snapshots unchanged (M, earlier audit) |
| `census_dirty` | 20 statement triggers on 5 tables | **4.8 M inserts per day** for a set that holds ~400 at rest (M) |

### 2.2 Analytical work Go still does at request time (M: go-site source)

These run when a cache entry is missing or older than 1 h. Redis and singleflight bound how often, but each run is a scan.

| Go code | Query shape | Legacy equivalent |
|---|---|---|
| `store/samples.go` | the newest 20,000 Armory logins per edition (`OFFSET 19999` cutoff, then a 500-row paged sweep with JSON expansion) | the 28 % of DB time in the production audit. Now precomputed in PHP, but Go still sweeps |
| `store/professions.go` | professions model; Retail cold build ~21 s | the same |
| `store/items.go` | 24 aggregate/`DISTINCT ON` queries on `local_auction_snapshots`, `history` and sales | Retail saved names ~50 s (held in memory) |
| `store/combatlog.go` | 25 aggregate queries | the same |
| `store/admin.go` | auction activity; ~9 s on the replica | the same |
| `store/guilds.go`, `censusjson.go`, `pages.go` | group-bys over census tables | the same |

### 2.3 Eliminated vs carried over

| Production-audit finding | Status |
|---|---|
| Full census CTAS rebuild (57 % of statement WAL historically) | **Mostly gone, but by PHP's incremental mode from 2026-12-07, not by Go.** No full builds since then (M, log). Still triggered by alias, edition or schema changes |
| 4 aggregate regroups per pass | **Removed today** (counters). New cost: a 1.88 GB index |
| `seen_rows` / `realm_rows` 3 h rebuilds | Carried over |
| Guild views full rebuild every pass (272 s) | Carried over (not in the earlier audit) |
| Talents/gear sweeps per page view | **Removed in PHP today**; still present in Go (`samples.go`) |
| Homepage observations (16 % of DB time) | Carried over |
| Hourly guild/spec/census-add full recomputes | Carried over |
| Unguarded upserts and no-op rewrites | Carried over |
| `population_sweep_queries` trigger fan-out (110 GB of WAL) | Carried over |
| Global `data-refresh` lock plus rollout re-render | Carried over in PHP. The Go cache needs no rollout, so it is removed at cutover |
| Request coalescing and stale-while-refresh | **New in Go** (singleflight + Redis) |
| Checkpoint/WAL settings | Carried over |

## 3. Why alias changes still force a full census build

`collection_aliases()` maps old region-less collections (`realm:Name-Faction`, 136 aliases) to region-labelled ones. It decides which region an old collection belongs to from the regions its characters show (`characters_with_region`). The census build fingerprints the whole alias map, and any change forces a full build. The reason is that the alias changes `cgame`, the canonical collection, for every row of that old collection. That moves rows between partitions and changes their `rn` ranking. The incremental path only knows "these characters changed", not "this collection's identity changed".

**Measured:** no alias-triggered full build in the retained log. That log holds 41 incremental passes and 3 full builds, all of them tracking setup. But a test today showed that editing characters in an old collection flips the fingerprint.

**Incremental reconciliation design:**
1. Store the alias map as a table (`collection_alias(old_game, alias)`), maintained by the worker. Don't recompute it inside each pass.
2. When an ingest batch touches characters in an old collection, recompute that collection's alias only, from that collection's characters: one indexed query.
3. If the alias changes, add **every character of that old collection plus the old and new target collections' keys** to the change feed. The normal incremental path then deletes and re-ranks those partitions and applies counter deltas. Cost is proportional to the collection's size (thousands of rows), not to 11 M.
4. An edition change in `datasets` is handled the same way, per collection.
5. Only a real schema change needs a full rebuild, and that happens at deploy time, not in a pass.

## 4. Storage

### 4.1 Breakdown (M, live, 53 GB)

| | GB | % |
|---|---|---|
| Heap | 29.1 | 55 |
| **Indexes** | **21.9** | **41** |
| TOAST | 1.9 | 4 |

By role (classification is A; sizes are M):

| Category | Tables | GB | % |
|---|---|---|---|
| Authoritative (ingested source data) | 103 | 31.9 | 60 |
| Derived (rebuildable from the above) | 73 | 16.0 | 30 |
| Operational / tracking (queues, receipts, evidence, observation logs) | 8 | 5.2 | 10 |

### 4.2 Largest derived and duplicated datasets (M)

| Table | Size | What it is | Replacement |
|---|---|---|---|
| `census_characters` | **6.6 GB + 1.9 GB (`_i4`)** | a full copy of `characters` (11.28 M vs 11.28 M rows) plus `cgame` and `rn` | `cgame` and `is_current` columns on `characters`, maintained by the worker. Drop the copy (§5.3) |
| `census_seen` | 2.6 GB | one row per character per sighting day (13.9 M rows) | per-character day bitmap or a first/last/day-list row (§5.2) |
| `homepage_observation_base` | 1.2 GB | rebuilt daily (TRUNCATE + 8.7 M inserts) | `identity_day` plus daily counters |
| `hourly_armory_queue` | 1.8 GB | 9.2 M rows, reseeded daily from all characters | a due-date column/index on the profile tables. The queue holds only due work |
| `character_armory_equipped` + `forever_armory_equipped` | 0.7 + 1.2 GB | slot/item lists that duplicate `*_armory_gear` (same slots/items; gear has more columns) | views over `*_gear` plus `armory_item_variants` |
| `census_sightings` | 1.0 GB | ranked census-sweep sightings | per-character latest sighting, maintained from the feed |
| `items` | 1.3 GB | auction summaries per realm/item | keep, but update only when values change (407 k updates/day now) |
| `armory_census_checked` | 0.46 GB | anti-join helper (3.9 M rows) | a high-water mark |
| `character_armory_slim` | 0.32 GB | slim JSON copy of snapshots | typed tables already hold it. Keep only what Retail talents need |
| `census_guilds` / `_guild_counts` / `_guild_active` / `_guild_views` | ~0.5 GB | guild rollups rebuilt per pass | counters per guild from the feed |

### 4.3 Indexes (M)

- **Large and rarely used (scans since 2026-11-05):**

  | Index | Size | Scans |
  |---|---|---|
  | `census_characters_i4` | 1,882 MB | 0 (new) |
  | `external_classicplus_characters_pkey` | 168 MB | 9 |
  | `external_verified_characters_blizzard_id` | 160 MB | 3 |
  | `character_pull_receipts_received` | 104 MB | 12 |
  | `census_dirty_key` | 85 MB | 246, on a ~400-row table |
  | `character_observations_game_day` | 82 MB | 604 |
  | `census_characters_i1` | 98 MB | 5,635 |
  | `characters_source_game` | 115 MB | 11,556 |
- **`characters`:** indexes (3.7 GB) are larger than its heap (3.1 GB).
- **Reclaimable from unused indexes:** ~0.6 GB, plus 1.9 GB if `_i4` is replaced (E).

### 4.4 Bloat (E: `pg_stats` width estimate; `pgstattuple` isn't installed)

- **Heap bloat totals ~1.6 GB.** The worst tables are delete-and-reinsert patterns:

  | Table | Bloat | Size |
  |---|---|---|
  | `forever_armory_equipped` | 51 % | 388 MB |
  | `character_armory_equipped` | 56 % | 218 MB |
  | `items` | 31 % | 189 MB |
- **Index bloat:** not measured. 15 indexes were rebuilt on 2026-12-09.

### 4.5 Growth vs churn

The "0.3–0.5 GB/day" I quoted earlier was an estimate from notes, not a measurement. **There is no daily size history:** `server_health_daily` has 2 days and no size column. What is measured is write volume per day since 2026-11-05:

| Table | Inserts/day | Updates/day | Deletes/day | Writes per live row (35 d) | Verdict |
|---|---|---|---|---|---|
| `homepage_observation_base` | 27.9 M | 0 | (TRUNCATE) | 115 | **pure churn** |
| `census_dirty` | 4.8 M | 0 | 0.2 M (+ compaction rewrites) | 474,535 | **pure churn** |
| `items` | 133 k | 408 k | 88 k | 14 | mostly churn (no-op updates, A) |
| `character_armory_profiles` | 77 k | 299 k | 0 | 4.9 | updates mostly no-op rewrites (A, from the 30 % unchanged sample) |
| `forever_armory_items` | 0.3 k | 136 k | 0 | 535 | **churn** (9 k near-static rows) |
| `guild_roster_active_counts` / `guild_profile_active_counts` | 92 k / 86 k | 0 | 88 k / 83 k | 59 / 67 | **pure churn** (hourly delete-all) |
| `character_cleanup_evidence` | 31 k | 214 k | 0 | 7.9 | churn |
| `characters` | 371 k | 282 k | 0.3 k | 2.1 | **legitimate** (Armory merges + imports) |
| `local_auction_snapshots` / `history` | 622 k / 587 k | 2 k / 78 k | 267 k / 256 k | 2.5 / 2.8 | legitimate, with retention |
| `character_observations` / `character_location_observations` | 415 k / 128 k | 74 k / 0 | 69 k / 0 | 1.9 / 1.0 | legitimate |
| `homepage_guild_observations` | 536 k | 53 k | 0 | 1.1 | legitimate (sightings) |
| `character_pull_receipts` | 135 k | 0 | 0 | 1.0 | operational log (30-day retention) |

**Conclusion (E):** most daily row writes are churn: rebuilt derived tables, change-tracking duplicates and unguarded upserts. Real growth is ingest: characters, observations, auctions, sightings and Armory snapshots. Measuring net GB/day needs a daily `pg_total_relation_size` snapshot. Add one to `wowcensus-health-sample` (§8 step 1).

### 4.6 Expected storage after the changes (E)

| Change | GB |
|---|---|
| Drop `census_characters` copy + `_i4` (add 2 columns to `characters`, ~+0.3) | −8.2 |
| `homepage_observation_base` → `identity_day` + counters | −1.0 |
| `hourly_armory_queue` → due-index on profiles | −1.5 |
| `*_equipped` duplicates → views | −1.9 |
| `census_seen` compacted to per-character day lists | −1.5 |
| `armory_census_checked` → high-water mark | −0.5 |
| Unused indexes | −0.6 |
| One-off bloat recovery (`VACUUM FULL` / `pg_repack` in a window) | −1.6 |
| **Total** | **≈ −17 GB → ~36 GB** |

This would leave ~40 GB free on the Go server's 77 GB disk, so it would fit without buying more storage.

### 4.7 Compacting history without losing features (A, to verify per page)

- **Auction snapshots and `history`:** already thinned to monthly after 7 days. Partition by month so retention means dropping a partition.
- **Armory snapshots:** store only changed documents, by hash. Unchanged fetches update a `checked_at` column only.
- **Observations older than the longest window a page uses (30 days):** fold into per-character first/last/day-count summaries.

## 5. Target design: incremental statistical maintenance

### 5.1 Change feed (concurrency-safe, idempotent)

- **Table:** `change_feed(kind, edition, key, PRIMARY KEY (kind, edition, key))`, written with `INSERT … ON CONFLICT DO NOTHING`. Writing it twice is the same as once.
- **Writers:** ingesters write the keys they change, with change guards (`IS DISTINCT FROM`). Statement triggers stay only where a writer can't be changed. No more 4.8 M inserts per day.
- **Workers:** consume it with `DELETE … WHERE ctid IN (SELECT … FOR UPDATE SKIP LOCKED LIMIT n) RETURNING …` in short transactions. A crash re-delivers the batch, which is safe because every apply step is a delta computed from old and new state in the same transaction.

### 5.2 Aggregates

| Aggregate | Maintained as | Read as |
|---|---|---|
| combos, race windows, guild counts, zones | counters per key, plus per-day counters for windowed ones (done) | sums over ≤ 31 day rows |
| Window edge (exact cut second) | **replace the 1.88 GB index:** keep counters per hour for the last 32 days and per day before that. The edge reads ≤ 1 hour of rows through the small existing `(source_game, cgame, last_seen)` path, or holds per-second counts for the edge hour only | — |
| seen rows / realm rows | per-realm counters by last-seen day; first-seen counters by day | sums |
| Rolling unique population, "seen in [a, b]" | per character, a sorted list of sighting days for the last 31 days (one row per character, not per day). Windows defined by last seen are exact from last-seen-day counters. For interval windows, the day roll processes only characters with a sighting on the expiring day, found through an index on day. **Cost: that day's sightings**, not the table | counters |
| Activity expiration | none needed: windows are sums over day rows ending at the edition's latest day, so old days drop out | — |
| Homepage 7 d / prior 7 d / 14-day series | `identity_day` (`ON CONFLICT DO NOTHING`) plus `daily_new(identity_day)` counters | 14 rows |
| Spec counts, composition | counters: old spec −1, new spec +1 | rows |
| Guild active counts | per-member last-active, typed roster members. Recount only changed rosters | rows |
| Talents/gear sample (newest 20,000 per edition) | a membership table per edition with its cutoff. A character entering or leaving the sample, or changing, upserts or deletes its packed row. Pages read the rows | rows |
| Class/race profiles | counters per (class, talent, rank) and (race, class, level band) | rows |

### 5.3 The `census_characters` copy

It exists only to add `cgame` and the `rn` ranking (current collection per character). Put both on `characters` itself:
- `cgame` is a generated value of `game` through the alias table, maintained by the worker when an alias changes.
- `is_current` is set by the worker when a character's newest row changes.

Pages and counters then read `characters` with a partial index `WHERE is_current`. That removes 6.6 GB of copy, the 1.9 GB index, and the delete-and-reinsert of every changed character's rows each pass.

## 6. Concurrency and locking

| Today | Replacement |
|---|---|
| One global `data-refresh` lock covering the census pass, guild views, extras and the 9–24 min rollout | **No global lock.** Per-domain advisory locks (`census`, `armory`, `auctions`, `homepage`), each held only for one batch transaction (target < 5 s) |
| The rollout re-renders 100–500 pages after each publish | none: Go's cache rebuilds on demand. Workers purge only the URLs for changed keys (edition/realm/guild/character), through a `page_invalidation` queue drained by the web process and the Cloudflare purge |
| 13 timers + cron + import scripts, each scheduling itself | one `wcworker` process with an internal scheduler: one heavy writer at a time, priorities (ingest > aggregate > maintenance), backpressure when the feed or replica lag grows |
| Long `REPEATABLE READ` pass transactions | bounded batches (`LIMIT n` keys), `statement_timeout` and `lock_timeout` per role, deadlock retry |
| Unbounded connections | **Connection pools:** web 8, ingest 3, worker 2, maintenance 1. Per-role `statement_timeout`: web 5 s, worker 60 s. **Query concurrency:** at most 2 heavy worker queries at once |
| HTTP requests compete with jobs | the web role reads only precomputed tables (§7). A semaphore caps concurrent DB loads per process; Cloudflare plus the stale cache absorb crawlers |

## 7. Website performance

- **Remove from HTTP handlers:**
  - the `samples.go` sweeps (read `talent_page_*` / `gear_page_*`, which already exist);
  - the professions model;
  - item aggregates;
  - combat-log aggregates;
  - admin activity;
  - guild group-bys.

  Each becomes a worker-maintained table. Target: every public page reads only indexed rows, p99 under 50 ms of DB time.
- **Bounded cache:**
  - Redis is already capped (`maxmemory 512mb allkeys-lru`).
  - Add a small in-process LRU for the hottest pages.
  - singleflight and stale-while-refresh are done.
- **Crawler protection:**
  - Cloudflare cache rules and rate limits;
  - normalized cache keys;
  - reject invalid pagination;
  - cache 404s briefly;
  - a per-IP token bucket for search endpoints.
- **Invalidation:**
  - the worker emits affected cache keys, never mass regeneration;
  - edge TTL 1 h, purge on change.

## 8. Migration strategy

| Option | Evaluation |
|---|---|
| **A. Go reads production PostgreSQL with a restricted read-only role** | **Feasible.** The Go server already has a forward-only tunnel to live's 5432. A read-only role is a non-destructive production change. The cost is about 1–2 ms network latency per query and Go's page load landing on the 1.9 GB production box. It gives no benefit over the replica, which is local, isolated and already exact to within seconds. **Not recommended**, except as a fallback if the replica is lost. |
| **B. Deploy Go on the production droplet** | Feasible for the binary, which is small. But the box has 1.9 GB RAM shared by PostgreSQL and PHP-FPM, and it's the box that's already saturated. It only makes sense as the final step in place of PHP-FPM. **Not recommended now.** |
| **C. Cut over the app first; the Go site reads the replica on the Go server** | **Recommended first step.** It separates the application move from the database move. No duplicate workers: all writers stay on production. Site-owned writes (poll, shoutbox, comments) go to wcsite on the Go server. Rollback is a DNS/origin switch. |
| **D. Move the database later, by promoting the replica** | After §4.6 cuts the database to ~36 GB and the writers are Go workers. Then promote, point the workers at the Go server, and keep production as a frozen rollback copy. Fits in 77 GB **without buying anything**. |

**Rules:**
- Never run a Go worker and its PHP equivalent against production at the same time. Each job is switched by disabling its timer in the same step that enables the worker.
- Disk safeguards stay on.
- No destructive production changes without a backup and explicit approval. Drops of derived tables happen only after their replacement has run cleanly.

**Order:**
1. **Measure:** add a daily per-table size snapshot to the health sample (non-destructive).
2. **Change feed + guards:** `change_feed` table; ingest upserts with `IS DISTINCT FROM`; dedup instead of `census_dirty` append.
3. **`wcworker` on production, in place of PHP jobs one at a time.** Order by cost:
   1. guild views (272 s per pass)
   2. seen rows / realm rows (385 s per 3 h)
   3. homepage observations (16 % of DB time)
   4. guild/spec/census-add hourly (681 s per hour)
   5. talents/gear sample membership
   6. class/race profiles
4. **Remove the copy:** `cgame` / `is_current` on `characters`; switch readers; then drop `census_characters` and `_i4` (with approval).
5. **Go request-time analytics → worker tables** (§7).
6. **App cutover (C).**
7. **Storage compaction (§4.6), then database move (D).**

## 9. PHP vs Go today vs target

| Inefficiency | Measured cost (M) | PHP today | Go today | Target |
|---|---|---|---|---|
| Census pass end to end | median 847 s, 8.8 h per 41 passes | yes | depends on it | feed + counters: seconds per batch |
| `census_characters` copy | 6.6 GB + 1.9 GB index; delete+reinsert per changed character | yes | reads it | columns on `characters` |
| Guild views rebuild | 272 s per pass | yes | reads it | per-guild counters |
| seen rows / realm rows | 205 s + 180 s every 3 h | yes | reads it | per-realm counters |
| Alias/edition change → full build | 1,147–1,590 s per full build | yes | — | per-collection reconcile |
| Homepage observations | 16 % of DB time; 27.9 M inserts/day | yes | reads it | `identity_day` + counters |
| Guild roster active counts | 643 s, 370 GB buffers, 7.8 GB temp per hour | yes | reads it | changed rosters only |
| Spec counts / census add | 102 s, 20 GB buffers per hour | yes | reads it | counters + high-water mark |
| Talents/gear | 28 % of DB time (per view) | **stored per changed edition (today)** | **sweeps per cache miss** | sample membership rows |
| Professions / items / combat logs / admin aggregates | 9–50 s cold | per view | per cache miss | worker tables |
| `census_dirty` | 4.8 M inserts/day | yes | — | dedup feed |
| Unguarded upserts (Armory, items) | ~90 GB WAL; 30 % unchanged | yes | — | hash + `IS DISTINCT FROM` |
| `population_sweep_queries` fan-out | 110 GB WAL | yes | — | batched + feed |
| Rollout re-render | 542–1,442 s holding the lock | yes | **none (stale-while-refresh)** | purge changed keys |
| Global lock | hourly jobs start 15–25 min late | yes | — | per-domain, per-batch |
| Duplicate equipped tables | 1.9 GB | yes | reads both | views |
| `hourly_armory_queue` reseed | 1.8 GB, 9.2 M rows | yes | — | due-index |
| Checkpoints / WAL compression | checkpoint every 4 min; FPI-heavy | yes | — | 30 min / lz4 (needs approval) |

## 10. Not measured

- Net daily growth in GB (no size history yet; §8 step 1).
- Index bloat (`pgstattuple` is absent).
- The share of no-op updates in `items` and `character_armory_profiles`. This is inferred from the snapshot sample, not counted.
- WAL and time effects of today's two changes. No live census pass has run with the counters yet. The first one seeds them.
- Whether every page can live with the history compaction in §4.7. That needs checking page by page.
