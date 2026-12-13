# Item 2.2 (`serve_pack_fold`) PostgreSQL 16.16 Validation Report (2026-12-12)

- **Branch:** `go-native-antigravity-pack-guild`
- **Database engine:** `PostgreSQL 16.16, compiled by Visual C++ build 1944, 64-bit` (`127.0.0.1:5546`)
- **Migration:** `go-site/db/migrations/3013_serve_pack_incremental.sql`
- **Rollout scripts:** `go-site/deploy/install-serve-pack.py`, `publish-serve-pack.sql`, `retire-serve-pack-pages.sql`, `rollback-serve-pack.sql`

## 1. Staged Rollout Contract (No Premature Publication or Retirement)

Migration `3013_serve_pack_incremental.sql` installs `wc.serve_pack_*` tables, change-capture triggers, pre-seeded `wc.serve_pack_watch`, and `serve_pack_fold`, while:
- Leaving `wc.serve_pack_state.published = false` by default (`store.keyedPage` requires `published = true`, so live web traffic continues reading legacy `serve_talent_page_*` / `serve_gear_page_*`).
- Leaving `serve_pack_pages` enabled and its `3011` `job_input_*` triggers untouched.

Rollout sequence:
1. Apply `3013_serve_pack_incremental.sql` and install integrated `wcworker` + `wowcensus` binaries (`install-serve-pack.py`).
2. `serve_pack_fold` executes bounded per-edition bootstrap under `sched.HoldBootstrap` + `sched.Yield` with durable cursor `wc.serve_pack_bootstrap_cursor`.
3. Drain concurrent changes captured in `wc.serve_pack_change`.
4. Verify 0-diff production parity between `wc.serve_pack_row`/`dict` and legacy `serve_talent_page_*`/`serve_gear_page_*`.
5. Publish (`install-serve-pack.py --publish` → `publish-serve-pack.sql`): verifies `wc.serve_pack_bootstrap ('initial')` exists and no active cursor remains, records `'published'`, sets `published = true`, and invalidates `skin:{talents,gear}:<edition>` post-commit.
6. Retire (`install-serve-pack.py --retire` → `retire-serve-pack-pages.sql`): verifies every edition is published, disables `serve_pack_pages`, and drops the four pack-only `3011` `job_input_*` triggers (leaving `character_inspects.job_input_*` intact while 3012 rollback SQL stays active).

## 2. Full-Scale PG 16.16 Measurements (`TestPackFoldScalePG16`)

Dataset: **25,000** retail Armory profiles + builds + **75,000** gear rows (> 20,000 Armory window) and **12,000** inspects (> 10,000 inspect window), with concurrent Armory insert (top-20k entry) and deletion injected mid-bootstrap at transaction #15.

| Metric | Bounded Bootstrap + Concurrent Drain | Steady-State Fold (50 entries, 50 exits, 10 updates) | Legacy `packEdition` (full DELETE+INSERT) |
|---|---:|---:|---:|
| Elapsed | 19.28 s | 23–473 ms | 3.37 s |
| Transactions | 140 | 1 | 1 (monolithic) |
| Per-tx duration (p50 / p95 / max) | **147 ms / 227 ms / 239 ms** | 23–473 ms | 3,368 ms |
| Rows written | 50,000 (initial) | **220 / 60,000 (0.37%)** | 50,000 (100%) |
| WAL delta | 49.92 MB | **0.195 MB** | 12.41 MB (63.6× higher) |
| Temp bytes | **0.00 MB** | **0.000 MB** | 0.00 MB |
| Go heap | 16.31 MB | — | — |
| Full-build parity | **EXACT MATCH (0 diffs)** | **EXACT MATCH (0 diffs)** | reference |

### Storage Footprint (20k Armory + 10k Inspect Edition)

| Relation | Total Size (table + indexes) |
|---|---:|
| `wc.serve_pack_row` | 18.37 MB |
| `wc.serve_pack_member` | 10.34 MB |
| `wc.serve_pack_inspect` | 3.19 MB |
| `wc.serve_pack_change` | 1.09 MB |
| `wc.serve_pack_dict` | 0.05 MB |
| `wc.serve_pack_state` | 0.03 MB |
| **Total** | **33.06 MB** |

## 3. Correctness, Recovery and Rollback Verification on PG 16.16

- **Randomized parity (`TestPackFoldParity`, 3 seeds × 40 steps, batch size 3):** exact match across all editions, window entries/exits, deletions, and backfill mode transitions.
- **Zero-write idempotency & targeted invalidation (`TestPackFoldIdleNoWritesAndTargetedInvalidation`):** 0 writes / 0 invalidations when idle, on non-page profile column updates, and on out-of-window characters; talent-only and gear-only edits invalidate only their own `skin:<page>:<edition>` key.
- **Backfill trigger alone (`TestPackFoldBackfillTriggerAlone`):** updating `wc.serve_item_backfill.done = true` alone transitions modes with 0 diffs.
- **Crash recovery & concurrent Armory capture (`TestPackFoldPartialBootstrapResumeAndConcurrentArmory`):** interrupted mid-edition cursor resumes cleanly and captures concurrent Armory writes with 0 diffs.
- **Lifecycle, rollback & plan (`TestPackFoldLifecyclePublishRetireRollbackAndIndexPlan`, `TestFreshRollbackSQL`):** `publish` refuses before bootstrap, `retire` refuses before publish, `rollback-serve-pack.sql` cleanly reverses 3013 + retire and 3013 reapplies cleanly; `TestFreshRollbackSQL` (3012 rollback round-trip) passes; `EXPLAIN` confirms `serve_pack_row_order` Index Scan with no `Sort` node.
