# Native source-job parity - 2026-12-10

All writes used isolated local `wc_test_codex_jobs_native` and
`wc_test_codex_jobs_python` databases on 127.0.0.1:5433. No live API requests,
production writes, page refreshes or derived-table rebuilds were performed.
`api_jobs.py` calls the actual legacy Python fetch/save functions with identical
in-memory API inputs and runs the native CLI with a response replay that has no
network fallback. Comparisons sort full selected source rows and hash them.

| Job | Compared source rows | Result |
| --- | --- | --- |
| Hourly Armory (`afcb2faa`) | 20 rows across seven profile/snapshot/item/talent tables | Counts and row hashes equal |
| Daily auctions (`0b2bb098`) | 10 price observations across five markets, four datasets | Counts and row hashes equal |
| Daily professions | Two retained snapshots (one new profession snapshot), one current profile, one check row; item/talent tables empty | Counts and row hashes equal with timestamp policy below |

The hourly inputs use retained local Retail endpoint documents and a Forever
profile reconstructed from retained authoritative typed columns because its old
raw profile had been compacted. The capture records that provenance. Available
Forever media/profession bodies are retained documents; unavailable equipment
and specialization responses replay 404. Separate integration fixtures exercise
nonempty Forever equipment and talents. Auction inputs are deterministic fixtures
covering Retail commodities/realm auctions, MoP realm auctions, verified and
unmapped Forever houses, weighted prices, pet exclusion and commodity merging.
These are bounded source parity checks, not full-inventory or live-service parity.

Profession profile contents match. Go intentionally updates only `checked_at`
when the profile hash is unchanged; Python rewrites `fetched_at` and `run_id`.
Those two operational profile fields are excluded for that comparison. Run ids
are excluded from profession snapshots too; snapshot timestamps and all endpoint
payloads are compared. Check timestamps use the same fixed capture clock.
Native identity/hash/check columns absent from the legacy schema are excluded.

Artifacts are retained under
`C:\Users\skarz\Documents\MarketLensData\go-native\job-parity`:
`hourly-parity.json`, `auction-parity.json`, `profession-parity.json`, captures and
HTTP replay maps. The raw staging files remain durable and receipt protected.

Integration checks cover collision evidence/takeover and stale retry suppression,
zero-result collection emits, guild suffix identity, API refresh/rate-limit retry,
disk/feed deferral, unchanged document suppression, auction raw-byte hashes and
repeat receipts, profession rotation/check delays and mismatched Armory ids.

Routine candidate selection reads bounded indexed queues populated by incoming
source changes. Seeding preexisting inventories is a separate budgeted migration
or reconciliation; routine jobs never scan the entire snapshot inventory.

## Discovery parity

`discovery-parity.json` compares identical synthetic API responses through the
actual Python `QUEUE`, `SEED`, `character_row`, `guild_roster_record` and
`roster_members` paths and the native discovery commands:

- Blizzard: three discoveries and two guild roster source rows match by count
  and full row hash (operational discovery/fetch timestamps excluded).
- Raider.IO: one accepted discovery and one cursor row match; a banned member
  is excluded by both paths.

Queue/exclusion, duplicate suppression and transactional cursor behavior are
also covered by PostgreSQL integration tests. The bounded fixture does not prove
full-inventory exclusion parity before historical identity mappings are backfilled.

## Frequent save paths

- Save-market fixture: two new price observations and one market dataset match
  the actual Python importer by row hash. The separate empty raw census collection
  dataset is source bookkeeping and excluded from the market dataset comparison.
- Retained Journalator upload `445eea9c-`: all 179 ledger events and its one source
  ledger row match the Python parsing, keys, measures and writer statements. Region
  `us` was verified from the source SHA's imported local facts, not inferred from
  the filename. Import timestamps are excluded. The raw source is retained at its
  original companion-upload path; no live service was used.
- TSM/native fixtures verify duplicate source events, TSM realm/faction splitting
  and the Python event-key hash. Compressed Journalator decoding tests print
  encoding/raw DEFLATE/LibSerialize and reject cyclic references.

Source-only parity disables aggregate consumers in the isolated native fixture;
production resource guards remain enabled. Integration tests register their own
consumers and verify unchanged imports do not bump feed versions.

## Combat-log parity

