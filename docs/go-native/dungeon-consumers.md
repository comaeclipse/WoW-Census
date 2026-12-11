# Dungeon and combat-log feed consumers

Go-native replacement for the Python derived-table builders that power the WoW: Forever bestiary (`/forever/npc/`), dungeon and boss pages (`/forever/dungeons/`), spell pages (`/forever/spell/<id>`), combat logs overview (`/forever/combat-logs/`), and class combat tables (`/forever/<class>/`).

**Code:** `go-site/internal/worker/dungeon/` (registered in `go-site/cmd/wcworker/main.go`).  
**Migration:** `go-site/db/migrations/4000_dungeon_consumers.sql`.  
**Readers (unchanged):** `go-site/internal/store/dungeons.go`, `go-site/internal/store/combatlog.go`.

---

## 1. Feed consumers and catalog vs. run/log split

Three independent feed consumers are registered in `wc.feed_consumer`, matching the ARCHITECTURE.md §4 contract (state-based deltas, per-consumer acknowledgement, sorted advisory locking, cache invalidation in the same transaction):

| Consumer | Feed kind | Edition | Key | Source cadence |
|---|---|---|---|---|
| `dungeon_combatlog` | `combatlog` | `source_game` (`forever`, `retail`, …) | `file_key` | Frequent (each companion/local combat-log upload) |
| `dungeon_run` | `dungeon_run` | `forever` | `run_key` | Frequent (each Dungeon Journal run-log upload) |
| `dungeon_catalog` | `dungeon_catalog` | `forever` | `scope` | **Mixed:** slow-changing static addon/guide captures (`catalog:*`, `guide:*`) + per-character player kill saves (`journal:<account>:<char>\|<realm>`) |

### What comes from slow-changing catalog data vs. runs and logs

- **Slow-changing catalog (`dungeon_catalog`, scopes `catalog:*` and `guide:*`):**
  - `forever_dungeons` (names, slugs, order, level range, location, description, icon, `is_new`, `loot_incomplete`)
  - `forever_dungeon_bosses` (all catalog columns: `boss_order`, `npc_id`, `name`, `level`, `rare`, `description`)
  - `forever_dungeon_boss_loot` (and index `forever_dungeon_boss_loot_item`)
  - `forever_dungeon_trash_loot` (and index `forever_dungeon_trash_loot_item`)
  - `forever_dungeon_quests`, `forever_dungeon_quest_rewards`, `forever_dungeon_quest_bosses`
  - `forever_dungeon_journal` (addon name/author/version, `content_sha256`, `built_at`)
  - `forever_dungeon_guides`, `forever_dungeon_guide_paragraphs`, `forever_dungeon_boss_portraits` (text/path rows from guide exports)
- **Dynamic player saves (`dungeon_catalog`, scope `journal:<account>:<char>|<realm>`):**
  - `forever_dungeon_bosses.killed_by` (distinct uploading characters who marked each boss killed in `rpgBosses`)
  - `forever_dungeon_journal.uploaders` (count of characters with non-empty `rpgBosses`)
- **Dynamic dungeon runs (`dungeon_run`, key `run_key`):**
  - `dungeon_runs.group_key` (cross-uploader grouping of runs of the same dungeon killing any shared boss within ±30 seconds)
  - `combatlog_npc_places` where `ui_map_id < 0` (rank-0 dungeon naming for WoW: Forever combat-log instance IDs via `dungeon_run_kills.map_id`)
- **Dynamic combat logs (`combatlog`, key `file_key`):**
  - `combatlog_npc_names`, `combatlog_npc_levels`, `combatlog_npc_abilities`, `combatlog_npc_places` (both direct `ui_map_id >= 0` and rank-1 boss-inferred `ui_map_id = -instance_id`), `combatlog_npc_instances`, `combatlog_npc_mechanics`
  - `combatlog_class_spells` (anonymous per-file class/spell damage and healing totals)

> **Schema naming notes:**
> - `tools/combatlog-player-stats.py` writes only one table, `marketlens_import.combatlog_class_spells` (there is no separate `combatlog_player_stats` table on live or in `internal/store`).
> - `forever_dungeon_boss_loot_item` and `forever_dungeon_trash_loot_item` are secondary indexes on `forever_dungeon_boss_loot (item_id)` and `forever_dungeon_trash_loot (item_id)`, not separate tables.

---

## 2. Output table specification and delta behavior

