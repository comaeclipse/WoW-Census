# Agent briefs (Go-native rewrite)

**Every agent reads [ARCHITECTURE.md](ARCHITECTURE.md) first.** It is binding. Baseline: branch `go-native`.

## Codex: authoritative ingestion

**Setup:**
```
git worktree add ../MarketLens-codex -b go-native-codex go-native
```

**You own:**
- **Code:** `go-site/internal/ingest/**` and `go-site/cmd/wcingest`.
- **Migrations:** 2000–2999.
- **Writes:** only authoritative tables. Never derived or serving tables.

**Port to Go, replacing PHP/Python:**
1. **Endpoints:** `/upload` (companion uploads) and `/discord/interactions` (the /submit bot); today in `laragon-php/public`.
2. **R2 pull and import:** `tools/pull-companion-uploads.py` and `tools/import-live.py`, including receipts, acknowledgement and prune. Cover add-on saves, ledgers (Journalator/TSM/Auctionator), auction logs, combat logs and dungeon run logs.
3. **API ingest:** the Armory hourly fetch, Blizzard discovery, Raider.IO discovery, the daily auctions job and the daily professions job.

**Rules:**
- **Atomic emission:** every authoritative write transaction calls `feed.Emit(tx, kind, edition, keys)` before commit.
- **Kinds:** agree new kinds with Claude: `character`, `guild`, `realm`, `auction_item`, `armory_profile`, `combatlog`.
- **Identity:** resolve it through Claude's `internal/worker/identity` (stub until it lands; agree the signature first). Never invent keys.
- **No unconditional rewrites:**
  - upserts use `WHERE row IS DISTINCT FROM excluded`;
  - Armory documents are compared by content hash, and an unchanged document only updates `checked_at` and emits nothing.
- **Idempotent imports:** re-importing the same upload changes nothing and emits nothing. Receipts are written in the same transaction as the data.
- **Limits:**
  - role `wc_ingest`, pool ≤ 4;
  - transactions under 5 s, in batches;
  - back off when `wc` reports backpressure or the disk guard trips;
  - external APIs respect their rate limits.
- **No database work in HTTP request paths:** endpoints store the submission and acknowledge; import runs asynchronously.

**Done when:**
- **Parity:** replaying a sample of real uploads and API responses into `wc_codex` produces authoritative rows identical to the PHP/Python import paths.
- **Tests:** integration tests use `internal/testkit` for duplicate, simultaneous and crash-midway imports.
- **Load:** a replay tool, `wcingest replay`, drives the combined load test at 2× production rate.

## Grok: serving, HTTP and caching

**Setup:**
```
git worktree add ../MarketLens-grok -b go-native-grok go-native
```

**You own:**
- **Code:** `go-site/internal/web/**`, `go-site/internal/store/**`, `go-site/internal/worker/serve/**`, `go-site/cmd/wowcensus` and `go-site/cmd/wcload`.
- **Migrations:** 3000–3999.
- **Schema:** `wc_serve`.

**Stop the `census_seen_rows` / `census_realm_rows` counter work.** All census statistics are Claude's, and there must be one pipeline per statistic. Push what you have to a branch and say which.

**Build:**
1. **Serving consumers** (`internal/worker/serve`), each a `feed.Consumer` with applied-state tables:
   - talents and gear: newest-20,000 sample membership per edition, replacing `store/samples.go` sweeps and `laragon-php/build-talent-gear.php`;
   - professions;
   - item/auction summaries;
   - combat-log, bestiary and dungeon summaries;
   - class and race profiles;
   - admin activity.

   They read Claude's census aggregates and never recount census data.
2. **Handlers:**
   - every public handler reads `wc_serve` / `wc` rows by index; no aggregation, no scan, no `OFFSET` over large tables;
   - keyset pagination;
   - reject invalid page parameters.
3. **Cache:**
   - a bounded in-process cache (by bytes) with singleflight and stale-while-refresh;
   - Redis becomes optional and off by default.
4. **Invalidation:** listen on `wc_invalidate`, drain `wc.page_invalidation`, drop only the affected keys and purge Cloudflare for their URLs. No mass regeneration.
5. **Crawler protection:**
   - normalised cache keys;
   - short-lived 404 caching;
   - a per-IP token bucket on search and dynamic endpoints;
   - a semaphore on concurrent DB loads, serving stale content or 503 + `Retry-After` when it is full.
6. **Load generator:** `cmd/wcload`, a crawler simulation for the combined load test.

**Limits:**
- role `wc_web`, pool ≤ 12;
- statement_timeout 3 s.

**Done when:**
- **Page parity:** every page matches current output on the same snapshot, and differences are listed in `stat-corrections.md` with Claude's agreement.
- **Speed:** uncached p99 under 300 ms with DB time under 50 ms.
- **Tests:** integration tests cover entry into and exit from the newest-20,000 sample.

## Claude: shared infrastructure, identity, census

**You own:**
- **Code:** `go-site/db/`, `internal/worker/feed`, `internal/worker/census`, `internal/worker/identity`, `internal/worker/sched`, `internal/testkit` and `cmd/wcworker`.
- **Migrations:** 1000–1999.
- **Also:** integration and cutover.

**Build, in order:**
1. **Done:** migrations runner, change feed with per-consumer acknowledgement, test kit, feed integration tests.
2. **1001:** roles, the connection budget and per-role timeouts.
3. **Transition triggers:** statement triggers on legacy authoritative tables that emit to the feed, replacing `census_dirty`.
4. **Identity:** `wc.identity`, merges, `identity.Resolve`. The signature goes to Codex first.
5. **Aliases:** `wc.collection_alias` with per-collection reconciliation.
6. **Census membership:** `wc.census_member` plus the counters for every census aggregate (combos, race windows, guild counts, zones, seen rows, realm rows, guild views, homepage observations, spec composition) and rolling uniques with clock ticks.
7. **Scheduler:** `wc.job` with area leases, a heavy-query semaphore, backpressure and the disk guard. This replaces the 13 timers and the cron.
8. **Fixtures and parity:** the shared fixtures; the parity harness against `marketlens_local`; `stat-corrections.md`.
9. **Staging and cutover:** the staging logical-replication plan and the cutover runbook (ARCHITECTURE §10). The production steps need the user's approval.
