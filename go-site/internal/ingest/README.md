# Native ingestion progress

Binding contracts: `docs/go-native/ARCHITECTURE.md` and `COORDINATION.md`.
Branch: `go-native-codex`. Job development and parity writes remain local-only; no production cutover is included.

## Current path

1. `wcingest serve` exposes `/upload`, `/discord/interactions` and the internal
   `/v1/submissions` acceptance API. Requests do no database work. `/upload`
   uses bcrypt authentication, signed HttpOnly/SameSite session cookies and
   CSRF checks. Discord verifies Ed25519 signatures and a five-minute replay
   window, durably queues the interaction before returning type 5, then resumes
   attachment storage and completion replies from that queue after restart.
   Uploads and Discord files remain unclassified source files: receiving them
   does not import them. This is the requested store/ack scope, not the legacy
   private file browser's download/delete interface.
2. `wcingest pull` reads pending companion receipts through the API/R2 facade,
   validates exact ZIP members, manifest, ZIP/Lua SHA-256, sizes and inflation,
   and stages the original Lua plus its original receipt. Pull never acknowledges
   or prunes remote data. It obeys rate-limit retry responses and the disk guard.
3. `wcingest run` asynchronously imports `wowcensus_save_v1` submissions. Parsing
   is entirely native Go, with a data-only Lua subset and MLC1 decoding. Region,
   edition, faction and bucket identity are checked. Forever beta/live routing
   follows the Python session-time cutoff, retaining old beta collections and
   rejecting collections that span launch. Blank realms require later provenance
   recovery and currently fail closed rather than guessing a realm.
4. A deterministic plan commits at most 100 source operations per transaction,
   with a four-second transaction budget. Each chunk receipt commits with its
   source rows and feed events. A crash resumes from the first unfinished chunk;
   the file receipt and acknowledgement outbox commit with the final chunk.
5. `identity.ResolveCharacters` and `ResolveGuilds` run once per batch, before
   data-row locking/writes. Guild inputs include faction. Ingest never merges
   identities. Original observed names go to identity; only the legacy source
   columns/keys use the legacy storage-format conversions.
6. Character, daily/location sighting and guild fact changes emit the agreed
   stable-id kinds after distinctness guards. Unchanged imports do not emit.
   `ingest_character_identity` maps legacy source rows to shared identity ids.

Migration 2003 supplies the legacy-compatible authoritative census tables,
identity mappings, and chunk receipts. No serving/derived tables are written.
The ingest login/pool is restricted to `wc_ingest`, at most four connections.
The disk floor is 6 GiB; feed backpressure pauses the pass instead of dropping
submissions. Development database commands reject production/remote hosts and
all database names except `wc_codex` and `wc_test_*`.

## Verified sample and boundaries

Three retained real uploads (Retail EU, Forever EU, Classic Era EU) match the
actual Python import in all eight compared source tables by count and canonical
row hash. Source hash/size ledgers match. Replaying the same receipts from a
fresh spool changes neither facts, import receipts nor feed versions. See
`docs/go-native/ingest-parity-2026-12-10.md` for hashes, counts and scope.

This verifies census-bearing WoWCensus saves, not every possible add-on section.
Market/ledger, inspect, profession, combat-log, dungeon and additional captured
sections are rejected before import if nonempty, preserving their remote receipt
for a later supported importer. Blank realm recovery, broad mixed-source
Forever reconciliation and legacy global realm-spelling repair remain outside
this verified sample. Guild suffix display repair is bounded to the input's
observed realm spellings; no global scan/rewrite is performed.

Collection-only source changes now emit the agreed `collection` kind, and guild
realm suffixes are parsed before shared identity resolution. Public-id collisions
record evidence and perform the newer-profile takeover in the same transaction.
The hourly Armory fetch is ported with OAuth/region credential rotation, API retry
limits, guarded source-document writes and incrementally populated due queues.
Daily auction/profession ports follow this job; discovery fetching is separate. The acknowledgement sender is implemented
and tested, but deliberately not invoked by the development CLI: a successful
local parity import must not mark a production player's upload live.

