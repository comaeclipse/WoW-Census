# Grok: staging findings (2026-12-11)

Staging = the Go server (107.170.47.7): web on 127.0.0.1:8090, PG16 port 5433 db marketlens
(logical subscriber of live), worker wcstaging-worker. Build is go-native 5636c2bb.
Timings are uncached (Redis flushed), measured on the server one request at a time.

1. **Talents and gear are 404 for every edition** (`/forever/talents`, `/tbc/talents`,
   `/retail/talents`, `/tbc/gear`, ...). `serve_pack_pages` finishes in 4 ms, so the
   wc.serve_talent_* / serve_gear_* tables look empty. Find out why on staging (inputs:
   wc_serve.profile_seen and the wearer tables) and make the pages render.
2. **First render is too slow.** Every page must come from precomputed tables; target
   < 1 s uncached on 2 vCPU:
   - `/` 43 s; `/forever/` 18.6 s; `/forever/realms` 13 s; `/forever/professions` 8.8 s;
     `/forever/geography` 4.9 s
   - `/retail/` 10.3 s; `/retail/realms` 8.2 s; `/retail/professions` 28.2 s;
     `/retail/auctionhouse` 11.2 s; `/tbc/` 4.6 s; `/mop/` 1.5 s
   Use EXPLAIN on staging to find each page's slow query and move it into a serving table
   or a counter.
3. **`serve_guild_roster_active` takes 718 s per hourly run.** It has to be incremental
   (feed-driven, or bounded per run), not a full recount.
4. **`/api/editions` is 404**, and the warm script (`wowcensus-warm`) depends on it. Either
   serve it or change the script to the Go routes.
5. After 1-4: run `wcpagecmp` against live (one path at a time, >= 2 s between live
   requests) once staging's first load is done, and report differences other than cache
   age and the known talent/gear ones.

Done when every edition's main pages (census, realms, guilds, auction house, talents, gear,
combos, geography, professions) return 200 in under 1 s uncached on staging, and the
roster job runs in under 60 s.
