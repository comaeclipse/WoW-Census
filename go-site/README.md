# WoWCensus in Go (PostgreSQL + Redis) — scaffold and demo

Go push/PR checks and their current baseline are documented in [docs/ci.md](docs/ci.md).

A working starting point for moving wowcensus.io off the PHP renderer (`laragon-php/`) onto one Go
binary that reads PostgreSQL and caches page models in Redis.

```powershell
powershell -ExecutionPolicy Bypass -File go-site\scripts\demo.ps1
```

Then open <http://127.0.0.1:8090/>. The first run needs data: `python -B go-site\seed\seed_from_live.py`
(a read-only sample of production through the wowcensus-mcp daemon; about 30 s).

## What the current site is (analysis)

| Part | PHP today | Size |
| --- | --- | --- |
| Front controller + router | `public/index.php`, `src/Router.php` (regex `switch`, ~60 route shapes) | 16.5k lines of PHP in `src/` |
| Data access | `src/Db.php` (PDO + APCu query cache), SQL inline in every module | |
| Pages | `Edition.php` (census, combos, guilds, geography, talents, gear), `Market.php` + `Professions.php` (AH, items, recent sales), `Realms.php`, `GuildRosters.php`, `ForeverCharacters.php`, `Dungeons.php`, `Bestiary.php`, `Wow2008.php` (the only skin) | |
| Precompute | `build-census-cache.php`, `build-guild-index.php`, `build-forever-*`, hourly `wowcensus-data-refresh` | |
| Caching | census tables in PG, APCu, nginx 1 h page cache, Cloudflare 1 h | |
| Database | `marketlens_import` schema, ~120 tables; biggest: `characters` 8 GB, `local_auction_snapshots` 6.9 GB, `character_armory_profiles` 5.3 GB, `census_characters` 4.7 GB | ~11.2M census characters |

The importers (`tools/*-pg.py`, `import-live.py`) write `marketlens_import`; the site only reads.
That split makes a renderer swap safe: the Go server can run beside PHP against the same database.

## What this scaffold covers

| Route | Source in production | Go |
| --- | --- | --- |
| `/` | edition totals + recent sales | `home` |
| `/<edition>/` | census races, classes, combos, levels, top realms | `census` (materialized views) |
| `/<edition>/realms/` | realm explorer | `realms` |
| `/<edition>/guilds/`, `/<edition>/guild/<region>/<realm>/<name>/` | guild directory + roster | `guilds`, `guild` |
| `/<edition>/characters/?q=`, `/<edition>/character/<id>/` | character pages | `characterSearch`, `character` |
| `/<edition>/auctionhouse/` | recent add-on sales, most listed items | `auctionHouse` |
| `/item/<id>/`, `/items/?q=` | item page: price per house, 60-day chart, sales with time to sell | `item`, `itemSearch` |
| `/api/editions`, `/api/<edition>/census`, `/api/item/<id>` | `census.json` | JSON API |
| `/healthz`, `POST /admin/cache/flush` (loopback only) | — | ops |

Not ported yet: talents/gear/Armory pages, dungeons, bestiary, combat logs, skin colours, blog,
shoutbox/poll (SQLite), Markdown copies, sitemap, the 2008 skin's look.

## Layout

```
cmd/wowcensus/        main: config, pgx pool, Redis, graceful shutdown
internal/config/      env settings (WC_ADDR / PORT, WC_DATABASE_URL, WC_REDIS_URL, WC_CACHE_TTL)
internal/store/       every SQL query, typed structs (pgx v5)
internal/cache/       cache-aside JSON in Redis; site keeps working if Redis is down
internal/web/         routes, handlers, template funcs, embedded templates + CSS
db/schema.sql         demo schema (schema wowcensus): typed tables + materialized views
seed/                 seed_from_live.py: production sample -> demo database
scripts/demo.ps1      starts PostgreSQL 5434, Redis 6380 and the server
```

The binary embeds its templates and CSS, so deploying is copying one file.

## Demo data

The demo database is not production. `seed_from_live.py` takes a deterministic hash sample of
`census_characters` (2% of Forever and Retail, 25% of the smaller editions), three auction houses
(Illidan US Retail, CAMWOW US1 Realm 2 PvP Alliance, CAMWOW EU4 Realm 7 PvE Horde) with daily history,
and every add-on sale. Census percentages are representative; absolute counts are not.

Price semantics follow production: `items.asp` is the average unit price (`unit_price`),
`items.mv` the total listed value (`listed_value`).

## Cache

Each page model (not the HTML) is cached under `wc:v1:<key>` for `WC_CACHE_TTL` (5 min). Responses
carry `X-Cache: HIT|MISS <key>`. Measured on the demo: `/forever/` 86 ms cold, 3 ms warm.
After an import, call `POST /admin/cache/flush` (or let the TTL run out).

## Next steps toward production

1. Point `WC_DATABASE_URL` at a read-only role on the live database and replace the demo tables
   with views over `marketlens_import` (or query it directly) — the store layer is the only place to change.
2. Port the remaining page families from the table above, one package each.
3. Port the 2008 skin templates and `site/src` assets; keep URLs identical so nginx/Cloudflare rules carry over.
4. Run Go behind nginx on a second port, route a few paths to it, compare, then switch.
