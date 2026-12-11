# Ingest writer replacement and cutover

Base: go-native 6169c126. Round 2 is committed as 9bf4eab8. All work and testing
were local; no writer was enabled on live or its logical subscriber.

## Live writer matrix

Every row below runs through `wcingest run`, role `wc_ingest`, pool 4, ingest-area
lease and the disk/feed guards. Source facts, feed events and chunk/file receipts
commit together. Larger files/markets use the architecture's bounded transactions
and durable chunk receipts; remote ack waits for complete file receipt. They do
not hold a whole inventory or large upload in one transaction.

| Live writer | Native jobs | Enablement and budget | Validation |
| --- | --- | --- | --- |
| wowcensus-hourly-armory | hourly_armory; refresh_ingest_cache | Enable both job rows; `-hourly-limit 400`; Blizzard/bridge credentials; cache origin and Cloudflare credentials below | Retained hourly captures: 72 matching source/typed rows across 23 tables. Native spec/class-talent consumer test. Queue/cache and Armory-only census tests. |
| wowcensus-blizzard-discovery | blizzard_discovery | Enable row; Blizzard/bridge credentials; `-discovery-limit 50`, `-region us,eu,kr,tw` | Three discovery and two guild roster source rows match Python. Repeat listings record tracked evidence without pretending play. |
| wowcensus-raiderio-discovery | raiderio_discovery | Enable row; optional RAIDERIO_API_KEY; `-pages 4 -expansion-id 11` | Discovery/cursor match Python; banned members excluded; duplicate/cursor tests. |
| wowcensus-daily-auctions --publish | daily_auctions; refresh_ingest_cache | Enable both rows; `-auction-limit 10000`; edition/region flags; API/cache credentials | Ten snapshot rows and eight daily history rows match Python. House/scan emissions, older captures and retry guards tested. API responses do not identify seller owners: those rows come from companion seller scans. |
| wowcensus-daily-professions | daily_professions | Enable row; `-professions-limit 1000`; Blizzard/bridge credentials | Same retained profile/profession responses match Python; existing documented unchanged fetched_at/run_id policy applies. |
| PC companion pull task / pull-companion-uploads.py | companion_pull; ingest_submissions; companion_ack; ingest_prune | Enable rows; WOWCENSUS_API, WOWCENSUS_INGEST_TOKEN, `WC_INGEST_REMOTE_ACK=true`; transport `-limit 20` (max 200) | Verified ZIP/payload hashes, manifest/client/account provenance, all five add-on transports, sanitized combat logs, receipt-before-ack, ack retries and 14-day retention tests. Corrupt/unknown inputs stay queued. |
| import-live.py source imports, desktop/session/manual saves | ingest_submissions; manual_submissions | Enable rows; exact files staged with `stage-file`; receiver spool uses `<spool>/manual`; provenance flags below | Desktop MarketLensDB + embedded inspect test; existing real ledger, ClassicPlus, Pulse, Taiwan, Auctionator, combat and dungeon-run parity reports; standalone auction CSV tests. |

Migrations 2021, 2027, 2030, 2031 and 2032 register all jobs disabled. To enable a
specific job **after the freeze**, an operator updates its `wc.job.enabled` row.
Do not enable every row blindly. For example:

```sql
UPDATE wc.job SET enabled=true WHERE name IN
 ('hourly_armory','daily_auctions','daily_professions',
  'blizzard_discovery','raiderio_discovery','ingest_submissions');
```

Use WC_INGEST_DATABASE_URL for the intended target and WC_DATA_PATH / `-spool` for
durable storage. The binary requires the ingest role and refuses source jobs
while this database has an enabled logical subscription. That guard does not
replace the operator's PHP freeze or authorize cutover by itself.

`refresh_ingest_cache` requires WC_INGEST_CACHE_ORIGIN (explicit loopback Go/PHP
origin), CF_ZONE_ID and CF_API_TOKEN. It sends the legacy X-WoWCensus-Refresh=1
header, verifies the expected canonical URL, purges at most 25 URLs and deletes
only the exact queued_at value it handled. Failures remain queued. The serving
owner must honor that refresh header or invalidate its page cache via the feed;
this job does not reach inside the serving cache. Source jobs continue emitting
normal feed kinds independently of warming.

Before normal native fetching, enable `seed_ingest_queues` after the freeze to
walk existing profile PKs, at most 100 standard + 100 Forever profiles per run.
It preserves existing hourly due times and profession checks. Its typed cursor
commits with queue inserts; stop/disable it when both cursor lanes are done.
No routine whole-inventory seed is run by hourly/daily jobs.

## Source adapter routing

- Census and desktop/session saves: wowcensus_save_v1, including legacy
  MarketLensDB and embedded NameplateInspectDB. Raw receiver files are classified
  by their own client collection identity by manual_submissions.
- Inspects: nameplate_inspects_v1 (use the constant/CLI adapter name reported by
  validate), including complete retained client saves. Missing region/realm
  provenance stays held.