## Local commands (PowerShell, from go-site)

```powershell
$env:WC_TEST_ADMIN_URL = [Environment]::GetEnvironmentVariable('WC_TEST_ADMIN_URL', 'User')
go test -count=1 -timeout=5m ./...
go vet ./...
go run honnef.co/go/tools/cmd/staticcheck@v0.8.2 ./...

$env:WC_INGEST_DATABASE_URL = 'postgres://skarz@127.0.0.1:5433/wc_codex?sslmode=disable'
go run ./cmd/wcingest migrate
$env:WC_INGEST_DATABASE_URL = 'postgres://wc_ingest@127.0.0.1:5433/wc_codex?sslmode=disable'
$env:WC_INGEST_SPOOL = "$env:USERPROFILE\Documents\MarketLensData\go-native\ingest-spool"
go run ./cmd/wcingest pull -limit 20
go run ./cmd/wcingest validate -file submission.json
go run ./cmd/wcingest import -file submission.json
go run ./cmd/wcingest run
```

`pull` requires `WOWCENSUS_INGEST_TOKEN` (or `_FILE`) and optionally `WOWCENSUS_API`.
Serve uses `UPLOAD_PASSWORD_HASH(_FILE)`, a persistent secret of at least 32 bytes
in `WC_INGEST_SESSION_KEY(_FILE)`, and `DISCORD_PUBLIC_KEY`. The internal machine
endpoint separately uses `WC_INGEST_ACCEPT_TOKEN`; it is disabled with no token.
Default listen address: `127.0.0.1:8091`. Use a separate process for serve and run.

An envelope has `source`, original receipt `id`, client `edition`, adapter `kind`,
base64 `payload`, optional original `receipt`, `filename` and `author`. Feed
editions always use source_game; client edition labels stay with receipt metadata.

`wcingest replay -file submissions.json -rate N` stages an array of envelopes at
N submissions/second. Use twice the measured production rate for the later
combined load test; staging throughput alone is not an end-to-end load result.

## Hourly Armory job

`wcingest hourly-armory -limit 400 -api-rate 8` rotates an indexed, bounded
queue across editions/regions. New authoritative character writes enqueue targets
without resetting existing due times. It does not scan or reseed the whole
character inventory. Use the existing queue when importing a legacy database;
new databases fill incrementally from ingestion.

The job keeps the legacy 12 GiB storage guard, backs off on feed lag, and fetches
outside database transactions. Captures enter the durable import spool. Standard
and Forever profiles, endpoint snapshots, item documents and Forever talent
observations remain authoritative source data. No census merge, page rebuild,
cache purge or typed serving-table refresh runs here. Identical documents change
only check timestamps and operational queue state; they emit nothing.

`-responses captured-responses.json -at <RFC3339>` selects a local response replay
with no network fallback for parity. Actual API mode reads the same global,
numbered and region-scoped Blizzard credential environment variables as Python,
and optionally the existing `ARMORY_WORKER_URL`/`ARMORY_WORKER_KEY` bridge.

## Daily auctions job

`wcingest daily-auctions -source retail,mop-classic,forever -region us,eu,kr,tw
-limit 10000` discovers bounded market batches and imports API observations at
their Last-Modified snapshot times. Verified Forever mappings are preserved;
unverified houses remain `forever-unmapped`. The feed house component is the
fully scoped raw market game, with item ids appended for `auction_item`.

Price observations and received documents are committed in chunks. Only completed
scans appear in `ingest_auction_documents`; consumers use that completion marker
(or `ingest_auction_state`) before treating a market snapshot as current. Original
API bytes remain in the durable spool; large captures use hash-verified archive
references under `api-documents`. The job writes no `items`, `history`, census
aggregate or serving rows. Cache/page rebuilding remains serving-owned.

## Daily professions job

