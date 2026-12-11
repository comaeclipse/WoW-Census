# Live PHP/Python inventory — 2026-12-11

Read-only inventory from the live server. Traffic figures are reported only where the retained nginx logs exposed a bounded count; empty counts mean the log was rotated or unavailable, not zero traffic.

| Item | What it does | Frequency / traffic | Go replacement | Status |
|---|---|---|---|---|
| `wowcensus-hourly-armory.service` → `hourly-armory-refresh.py` | Fetches Armory profiles and source facts | hourly; last run 2026-12-11 19:45 UTC, 4m03s | `hourly_armory` + `refresh_ingest_cache` | native job exists |
| `wowcensus-daily-auctions.service` → `daily-auction-refresh.py` | Fetches and publishes auction snapshots | daily; last run 19m27s | `daily_auctions` + `refresh_ingest_cache` | native job exists |
| `wowcensus-daily-professions.service` → `daily-forever-professions.py` | Refreshes Forever profession profiles | daily; last run 4m22s | `daily_professions` | native job exists |
| `wowcensus-blizzard-discovery.service` → `discover-blizzard-characters.py` | Blizzard leaderboard/guild discovery | daily; last run 3m55s | `blizzard_discovery` | native job exists |
| `wowcensus-raiderio-discovery.service` → `discover-raiderio-characters.py` | Raider.IO discovery | daily; last run 2m18s | `raiderio_discovery` | native job exists |
| companion pull / acknowledgements | Receives and imports desktop/add-on bundles | scheduled PC task; request volume not recoverable from retained access-log tail | `companion_pull`, `ingest_submissions`, `companion_ack`, `ingest_prune` | native jobs exist |
| `wowcensus-home-observations.service` | Rebuilds homepage observation rollup/cache | daily; last run 40m, 2026-12-11 18:23 UTC | `home_activity_windows` consumer/window job | native consumer exists; legacy timer still active |
| `wowcensus-armory-spec-counts.service` | Rebuilds Armory spec/talent counts | scheduled; active at inventory time | `armory_spec` consumer | native consumer exists; legacy timer still active |
| `wowcensus-forever-class-profiles.service` | Rebuilds Forever class profiles | scheduled; active at inventory time | `profile_build` / `profile_level` maintained by the Go profile consumers and read by `Store.ForeverRaceProfileTables` | replaced |
| `build-census-cache.php`, `build-guild-index.php`, `build-guild-views.php`, talent/gear/profile builders | Derived cache and serving materializations | invoked by legacy refresh/rebuild workflows | serving-owned consumers; no ingest writer | retire after serving-owner cutover, not retired here |
| `/` and edition/page locations | GET page rendering through PHP-FPM fallback | nginx access log contains sustained GET traffic | Go `internal/web` route owner | route migration owned by Antigravity |
| `/discord/interactions` and upload receivers | POST Discord submission/upload handling | access log rotated; durable source receipts are the evidence | Go `/discord/interactions`, `/upload` | replaced |
| `/shoutbox.php`, `/shoutbox` | Site-local shoutbox writes/moderation | SQLite timestamps are not in PostgreSQL; Go route writes `shoutbox_entries`, `shoutbox_timeouts`, `shoutbox_bans` | Go `/shoutbox`, `/shoutbox.php`, `/admin` | replaced |
| `GET`/`POST /blog.php` | Blog comments | SQLite timestamps are not in PostgreSQL; Go route writes `blog_comments` | Go `/blog.php` | replaced |
| `/admin`, `POST /admin/cache/flush` | Admin views and cache controls | no PostgreSQL writer rows; cache control only | Go `/admin`, `/admin/cache/flush` | replaced |
| `import-live.py` and callers | Operator transport for source imports | manual/one-off | `manual_submissions` / `stage-file`; operator workflow remains | retire as routine server writer; keep manual tool |
| `ack-character-bundle.py` and guild/activity bundle scripts | Writes standalone guild/activity/profile bundles | `guild_roster_snapshots`: newest 2026-11-29 15:30:32Z, 17 rows/30d; `guild_roster_activity`: newest 2026-12-10 19:23:53Z, 533,374 rows/30d; Forever rosters: newest 2026-12-04 21:24:22Z, 388 rows/30d | `manual_submissions` transport plus `guild_roster_active` serving consumers; source adapter remains an operator/manual input | replaced transport; source writes remain legacy until bundle adapter lands |
| `import-classic-appearance-pg.py`, `import-appearance-pilots-pg.py` | Writes appearance observations and skin choices | newest observation 2026-10-20 15:11:26Z; 0 rows/30d; sample runs newest 2026-10-20 15:11:45Z, 0 rows/30d | retire candidate | retire candidate |

## Explicit retire candidates (not performed)

- Appearance pilot importers: no writes in the last 30 days; newest observation 2026-10-20 15:11:26Z. Retain scripts until the user approves retirement.
- The five Python source timers: superseded by the matching disabled native jobs after freeze and reconciliation.
- `build-census-cache.php` and derived builders: superseded only after the serving-owner consumers pass their cutover checks.
- `import-live.py` as a routine server pipeline: superseded by `stage-file`/`manual_submissions`; retain for operator replay and migration.

No item above was disabled or deleted by this task.