### 2.1 `tools/import-combatlog-pg.py` outputs (`dungeon_combatlog` + `dungeon_run`)

All per-file combat-log outputs are keyed by `file_key` and populated from Codex's per-generation source tables `marketlens_import.ingest_combatlog_npc_*` joined to `combatlog_files.content_sha256`.

| Output table (schema `marketlens_import`) | Primary key | Authoritative inputs | How one `combatlog` or `dungeon_run` item changes it |
|---|---|---|---|
| `combatlog_npc_names` | `(file_key, npc_id)` | `combatlog_files`, `ingest_combatlog_npc_names` | Replaces only rows for `file_key` when `content_sha256` changes; deletes `file_key` rows if the file is removed. Replay is a zero-write no-op via `wc.combatlog_applied`. |
| `combatlog_npc_levels` | `(file_key, npc_id, level)` | `combatlog_files`, `ingest_combatlog_npc_levels` | Same per-`file_key` generation replacement. |
| `combatlog_npc_abilities` | `(file_key, npc_id, spell_id)` | `combatlog_files`, `ingest_combatlog_npc_abilities` | Same per-`file_key` generation replacement. |
| `combatlog_npc_instances` | `(file_key, npc_id, instance_id)` | `combatlog_files`, `ingest_combatlog_npc_instances` | Same per-`file_key` generation replacement. For WoW: Forever (`instance_id > 1`), also subtracts old and adds new boss sighting deltas in `wc.combatlog_file_boss_contrib` → `wc.combatlog_instance_boss_sightings`. |
| `combatlog_npc_mechanics` | `(file_key, npc_id, spell_id)` | `combatlog_files`, `ingest_combatlog_npc_mechanics` | Same per-`file_key` generation replacement. |
| `combatlog_npc_places` | `(file_key, npc_id, ui_map_id)` | `ingest_combatlog_npc_places` (`ui_map_id >= 0`); plus `combatlog_npc_instances`, `combatlog_npc_levels`, `dungeon_run_kills`, `forever_dungeon_bosses`, `forever_dungeons` for WoW: Forever `ui_map_id = -instance_id` | **Direct rows (`ui_map_id >= 0`):** replaced for `file_key` only. **Inferred dungeon rows (`ui_map_id < 0`, WoW: Forever only):** `wc.combatlog_instance_name` resolves each `instance_id > 1` by rank 0 (`wc.combatlog_instance_run_map`, updated by `dungeon_run` deltas) then rank 1 (`wc.combatlog_instance_boss_sightings`, updated by `combatlog` and `dungeon_catalog` deltas). Only when an instance's winning name changes are rows for that single `-instance_id` refreshed; otherwise a new `combatlog` writes only its own `file_key`'s `-instance_id` rows (filtered by `EXISTS combatlog_npc_levels`). No full-table delete/rebuild of `ui_map_id < 0`. |

### 2.2 `tools/combatlog-player-stats.py` output (`dungeon_combatlog`)

| Output table | Primary key | Authoritative inputs | How one `combatlog` item changes it |
|---|---|---|---|
| `combatlog_class_spells` | `(file_key, source_game, class_file, level, mode, spell_id, name, periodic)` | Per-generation `ingest_combatlog_class_spells` (when added by Codex; see §5) or raw log via `AggregateClassSpells` + `wc.combatlog_known_spell` | Replaces only rows for `(file_key, source_game)`. Unattributed blank-actor non-swing spells (`class_file = ''`) resolve in O(1) against `wc.combatlog_known_spell` (spells observed on exactly one class). Subtracts old and adds new `(spell_id, class_file)` pairs in `wc.combatlog_file_spell_classes` → `wc.combatlog_known_spell` so deleting or replacing a log leaves counts exact with zero table scans. |

### 2.3 `tools/import-dungeon-runs-pg.py` output (`dungeon_run`)

Codex's `internal/ingest/dungeons` already writes `dungeon_runs` (with initial `group_key = run_key`), `dungeon_run_kills`, and `dungeon_run_loot`.