`wcingest daily-professions -limit 1000` rotates eligible Forever profiles using
an indexed due queue: four previously sampled profiles per first sample. Success
and other checks wait 23 hours; 404 waits seven days. It verifies the returned
Armory id before accepting professions. Successful identical endpoint responses
advance check/rotation timestamps without new snapshots or feed events.
Profile changes seed this queue incrementally; initial legacy inventory backfill
is a separate explicitly budgeted reconciliation, never a routine snapshot scan.
The shared API rate limiter, disk/feed guard, durable staging and receipt
transaction apply. Only raw profile/endpoint source rows are written; serving
workers own profession catalogs, recipe tables and pages.

## Discovery jobs

`wcingest blizzard-discovery -region us,eu,kr,tw -limit 50` imports MoP PvP
leaderboards and at most 50 due guild rosters per edition/region. Incoming Armory
guild facts seed the indexed guild queue. Successful/403/404 guild checks wait
seven days; transient failures remain retryable. No inventory aggregation runs.

`wcingest raiderio-discovery -region us,eu,kr,tw -pages 4 -expansion-id 11`
rotates up to ten pages per region through the current season's 50-page cursor.
Banned members, foreign-region members and incomplete identities are excluded.
The cursor commits only after every page's staged source evidence is imported.
The client uses four requests/second, three attempts and bounded Retry-After
handling. Blizzard uses the shared credential limiter. Both jobs use the area
lock, disk guard, feed backpressure and durable chunk/file receipts.

Discovery probes incoming natural keys and source indexes instead of scanning
characters, rosters or profile inventories. Existing inventories/guild catalogs
need a separately budgeted initial queue backfill during cutover. Derived home
observations and guild counts remain worker-owned.

## Remaining source-path inventory and port order

The read-only local snapshot's `local_imports` has 5,998 population, 1,365 market,
1,346 inspect and 120 seller imports. Independent source ledgers contain 1,107
ledger files, 71 combat logs, 42 ClassicPlus sources, 34 Auctionator price sources,
19 verified external sources and 16 external /who sources. Counts measure retained
imports, not characters, current traffic or an exact recurring schedule. Companion
census/ledger/combat paths run on each pull; discovery and auctions/professions
have daily timers. Use those cadences first, retained source counts second.