A retained anonymized 1.52 MB Forever log (SHA starting `b8a24796`) matches Python
on all 153 rows: one file header, 53 NPC names, 12 levels, 12 abilities, 11 places,
54 instance observations and ten mechanics. The harness uses the actual Python
`read_log`/`store` path; native child names are aliased to their legacy equivalents.
Import timestamps and generation hashes are excluded. The fixture covers
single-digit dates and backslash-quoted names. Integration tests verify partial
chunks stay unpublished and duplicates do not emit again.

## ClassicPlus parity

A retained 2.66 MB ClassicPlus save matches the complete Python/Node import on
one source row and all 7,165 character rows. Archive paths/import timestamps and
native identity ids are excluded; all source identity, day, level, guild, count
and version fields match. Integration tests cover alias folding, region conflicts,
duplicates and stable-id emissions.

## Auctionator parity

A retained upload (SHA starting `ba32d607`) matches the full Python CLI import
on 25,011 daily price observations and its source row. Both use explicit US
region provenance verified against the local source ledger, the original account
manifest and upload timestamp. Only import timestamps are excluded. Integration
tests verify duplicate suppression and older-upload guards.

## Forever Pulse parity

- Verified: a 100-row sample from the retained Blizzard-verified JSONL matches
  the Python CLI's source row and all 100 character rows, including KR/US scopes.
- Reviewed /who: the original 5.31 MB source and matching reviewed export match
  Python on one source row, 19 batches and all 19,879 sightings.

Import timestamps and native identity ids are excluded. Integration tests cover
duplicates, explicit verified-name replacement and conflicting batch sightings.
No channel-roster observations or census reconciliation were performed.

## Dungeon-run parity

A retained character save and original account manifest match Python's full CLI
on one run, eight boss kills and 12 loot rows (21 source rows total), with no field
exclusions. Cross-uploader grouping is worker-owned; this single-upload fixture's
required legacy group_key equals its run key. Duplicate integration tests verify
unchanged source facts do not emit again.

## Live typed Armory storage recheck

Fresh isolated `wc_test_codex_typed_native` / `wc_test_codex_typed_python` databases
replayed the same hourly captures with live write-time typing enabled. All 72
rows across 23 audited source/typed tables match (some tables are empty in this
bounded fixture). Equipment variants/gear/equipped slots, titles, details and
slim source rows are included. Professions replay also matches with the existing
unchanged-profile timestamp policy. Reports are in the separate `typed-parity`
artifact directory, preserving the earlier reports.

Integration tests compare live CSV types/nullability for profile, snapshot,
gear/variant, profession-tier/title/slim/build and Forever talent columns. A
nonempty fixture proves two source scopes share equipment/profession bodies in
the hash store (four blobs, six refs), typed rows are filled, raw standard
snapshot columns are cleared and full profile bodies are not retained there.

## Taiwan export parity

The retained 395,190-byte `tw_names.csv` (SHA starting `7796e3d8`) matches
`import-tw-csv-pg.py` on all 3,558 `external_tw_characters` rows. Full source-column
hashes match, excluding only import timestamps and native identity ids. Python's
candidate-queue option is disabled for the comparison; native incrementally
queues the same incoming names in `hourly_armory_queue`. Tests cover merged
sightings, conflicting name slugs, resolved ids and zero duplicate emissions.

## Final writer replay (2026-12-11)

Fresh local `wc_test_codex_writer_native` / `wc_test_codex_writer_python` fixtures
replayed retained hourly/profession captures and bounded discovery/auction inputs.
The older schema dump is fixture scaffolding only; the native current column
contract remains the captured live CSV and write-time triggers.

- Hourly: 72 matching source/typed rows across 23 compared tables. Empty talent
  tables in the retained fixture remain covered by the native nonempty class-tree
  integration test, which drives actual spec/talent counter application.
- Auctions: ten snapshot rows, eight daily history rows and four market datasets
  match the actual Python job by count and row hash.
- Sellers: the real Node export + Python writer and Go importer match one seller
  and two listings exactly, including first/last seen, quantities/value and history.
- Professions and Blizzard/Raider.IO discovery replays report no source differences;
  the previously documented operational timestamp exclusions still apply.
- Discord's PHP `ds_submit` was executed locally on the same raw save bytes; the
  received/MD5/thanks text matches exactly. Signature/immediate JSON response bytes,
  deferred reply retry, duplicate and storage-failure tests run without a database.

Artifacts are under `MarketLensData/go-native/writer-parity`; no live endpoint or
subscriber was written. Source-only gold disables consumers in that isolated
fixture to avoid lag guards while there is no worker. Integration tests separately
run the actual census/spec consumers and source-transaction rollback checks.