| Output column / table | Primary key | Authoritative inputs | How one `dungeon_run` item changes it |
|---|---|---|---|
| `dungeon_runs.group_key` | `run_key` | `dungeon_runs`, `dungeon_run_kills` (`max(killed_at)` per `(run_key, boss)`) | Updates `wc.dungeon_run_boss_time` for `run_key`, runs a bounded BFS over the indexed `(source_game, dungeon, boss, killed_at)` window `±30s` starting from `run_key` plus members of its previous group (handling merges and bridge splits), computes deterministic connected components (`group_key = min(run_key)`), and updates only runs whose `group_key` changed. |
| `wc.combatlog_instance_run_map` → `combatlog_npc_places` (`ui_map_id < 0`) | `(instance_id, dungeon)` | `dungeon_run_kills` (`map_id > 1`) | Applies exact kill-count delta from `wc.dungeon_run_map_contrib` for `run_key`, recomputes `wc.combatlog_instance_name` only for touched `map_id`s, and updates `combatlog_npc_places` only if an instance's resolved name changed. |

### 2.4 `tools/build-forever-dungeons.py` and `tools/import-dungeon-guides-pg.py` outputs (`dungeon_catalog`)

| Output table | Primary key | Authoritative inputs | How one `dungeon_catalog` item changes it |
|---|---|---|---|
| `forever_dungeon_journal` | `id` (`CHECK (id = 1)`) | Addon catalog scope (`version`) + player `journal:*` scopes (`uploaders`) | A `journal:*` save adjusts `uploaders` by `newHasKills - oldHasKills` (`-1`, `0`, `+1`). A static catalog capture updates `version`, `content_sha256`, and `built_at` only if the canonical digest changed. |
| `forever_dungeons` | `slug` | Addon `Data/Dungeons.lua` (`FDJ.DB`, `FDJ.ORDER`) | Diffed per dungeon against stored state; unchanged dungeons make zero writes. Removed dungeons delete by `slug` (cascading children). |
| `forever_dungeon_bosses` | `(dungeon_slug, boss_order)` | Addon `Dungeons.lua` + `Bosses.lua` (`FDJ.BOSS_LEVELS`) for catalog columns; player `journal:*` saves (`characterData.rpgBosses`) for `killed_by` | A `journal:*` save diffs `wc.dungeon_journal_scope_kills` → `wc.dungeon_journal_boss_counts` and updates `killed_by = greatest(count_by_npc_id, count_by_lower_name)` **only** for bosses in the touched dungeons whose count changed. A catalog update rewrites only changed dungeons while preserving `killed_by` from `wc.dungeon_journal_boss_counts`, and recomputes `wc.combatlog_file_boss_contrib` only for combat logs that observed a changed boss `npc_id`. |
| `forever_dungeon_boss_loot` (+ index `forever_dungeon_boss_loot_item`) | `(dungeon_slug, boss_order, loot_order)` | Addon `Dungeons.lua` (`boss.loot`) | Replaced only for dungeons whose catalog definition changed. |
| `forever_dungeon_trash_loot` (+ index `forever_dungeon_trash_loot_item`) | `(dungeon_slug, loot_order)` | Addon `Dungeons.lua` (`boss.trash == true`) | Replaced only for dungeons whose catalog definition changed. |
| `forever_dungeon_quests` | `(dungeon_slug, quest_order)` | Addon `Dungeons.lua` (`dungeon.quests`) | Replaced only for dungeons whose catalog definition changed. |
| `forever_dungeon_quest_rewards` | `(dungeon_slug, quest_order, reward_order)` | Addon `Dungeons.lua` (`quest.rewardItems`) | Replaced only for dungeons whose catalog definition changed. |
| `forever_dungeon_quest_bosses` | `(dungeon_slug, quest_order, boss_order)` | Boss names matched in `quest.objective` (`(?<!\w)name(?!\w)`, case-insensitive) | Replaced only for dungeons whose catalog definition changed. |
| `forever_dungeon_guides`, `forever_dungeon_guide_paragraphs`, `forever_dungeon_boss_portraits` | `dungeon_slug` / `(dungeon_slug, para_order)` / `(dungeon_slug, boss_name)` | Guide export scopes (`guide:dungeons`, `guide:boss-portraits`) | Upserted/diffed per dungeon or per boss; unchanged rows are skipped. |

---

## 3. Locking and cache invalidation