| Priority / source path | Authoritative targets | Derived work left to workers | Native status |
| --- | --- | --- | --- |
| Existing: `pull-companion-uploads.py`, `ingest-saves.py`, `import-savedvariables-pg.py`, `import-functions.py`; desktop `write-session-save.js` and addon/session saves | `characters`, daily/location observations, `pop_samples`, sweeps/queries, collection realms, datasets, source/receipt ledgers | All census counts, aliases and membership | Census ported; ancillary save sections below pending |
| Existing: NameplateInspect Lua / `export-local-inspects.mjs`, `site/src/inspects.mjs` import route | `character_inspects`, `inspect_talents` | Catalog enrichment/build classification | Ported, stable identity reads in 2009 |
| 1: market snapshots from saves, `import-forever-ah-csv-pg.py`, `import-retail-ah-api-pg.py`, `import-scan-rows-pg.py` | `local_auction_snapshots`, datasets, provenance | `items`, `history`, current market summaries | API jobs and save snapshots/row scans ported; standalone CSV adapter ported (`forever_auction_csv_v1`) |
| 2: `import-journalator-pg.py`: Journalator archives/decoded uploads, TSM CSV/decoded accounting, Auctionator posting rows, WoWCensus native auctionLog and copied `market` ledgers | `addon_ledger_events`, `addon_ledger_sources` | `addon_auction_sales`, `addon_loot_sources`, `addon_loot_items`, sale-time matching | Ported source events: copied/native logs, decoded Journalator, compressed archives and TSM CSV; one event/key pipeline |
| 3: `import-combatlog-pg.py`, companion anonymized WoWCombatLog text | `combatlog_files` and per-file `combatlog_npc_names`, `_levels`, `_abilities`, `_places`, `_instances`, `_mechanics`; retained raw file | Cross-file bestiary, class spell summaries (`combatlog-player-stats.py`), place inference | Ported with typed content generations |
| 4: `import-classicplus-pg.py` / `export-classicplus-savedvariables.js` | `external_classicplus_sources`, `external_classicplus_characters`, source ledger | `merge-classicplus-pg.py` census reconciliation | Ported with alias folding; day-precision source facts remain distinct |
| 5: `import-auctionator-prices-pg.py` | `auctionator_price_sources`, `auctionator_price_days` | Auction-house matching and price summaries | Ported; requires explicit account/region provenance |
| 6: `import-foreverpulse-verified-pg.py` | `external_verified_sources`, `external_verified_characters`, source ledger | External-to-census reconciliation | Ported JSONL; verified API evidence, not /who |
| 7: `import-foreverpulse-who-pg.py` | `external_who_sources`, `external_who_batches`, `external_who_sightings`, source ledger | External-to-census reconciliation | Ported reviewed capture; scope and batch conflicts checked |
| 8: `import-dungeon-runs-pg.py`, DungeonJournal character runLog uploads | `dungeon_runs`, `dungeon_run_kills`, `dungeon_run_loot` | Cross-uploader run grouping and dungeon summaries | Ported source run/key facts; grouping remains worker-owned |
| 9: `build-forever-dungeons.py`, `import-dungeon-guides-pg.py` | Raw journal/guide source documents and provenance | `forever_dungeons`, bosses/loot/quests/rewards, guides/paragraphs/portraits | Scoped source document adapter ported (`dungeon_catalog_v1` / `dungeon_sources_v1`); derived builders remain serving-owned |
| 10: `import-classic-appearance-pg.py`, `import-appearance-pilots-pg.py` | `character_appearance_observations`, `character_appearance_skin_choices` and capture provenance | Appearance catalog/summary tables | Pending |
| 11: `import-character-bundle.py`, `import-guild-rosters-bundle.py`, `import-saved-classic-guild.py`, `sync-guild-activity.py`, Armory crawl/mass/batch/workspace/push tools | Profiles, guild roster snapshots, source guild/activity documents, fetch evidence | Armory/census merge, activity/home/rollups and cache builds | Profile adapter ported; bundle/guild source adapters pending |
| 12: `import-tw-csv-pg.py` | External TW source and character observations | Census reconciliation | Ported offline CSV; 3,558 retained source rows match Python |

`import-live.py` is a transport/deployment wrapper rather than a separate data
format. It must not be invoked by native jobs. `push-armory-pg.py` and repair,
merge, cleanup and rebuild scripts are operator migrations/reconciliation, not
routine queue consumers. PHP/JS historical HTTP import routes for census, market,
sellers and inspects share the same source families above. `/upload` and Discord
already store/ack only; downstream classification must finish every nonempty
source section before acknowledging a combined receipt. Unsupported sections stay
staged and unacknowledged; silently ignoring them is prohibited.

Market save observations use the original eight-value price points; packed ML1
and MLR1 row scans are decoded without add-on execution. Row-scan consumers must
join `ingest_row_scan_state.completed`; a declared scan can precede its chunked
rows for compatibility with the legacy parent FK. Seller source documents are
retained in `ingest_seller_observations`, without writing seller summaries.

Ledger submissions use `addon_ledger_v1`, with explicit `region` provenance on the
submission or the save's own market/auction identity context. Source events retain
the Python event keys and occurrence accounting. Region-unknown files remain
staged. Combined WoWCensus files run their census, market and ledger plans before
the final shared receipt/outbox transaction. No `addon_auction_sales`, loot rollup,
`items` or `history` rows are written. Initial source-only parity databases have
no running aggregate consumer; feed behavior is verified by isolated tests.

Combat logs use `combatlog_v1`, the original filename and explicit client edition.
Typed children are `ingest_combatlog_npc_*`; consumers join their content hash to
`combatlog_files.content_sha256`. A final hash switch publishes a complete staged
generation. Existing legacy child tables remain untouched. Raw files remain in
the durable spool; no cross-file summaries or inferred instance/place rebuild run.

