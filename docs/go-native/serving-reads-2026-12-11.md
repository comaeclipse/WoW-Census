# Serving reads after the 2026-12-11 cutover work

Pages no longer read a table that only a PHP timer refreshes. The replacements are in migrations 3004 and 3005. `internal/web` has no `marketlens_import` query. The reads left in `internal/store` are ingest source tables (profiles, gear, rosters, auctions, census characters, inspects).

## What replaced each PHP table

| PHP table | Go replacement | How it stays current |
|---|---|---|
| `census_guilds` | `wc.serve_guild_id`, `wc.serve_guild_game`, `wc.serve_guild_alias` | Row trigger on `wc.census_cnt_guild`. Forever list counts come from `wc.census_cnt_guild_scope` (`n`, `n_active`). Id is `wc.guild_hash_id(edition, wc.guild_scope(edition, cgame), guild)`. |
| legacy guild URLs | `wc.serve_guild_alias` | Filled once by `wc.serve_fill_guild_alias()` when `census_guilds` still exists, and derived for current guilds whose per-realm hash differs from the scope hash. Staging has already dropped `census_guilds`, so only the derived aliases are there. Run the function on a database that still has the table if dissolved-guild URLs from live must resolve. |
| `census_item_wearers`, `census_item_wearer_splits` | `wc.serve_item_wear`, `wc.serve_item_split`, `wc.serve_item_slot_n` | Diff of `wc.serve_item_applied`, chained onto the `serve_armory_sample` apply (no extra feed consumer). `serve_item_wear_backfill` walks profiles the feed has not applied yet. |
| `talent_page_*`, `gear_page_*`, `forever_talent_page_*`, `forever_gear_page_*`, `talent_gear_*`, `forever_talent_gear_*` | `wc.serve_talent_page_*`, `wc.serve_gear_page_*`, `wc.serve_talent_gear_*` | Job `serve_pack_pages` (15 min), from `wc_serve.profile_seen` and `wc.serve_item_applied`. Forever reads the same tables with `source_game = 'forever'`. |
| `forever_class_profile_rollup`, `forever_race_profile_*` | `wc_serve.profile_*` | `serve_class_race` already maintains those aggregates. `ForeverClassRollup` and `ForeverRaceProfileTables` read them. The class and race pages already did. |
| `guild_roster_active_counts`, `guild_profile_active_counts`, `guild_roster_active_meta` | `wc.serve_guild_roster_active`, `wc.serve_guild_profile_active`, `wc.serve_guild_roster_meta` | Job `serve_guild_roster_active` (hourly), `wc.serve_refresh_guild_roster('2026-09-23 05:00:00+00')`. Reads rosters, profiles, and characters. |
| `homepage_guild_observations`, `homepage_leaderboard_observations`, `homepage_observation_stats` | `wc.home_activity_stats` | Already the homepage source (tracked, seen 7d, prior 7d, daily, last observed). No second table. |

The three jobs are enabled in migration 3005. `wcworker` runs them on the maintenance pool. They write `wc` tables, not the PHP tables, so they can run while PHP is still writing the old ones. After cutover, stop the PHP timers; nothing else refreshes those old tables, and no page reads them.

Talent and gear packs are not byte-identical to PHP. Realm and faction on a talent row are empty (profile rows do not carry them). Gear slots use the page's slot numbers. Runes are empty. `wcpagecmp` reports the rest.

## Cache invalidation

A writer inserts the page key into `wc.page_invalidation` in the same transaction (`wc.invalidate`). The web process deletes that outbox once a second (`SET LOCAL transaction_read_only = off`, which the read-only web role is allowed to do) and `Cache.Evict` drops the key from the process LRU and from Redis (`wc:v2:` + key).

| Change | Keys evicted |
|---|---|
| Census character batch | `skin:census3:{edition}`, `skin:realms2:{edition}`, `skin:combos:{edition}`, `skin:geography:{edition}`, `skin:guildsindex:{edition}`, `censusjson:{edition}`, `skin:home` |
| Guild counter row | `skin:guildsindex:{edition}`, `skin:guildroster:{edition}:{id}` |
| Armory equipment | `skin:itempage:{edition}:{item}`, `armory-char:{edition}:{public id}` |
| Class/race profile apply | `skin:classes:{edition}`, `skin:races:{edition}` (already) |
| Pack job | `skin:talents:{edition}`, `skin:gear:{edition}` |
| Roster recount | `skin:guildsindex:{edition}` |

`TestEvictDropsRedisKey` stores a page in miniredis, evicts it, and shows the next read misses. `TestDrainInvalidations` empties the outbox. The guild, item, and pack tests check that the keys are queued, and that a replayed equip queues nothing.

Pages refreshed only by TTL (nothing writes their key into `wc.page_invalidation`):

- auction house (`skin:ah2`)
- professions and one profession (`skin:professions`, `skin:profession`)
- combat logs (`skin:combatlogs`)
- dungeons, dungeon guides, NPCs, spells
- skin colors (`skin:skincolors`)
- class combat calculator (`skin:classcombat`)
- markdown, FAQ, blog, donate

An item or character page cached before the backfill reaches that character stays until TTL, or until a later `armory_profile` emit. The backfill itself queues the keys as it applies.

## Page comparison

`go-site/cmd/wcpagecmp` fetches each path from live and from the Go server, one live request at a time, at least two seconds apart. It strips `Page generated`, a `"generated"` JSON field, and `?v=` / `?t=` cache busters, then prints the first line that still differs.

```
wcpagecmp -live https://wowcensus.io -go http://THE_GO_ORIGIN
```

The Go HTTP origin is not deployed on staging yet (the tasking note leaves that to the web deploy). This run did not compare live pages.

## `marketlens_import` reads still in `internal/store`

No page reads `census_guilds`, `census_item_wearers`, `census_item_wearer_splits`, `talent_page_*`, `gear_page_*`, `forever_talent_page_*`, `forever_gear_page_*`, `talent_gear_*`, `forever_talent_gear_*`, `forever_race_profile_*`, `forever_class_profile_rollup`, `guild_roster_active_*`, `guild_profile_active_counts`, or the `homepage_*` observation tables.

Remaining reads are ingest sources:

- Armory and character pages: `character_armory_profiles`, `character_armory_snapshots`, `character_armory_slim`, `character_armory_details`, `character_armory_gear`, `armory_item_variants`, `character_armory_builds`, `character_armory_profession_tiers`, `character_armory_profession_chars`, `character_armory_titles`, `armory_talent_text`, and the `forever_armory_*` equivalents including `forever_talent_tooltips` (a tooltip catalog, not a page timer).
- Guild roster pages: `characters`, `armory_guild_catalog`, `guild_roster_snapshots`, `forever_armory_guild_rosters`, `blizzard_guild_rosters`, `guild_roster_activity` (stored roster logins, not the hourly count), `character_inspects`. The hourly counts themselves are `wc.serve_guild_*`.
- Census timestamps and samples: `pop_samples`, `datasets`, `characters` joined from `wc.census_member`.
- Auctions and ledger: `local_auction_snapshots`, `addon_auction_sales`, `addon_ledger_events`.
- Professions: `items`, `datasets`, `pop_samples`, armory profession rows, forever profession snapshots.
- Samples: `character_inspects`, `character_armory_profiles`, snapshots, builds, gear.
- Skin colors: `character_appearance_latest`, `forever_skin_sample_meta`, `forever_skin_race_queries`, `forever_skin_samples` (collector samples, not one of the timer tables in the task).
- Admin: datasets, auction snapshots, population sweeps.

`internal/web` does not query `marketlens_import`.