- **Acyclic advisory lock order** across all three consumers: `wc:dg_cat` → `wc:dg_grp:<edition>:<dungeon>` (sorted) → `wc:cl_file:<file_key>` (sorted) → `wc:cl_inst:<instance_id>` (ascending). Concurrent runs of `dungeon_combatlog`, `dungeon_run`, and `dungeon_catalog` cannot deadlock.
- **Targeted `wc.page_invalidation` keys** emitted in the commit transaction (`scope = 'page'`):
  - `dungeon_combatlog` (WoW: Forever): `skin:combatlogs`, `skin:npc:`, `skin:npc:<slug>` (touched NPCs), `skin:spell:<id>` (touched NPC/class spells), `skin:classcombat:<class>:<mode>:<level>` (+ `:0`), `skin:dungeon:<slug>` (dungeons whose boss or instance was seen).
  - `dungeon_run` (WoW: Forever): `skin:dungeon:`, `skin:dungeon:<slug>`, `skin:npc:<boss_slug>`, `skin:itempage:forever:<item_id>`, plus any NPC/combatlog pages when an inferred instance name changes.
  - `dungeon_catalog`: `skin:dungeon:`, `skin:dungeon:<slug>`, `skin:npc:<boss_slug>`, `skin:itempage:forever:<item_id>` only for dungeons/bosses/items that actually changed.
  - Replaying an unchanged item produces **zero writes and zero invalidations**.

---

## 4. Parity and timing report (2026-12-11)

Measured by `go test -v ./internal/worker/dungeon/...` running the consumers as the `wc_worker` role against throwaway PostgreSQL 18 databases (`testkit.New`) seeded from a read-only sample of `marketlens_local`, local `ForeverDungeonJournal` 3.0.1 addon files, 66 real DungeonJournal companion installs, and 6 real WoW: Forever combat logs (3 raw client logs + 3 anonymized companion uploads).

### 4.1 Row-for-row parity results

| Table / comparison | Sample scope | Reference rows | Go rows | Missing | Extra | Notes |
|---|---|---:|---:|---:|---:|---|
| `forever_dungeons` | Full addon (35 dungeons) | 35 | 35 | 0 | 0 | Exact match |
| `forever_dungeon_bosses` (catalog cols) | Full addon | 294 | 294 | 0 | 0 | Exact match |
| `forever_dungeon_boss_loot` | Full addon | 2,439 | 2,439 | 0 | 0 | Exact match |
| `forever_dungeon_trash_loot` | Full addon | 350 | 350 | 0 | 0 | Exact match |
| `forever_dungeon_quests` | Full addon | 349 | 349 | 0 | 0 | Exact match |
| `forever_dungeon_quest_rewards` | Full addon | 481 | 481 | 0 | 0 | Exact match |
| `forever_dungeon_quest_bosses` | Full addon | 93 | 93 | 0 | 0 | Exact match |
| `wc.dungeon_journal_boss_counts` + `uploaders` | 66 companion installs (`read_kills`) | 273 | 273 | 0 | 0 | Exact match (`uploaders` identical) |
| `combatlog_npc_names` | 25 logs (15 WoW: Forever + 10 Retail) | 1,162 | 1,162 | 0 | 0 | Exact match |
| `combatlog_npc_levels` | 25 logs | 728 | 728 | 0 | 0 | Exact match |
| `combatlog_npc_abilities` | 25 logs | 850 | 850 | 0 | 0 | Exact match |
| `combatlog_npc_instances` | 25 logs | 848 | 848 | 0 | 0 | Exact match |
| `combatlog_npc_mechanics` | 25 logs | 501 | 501 | 0 | 0 | Exact match |
| `combatlog_npc_places` (`ui_map_id >= 0`) | 25 logs | 517 | 517 | 0 | 0 | Exact match |
| `combatlog_npc_places` (`ui_map_id < 0`) | 25 logs + 60 runs | 69 | 69 | 0 | 0 | Exact match |
| `dungeon_runs.group_key` | 60 WoW: Forever runs | 60 | 60 | 0 | 0 | 0 diffs vs Python `group_runs()` |
| `combatlog_class_spells` | 6 real logs (3 raw + 3 companion) | 444 | 444 | 0 | 0 | Exact match vs `combatlog-player-stats.py` |
| Replay of all 25 logs + 60 runs + catalog | Same sample | — | — | 0 | 0 | 0 writes, 0 invalidations |
| Re-upload of WoW: Forever log (`gen2`) | Same sample | 1,162 / 69 | 1,162 / 69 | 0 | 0 | Exact replacement, no double-counting |