ClassicPlus uses `classicplus_v1` and keeps its exact packed provenance in the
external source tables. Nameless realm aliases require one same-id/same-region
named realm; overlapping copies choose the later day, sightings, then level.
Shared identities are resolved before writes, with source rows remaining isolated
from canonical /who/census observations. Reconciliation is worker-owned.

Auctionator daily prices use `auctionator_prices_v1`, with `account_id`, `region`
and the manifest's `uploaded_at` on the submission. Unknown-region sources stay
staged; the parser never guesses an economy's region. Install ids match Python's
hash, day offsets start at 2020-01-01, and older uploads cannot overwrite newer
days. These are install/economy observations, not verified auction-house scans;
the feed house component is `auctionator:<region>:<economy>-<faction>`.

Forever Pulse verified JSONL uses `foreverpulse_verified_v1`; the reviewed manual
/who export uses `foreverpulse_who_v1` (`raw` base64, `summary`, `csv`). The raw
SHA, reviewed scope, counts, batch metadata and observation conflicts are checked.
Channel rosters are never imported as /who. Verified name reuse requires explicit
`replace_reused_names`, matching Python's opt-in. Newer source evidence stays in
external provenance tables and emits shared character ids; no census merge runs.
The staging payload budget is 64 MiB; larger offline exports need source batches.

Dungeon character run logs use `dungeon_runs_v1` with the original manifest's
`account_id`. Run and kill keys match Python without storing player names. Source
summaries, kills and most-complete loot observations emit `dungeon_run` after
change guards. The legacy required `group_key` initially equals the run key;
cross-uploader grouping belongs to serving. No bestiary place inference runs.

## Live Armory storage contract

`live-columns-2026-12-10.csv` is the captured pg_catalog column contract.
Migration 2019 copies the live write-time source typing functions and triggers,
without backfills, inventory scans or role changes. It types gear/variants,
profession tiers, titles, details, slim builds and Forever talent tooltips and
clears/trims raw columns exactly as those definitions do. In particular the
Forever definition retains its small other endpoints; it is not a blanket column
drop. Migration 2006's checksum stays unchanged.

Full response bodies live once per hash in `ingest_armory_documents`; the scoped
`ingest_armory_document_refs` points to them and carries checked_at. Missing
standard endpoint responses are preserved from these indexed refs rather than
reading cleared snapshot JSON. Direct profile batches retain the full document
here too. The forward deduplication migration is capped at 5,000 native docs;
larger existing inventories require a separately budgeted migration.

## Ingest scheduler

`wcingest run` uses `internal/worker/sched` for the `ingest` area as `wc_ingest`,
with the same pool of at most four connections. Migration 2021 registers
`ingest_submissions`, `hourly_armory`, `daily_auctions`, `daily_professions`,
`blizzard_discovery` and `raiderio_discovery`, all disabled. Deployment owns
activation. Disabled jobs never construct API clients or make requests.

The shared scheduler renews the area lease and writes `wc.job_run` duration,
rows_in, WAL and temp deltas. API jobs keep rate limits and disk/feed waits, with
a 45-minute run budget; the source-file pass has a 45-second budget and bounded
attempt count, rotating past retained failures. Manual local replay commands
share an additional process lock with scheduled work. `WC_DATA_PATH` selects the
PostgreSQL data volume for the scheduler's 12 GiB disk floor (otherwise spool
volume). Existing job-specific guards remain enabled.

`wcingest stage-file -file <save> -edition <client> -spool <path>` classifies and
durably queues supported offline files without a database. Use `-input-region`,
`-account-id` and `-uploaded-at` for original provenance where required, or an
explicit versioned `-kind`. Inspect client saves retain beta/live/Hardcore source
routing. Unknown formats remain unimported; HTTP reception still only stores.