- ClassicPlus: classicplus_v1; Forever Pulse: foreverpulse_verified_v1 or the
  reviewed foreverpulse_who_v1 capture; Taiwan: tw_characters_csv_v1 with region tw.
- Ledgers: addon_ledger_v1 (Journalator including compressed archive, TSM,
  Auctionator posting rows, native/copied logs); Auctionator prices:
  auctionator_prices_v1 with original account, region and upload timestamp.
- Combat logs: combatlog_v1 with original client/source edition. Transport checks
  the companion's sanitized GUID convention before staging; it does not expose
  player GUIDs or infer uploader identity from NPC events.
- Dungeon run saves: dungeon_runs_v1. R2 DungeonJournal: dungeon_sources_v1 retains
  its scoped source and imports runs in bounded chunks with one final receipt.
- Static catalog/guide captures: dungeon_catalog_v1 has Scope, Format, CapturedAt,
  Bytes (base64) fields. Kind dungeon_catalog uses edition forever and the scope,
  never the content hash. Equal captures emit nothing; stale captures cannot
  replace a newer successful check.
- Standalone Forever auction CSV: forever_auction_csv_v1 with explicit region.
  Verified house mappings come only from the catalog; unmapped houses stay
  forever-unmapped. Price rounding/weighted median match the Python source.

`stage-file -file <original> -edition <client> -kind <adapter> -input-region <region>
-account-id <original id> -uploaded-at <RFC3339>` queues the original bytes without
calling Python or a remote writer. Automatic reception never guesses an account
from a client id. Source formats requiring missing provenance remain unacked;
provide verified metadata rather than manufacturing it.

## Armory-only census path

The profile adapter resolves identity before writes, stores the profile, then
`armory.storeCensusSource` inserts an absent authoritative `characters` row and
`ingest_character_identity` mapping, collection provenance/dataset and a character
emit in that same transaction. It follows armory_census_add's standard realm
buckets and Forever synthetic region/ruleset buckets; existing census rows are
left intact. Last login supplies first/last seen, with the legacy fetched-time
fallback when unavailable. Homepage direct evidence still uses actual last login.
The real census consumer test counts one Retail and one Forever Armory-only
character, and repeat imports add neither another source row nor another member.

## Receivers

`wcingest serve` keeps /upload and /discord/interactions database-free. They can
move first: leave import jobs disabled while PHP remains the writer. Ed25519
checks and immediate JSON reply bytes match PHP, including its signed timestamp
contract. Deferred downloads, MD5 duplicate/size/hour limits and exact player
messages run from a durable queue. A cached completion makes retries repeat the
same reply. No mail is sent: optional Resend submission email is not part of the
store-only cutover receiver, and was not requested as an external messaging action.

## Deliberate exclusions and dependencies

- Existing live Armory, auction and source ledgers are retained; historical raw
  source bodies are not recopied into snapshot JSON. Typed write triggers remain.
- PHP analytical rebuilds, current-item/market serving summaries, dungeon
  boss/loot/quest/guide/artwork rendering, cross-uploader run grouping and external
  census reconciliation are not duplicated in ingest. They remain Claude/Grok
  consumers. Ingest retains source facts and emits the agreed kinds. These
  downstream consumers must pass their owner's cutover checks before PHP stops.
- `import-live.py` SSH/push, repair-ledger-identity, classicplus-merge, workspace,
  mass crawl/reconciliation, map-house verification and cleanup wrappers are
  operator workflows, not a second routine data pipeline. No automated Go job
  changes identity merges or promotes an unverified market. Explicit operator
  migration/verification remains required.
- Standalone guild/activity bundle and appearance-pilot transports remain outside
  the listed routine jobs. The discovery roster path does retain member login and
  listed evidence. Raw Forever Pulse /who requires its reviewed scope/export;
  channel rosters are not substituted for /who. These held/manual formats must not
  be counted as imported merely because a receiver stored them.
- Unknown add-ons, unsafe bundles, unknown regions/accounts and unsupported save
  sections remain durably pending without ack. They are visible failures, not
  silently dropped sections. Pruning touches only old committed archives with
  completed remote ack, never pending files or original source ledgers.

## Single-writer stop/start order

1. Move store-only receiver traffic if desired, with Go source jobs disabled.
2. Stop/disable all five named PHP writer timers **and their active service
   processes**. Stop the PC's legacy companion scheduled task and every pending
   import-live/local-to-live process; prevent manual Python/PHP imports.
3. Let the subscriber reach the final LSN, verify source tables and sequences,
   and end/disable the subscription as Claude's cutover runbook directs. Do not
   start native source writes while PHP or subscription apply can still write.
4. Seed the native queues in bounded steps; enable the corresponding Go jobs and
   receiver-manual import. Enable remote ack only when this target is authoritative.
5. On rollback: stop Go source jobs and receivers' importing workers, wait for
   reverse replication, then restore PHP writers. Never overlap the two sets.

Stopping only a timer does not stop its running process. All five legacy service
writers and the PC pipeline must be quiescent before their matching Go writer is
started. No deployment, subscriber change, live timer stop or job enablement was
performed as part of this code task.