**Intended differences (documented):**
1. **Deterministic tie-breaking for shared multi-wing instance IDs** (e.g. Scarlet Monastery `map_id = 189`): Python's `DISTINCT ON (instance_id) ... ORDER BY instance_id, rank` had no tie-breaker when multiple dungeon wings shared the same `map_id` in `dungeon_run_kills`. Go orders by `(kill_count DESC, dungeon ASC)` for rank 0 and `(sightings DESC, dungeon_name ASC)` for rank 1 so incremental updates are order-independent.
2. **Order-independent `group_key` representative**: Go always sets `group_key = min(run_key)` within each connected component. On all 94 runs in `marketlens_local` and the 60-run parity sample this produces 0 differences from Python's `group_runs()`, while remaining invariant to arrival order and bridge deletions.

### 4.2 Per-item apply latency on the sample

Every item was processed individually (`batch = 1`) as `wc_worker` including `feed_claim`, delta apply, `wc.invalidate`, and `feed_ack`:

| Consumer / workload | Items | Avg | p50 | p95 | Max | Target |
|---|---:|---:|---:|---:|---:|---:|
| `dungeon_combatlog` (25 real logs) | 25 | 8.7 ms | 6.6 ms | 20.3 ms | 49.3 ms | < 1 s |
| `dungeon_run` (60 real runs) | 60 | 3.8 ms | 3.3 ms | 9.1 ms | 14.3 ms | < 1 s |
| `dungeon_catalog` (player `journal:*` saves) | 66 | 4.5 ms | 1.7 ms | 16.5 ms | 34.5 ms | < 1 s |
| `dungeon_catalog` (full 35-dungeon addon import) | 1 | 359 ms | 359 ms | 359 ms | 359 ms | < 1 s |
| `ApplyClassSpellsFromRaw` (raw log parse + DB delta) | 6 | 103.3 ms | 113.2 ms | 229.2 ms | 229.2 ms | < 1 s |

---

## 5. What still depends on Python (and plan to retire it)

1. **Per-file player class/spell source rows in `wcingest` (`combatlog_class_spells`):**
   - Today Codex's `internal/ingest/combatlog` parses only NPC facts into `ingest_combatlog_npc_*` and keeps raw combat logs on the spool disk (not in PostgreSQL).
   - **Plan:** Requested in `docs/go-native/COORDINATION.md` for Codex to add `marketlens_import.ingest_combatlog_class_spells` (keyed by `(file_key, content_sha256, class_file, level, mode, spell_id, name, periodic)`, using `class_file = ''` for unattributed blank-actor non-swing spells) populated during `combatlog.Prepare`. `dungeon_combatlog` already detects and consumes that table automatically via `to_regclass`, resolving unattributed spells in O(1) via `wc.combatlog_known_spell` — zero further worker changes needed once Codex ships it.
2. **Spell icon lookup and mirroring (`tools/update-spell-icons.py`):**
   - Fetches missing `combatlog_spell_icons` icons from Wowhead's tooltip endpoint and mirrors small/large `.jpg` files to `assets/wow.zamimg.com/images/wow/icons/`.
   - **Plan:** Port as a low-frequency scheduled `wc.job` (in `serving` or `maintenance` area, rate-limited to 5 req/s, querying only `spell_id`s missing from `combatlog_spell_icons`) once the Go server holds the static icon mirror volume.
3. **Dungeon artwork and boss portrait WebP rendering (`tools/import-dungeon-guides-pg.py`):**
   - Uses Pillow (`PIL.Image`) to resize source artwork into WebP files committed under `public/wow2008/dungeons/` and `public/wow2008/portraits/`.
   - **Plan:** The database tables (`forever_dungeon_guides`, `_guide_paragraphs`, `_boss_portraits`) are already updated natively by `dungeon_catalog` (`guide:*` scopes). Keep offline image transcoding as a release-time asset build step (or a small Go/cwebp CLI helper) since those static WebP assets ship with the web release and rarely change.
4. **Static addon capture packaging (`ForeverDungeonJournal`):**
   - Addon updates (`Data/Dungeons.lua`, `Data/Bosses.lua`, `ForeverDungeonJournal.toc`) are rare client-side releases.
   - **Plan:** Stage updates as a `dungeon_catalog_v1` JSON bundle (`scope = "catalog:forever-dungeon-journal"`) via `wcingest stage-file` (or split scopes `catalog:dungeons.lua`, `catalog:bosses.lua`, `catalog:toc`); `dungeon_catalog` applies the diff automatically.
5. **Editorial role guides (`forever_dungeon_role_guides` in `wcsite`):**
   - Hand-written route/healing/tank/DPS markdown guides are editorial content, not derived from runs or combat logs; they stay managed via admin/community import.