### Taiwan character CSV

`stage-file -edition forever -input-region tw -kind tw_characters_csv_v1`
accepts the legacy Taiwan export. Imports preserve Python's per-slug maxima,
first/last sightings, nullable attributes and first name. Shared identities resolve
before source writes; source rows emit changed `character` ids and incrementally
seed the hourly Armory queue instead of scanning the candidate inventory.
Batches contain at most 100 rows. The receipt records completed chunks atomically.
No census reconciliation is performed. The retained 395 KB export matches Python
on all 3,558 rows; repeat imports emit nothing.

## Homepage activity coverage (round 2)

Each adapter calls `wc.record_activity` through `source.Activity` in its source
write transaction. The database owns the future and 16-day filters. Integration
fixtures run writes as `wc_ingest`, inspect evidence inside the transaction,
verify it is invisible outside it, and roll back both source and activity.

| Importer | Activity evidence | Listed-only evidence |
| --- | --- | --- |
| Standard Armory profiles and responses (hourly, profession/other endpoint captures) | Profile/snapshot last login | None; fetch time is not play |
| Forever Armory responses/profiles/snapshots | Last login | None |
| Inspects, including complete client saves | Captured epoch seconds | None |
| ClassicPlus | Last seen UTC day; surname joined exactly as the reference does | None |
| Taiwan export | First and last seen | None |
| Forever Pulse verified | Last login | Verified timestamp |
| Forever Pulse reviewed /who | Batch last observed timestamp | None |
| Blizzard PvP/discovery and Raider.IO | None | Every incoming listing, including previously queued/known identities |
| Blizzard guild rosters, including Forever | Member login when supplied | Store time for each member |
| Companion seller observations | First/last seen plus each history stamp | None |
| Companion census population and desktop/session census saves | Consumer-owned; deliberately no importer call | Consumer-owned |
| Companion item/row scans, daily auctions, Auctionator prices, Journalator/TSM/native ledgers | None: these price/event formats do not provide a verified player identity plus play timestamp in the reference activity function | None |
| NPC-only combat logs and dungeon runs | None: no reference activity source; private uploader/group hashes are not shared character identities | None |

Legacy reference source handling: `homepage_guild_observations` and
`homepage_leaderboard_observations` are derived materializations; their incoming
roster/listing facts now record directly, without copying legacy UUIDs or scanning
those tables. Standalone `guild_roster_snapshots` / `guild_roster_activity` and
`forever_armory_guild_rosters` bundle transports are not yet adapters; the native
discovery roster path stores the corresponding typed member evidence when
provided. No login is fabricated from a roster listing. Census character,
location/daily observation, and sweep sources remain owned by the census consumer.

Migration 2024 invalidates both owners for identity changes, and the current owner
on deletion, across every identity-keyed ingest source. Profiles invalidate all
four character/profile/inspect/profession kinds. House/run/file keys retain their
own key domain. The move-A-to-B-then-delete test covers both owners. Native spec
captures fill typed `active_spec_id`; a missing specialization field preserves
it. Existing live typing triggers populate selected class talents and typed builds
(tree 0), and an end-to-end native fetch/consumer test verifies spec/talent totals.

`dungeon_catalog` is registered in 2024: edition `forever`, key the catalog or guide
scope, never a content hash. Registration does not enable a serving consumer.

## Final writer replacement status

See [CUTOVER.md](CUTOVER.md) for every live writer, enablement flags, stop/start
ordering, test evidence and explicit exclusions. All 12 ingest job registrations
remain disabled. Receiving files is independent of enabling source writes.

Historical auction `history` and seller/listing compatibility writes are now
explicitly ingest-owned by the user's 2026-12-11 task; current `items` and derived
market summaries remain serving-owned. New seller history and scan metadata are
typed. Legacy `sellers.hist` / `datasets.seller_meta` retain source export shapes
only for compatibility. Dungeon source bytes are original received documents,
referenced by typed scope/hash/time columns; no derived dungeon table is written.
