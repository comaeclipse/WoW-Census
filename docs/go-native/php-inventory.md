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
| `wowcensus-forever-class-profiles.service` | Rebuilds Forever class profiles | scheduled; active at inventory time | missing | data-bearing gap |
| `build-census-cache.php`, `build-guild-index.php`, `build-guild-views.php`, talent/gear/profile builders | Derived cache and serving materializations | invoked by legacy refresh/rebuild workflows | serving-owned consumers; no ingest writer | retire after serving-owner cutover, not retired here |
| `/` and edition/page locations | GET page rendering through PHP-FPM fallback | nginx access log contains sustained GET traffic | Go `internal/web` route owner | route migration owned by Antigravity |
| `/discord/interactions` and upload receivers | POST Discord submission/upload handling | access-log tail includes ordinary GET traffic; POST count unavailable in retained tail | Go `/discord/interactions`, `/upload` receiver | receiver exists; downstream bundle gaps remain |
| `/shoutbox.php`, blog/admin write handlers | Site-local comments, votes, shoutbox moderation | traffic count unavailable in retained tail | Go store/POST routes | route migration owned by Antigravity |
| `import-live.py` and callers | Operator transport for source imports | manual/one-off | `manual_submissions` / `stage-file`; operator workflow remains | retire as routine server writer; keep manual tool |
| `ack-character-bundle.py` and guild/activity bundle scripts | Writes standalone guild/activity/profile bundles | manual/companion-dependent | missing | data-bearing gap |
| `import-classic-appearance-pg.py`, `import-appearance-pilots-pg.py` | Writes appearance observations and skin choices | manual/pilot reports | missing | data-bearing gap |

## Explicit retire candidates (not performed)

- The five Python source timers: superseded by the matching disabled native jobs after freeze and reconciliation.
- `build-census-cache.php` and derived builders: superseded only after the serving-owner consumers pass their cutover checks.
- `import-live.py` as a routine server pipeline: superseded by `stage-file`/`manual_submissions`; retain for operator replay and migration.

No item above was disabled or deleted by this task.
