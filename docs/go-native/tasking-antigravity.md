# Antigravity: onboarding and first task (2026-12-11)

## The project

wowcensus.io is a World of Warcraft population census and market site. Today it runs as a
PHP site on a DigitalOcean droplet ("live", PostgreSQL 18), fed by Python import scripts
in `tools/`. We are replacing it with a **native Go system** in `go-site/` and retiring PHP
and the Python writers completely:

- `cmd/wowcensus`: the web server (Go + PostgreSQL + Redis page cache).
- `cmd/wcworker`: background worker. It runs feed consumers and scheduled jobs (`internal/worker/...`).
- `cmd/wcingest`: ingestion (uploads, Blizzard API, add-on saves, combat logs). Owner: Codex.
- PostgreSQL is authoritative. Source data stays in schema `marketlens_import`.
  Go-derived state lives in schema `wc`.

Read first, in this order:
1. `docs/go-native/ARCHITECTURE.md`: binding design rules.
2. `docs/go-native/staging.md` and `docs/go-native/cutover.md`: the staging setup and the
   cutover plan.
3. `go-site/db/migrations/1000_*` to `1003_*`: the feed (`wc.feed_emit`,
   `wc.feed_pending`, `wc.feed_consumer`) and the scheduler (`wc.job`).
4. `go-site/internal/worker/census/` is the reference consumer. Copy its pattern:
   - consume feed items in bounded batches;
   - apply deltas in one transaction;
   - acknowledge per consumer.

## Rules (non-negotiable)

- **Scale cost with changes, not database size.** No routine full rebuilds, no
  `TRUNCATE`/`DELETE`-everything-then-reinsert, and no analytical queries in HTTP handlers.
  A feed item for one combat log or one dungeon run updates only the rows that item affects.
- **Typed columns only.** No JSON/JSONB for derived data (JSONB only for raw source documents).
- **Bounded transactions.**
- **Migrations:** your range is **4000–4999** (`go-site/db/migrations/4xxx_*.sql`).
  - Never edit a merged migration; add a new one.
  - Each migration runs in one transaction.
  - New jobs are inserted with `enabled = false` unless they are safe to run on staging.
- **Ownership:**
  - don't change `internal/ingest` (Codex), `internal/store` or `internal/web` (Grok), or migrations outside 4xxx;
  - if you need a change there, write it in `docs/go-native/COORDINATION.md`.
- **Never touch live production:** no SSH, no writes, no crawling wowcensus.io.
  - Work on a branch `go-native-antigravity` off `go-native`, with a local PostgreSQL.
  - Commit as `comaeclipse`, with no AI attribution in commits or code.
- **Tests:**
  - `WC_TEST_ADMIN_URL="postgres://skarz@127.0.0.1:5433/postgres" go test ./...` must pass (it creates throwaway `wc_test_*` databases);
  - the local source data is `postgres://skarz@127.0.0.1:5433/marketlens_local`. Read it, never write it.
- Say edition names to the user ("WoW: Forever", "TBC Anniversary"), not keys like `forever`.

## Your task: Go consumers for the dungeon and combat-log derived tables

**The gap.** Codex's Go ingest stores raw combat logs (`marketlens_import.combatlog_files`) and
raw dungeon runs (`dungeon_runs`, `dungeon_run_kills`, `dungeon_run_loot`). It emits feed
items of kind `combatlog` (key = file key, edition = source game) and `dungeon_run`
(edition `forever`, key = run key). **Nothing consumes those feed kinds.**

The tables that the bestiary, dungeon and class pages read are still built only by Python:
- `tools/import-combatlog-pg.py`:
  - `combatlog_npc_names`, `_levels`, `_places`, `_instances`, `_abilities`, `_mechanics`;
  - its parts of `forever_dungeon_bosses` and `dungeon_run_kills`.
- `tools/combatlog-player-stats.py` (full delete+insert today): `combatlog_class_spells`, `combatlog_player_stats`.
- `tools/build-forever-dungeons.py` (500 lines):
  - `forever_dungeons`, `forever_dungeon_bosses`, `_boss_loot`, `_boss_loot_item`;
  - `_trash_loot`, `_trash_loot_item`;
  - `_quests`, `_quest_bosses`, `_quest_rewards`, `_journal`.

Once PHP and Python are retired, the WoW: Forever bestiary (`/forever/npc/`), dungeon pages
(`/forever/dungeons/`) and combat class stats stop updating. Make them update natively.

**Do this:**
1. Read the three Python tools and document each output table in `docs/go-native/dungeon-consumers.md`:
   - its inputs and keys;
   - how one new combat log or run changes it.
   Also say which outputs are derived from slow-changing catalog data (the Dungeon Journal capture, kind `dungeon_catalog`) and which from runs and logs.
2. Add `go-site/internal/worker/dungeon/` with feed consumers for `combatlog`, `dungeon_run` and
   `dungeon_catalog`, registered in `cmd/wcworker/main.go`, plus a `4000_*` migration for the
   consumer rows and any `wc` helper tables.
   - The consumers apply deltas:
     - re-aggregate only the NPCs, bosses, dungeons, classes and items the item touches;
     - keep the counts needed to subtract a log or run that is re-uploaded or replaced (a re-uploaded log replaces its earlier rows).
   - They write the existing `marketlens_import` tables in the exact shape the Go web reads today (see `go-site/internal/store/dungeons.go` and `combatlog.go`), so no reader changes.
   - After each batch, insert page keys into `wc.page_invalidation` for the pages that changed (see `internal/worker/census/consumer.go` and Grok's `internal/worker/serve/` for the pattern).
3. **Parity test:**
   - copy a fixed sample from `marketlens_local` (for example 20 combat logs and 50 dungeon runs across several dungeons) into a test database;
   - run the Python tools' logic and your consumers on it;
   - diff every output table row for row;
   - document any intended difference.
   Also add a test that replaying a feed item, or re-uploading a log, leaves the tables unchanged.
4. Write a short report at the bottom of `dungeon-consumers.md`:
   - parity results;
   - per-item apply time on the sample;
   - what still depends on Python (e.g. artwork or guide rendering, if any), with a plan.

**Done when:**
- `go test ./...` passes;
- parity diffs are zero or documented;
- a `combatlog` or `dungeon_run` feed item updates the bestiary, dungeon and class-stat tables in under a second on the sample, with no full-table rebuild anywhere;
- the work is committed on `go-native-antigravity` and listed in `docs/go-native/COORDINATION.md`.
