# Native companion census parity — 2026-12-10

Local-only replay of three retained companion uploads into `wc_codex`, compared with the actual `tools/import-savedvariables-pg.py` importer in `wc_test_codex_python_parity`. The Python reference database used a schema-only copy of the legacy schema; no shared snapshot rows were modified.

## Source sample

| Client edition | Original receipt | Bytes | Lua SHA-256 |
|---|---|---:|---|
| retail | `8c1f604b-9842-44e9-b179-4438d8b35d6e` | 49863 | `d631a8e0b19d582d99463fc605a5f6a9bbf04c03ee02f115b018c7fba94664aa` |
| forever | `1416cd05-e410-4755-b304-04b1dffa8e87` | 20178 | `ed3d03b444636ac6d8ad17c87b5ecb5fc76cb352f5bf1cd4070f303fceed1211` |
| classic_era | `01824efa-6229-4693-8a67-9b2043211527` | 98409 | `3e430e0abcb1a4d14b67e6e97fdef2f96f054f4f59650449bb699e9c6f1241b0` |

## Source table comparison

| Table | Python/native rows | Matching canonical SHA-256 |
|---|---:|---|
| `characters` | 445 | `bf03e64ef2739985d8fb7ee8a02412380d85096b2e7e1ec2ed516a346c53f4ff` |
| `character_observations` | 445 | `30d314282b1a54652c4e0940c0dce7c8eb3185b641c437f0d78b73859b97a7a2` |
| `pop_samples` | 37 | `bb6788c9c648e7a5ef372ce2fb00444f7411bbf1a7295d585a4b4199a07fd58e` |
| `population_sweeps` | 3 | `393b92247c5a2674ebd54585172dc692105739ceec3655ce3612491729a49e36` |
| `population_sweep_queries` | 37 | `ed9cb92a8e0ad28fcdc0884f6d4a57f24df190b038ac03070d9e6835dc7ec296` |
| `character_location_observations` | 445 | `f146468db73528da07b2d9bcc62acfeb10343a64a5706a9cf70033e95e6cda7b` |
| `census_collection_realms` | 3 | `39025e734d797b3ce9e09c84eb99a7bba9a6e26722f2009d84d19cdc15dca9d5` |
| `datasets` | 3 | `50e6e70a6b486cc9d3c1541ee0a40128d4cd44ed65157a8eef6b7af56c5eec3a` |

Source operations admitted by the harness's 10,000-row budget: 1412.
Source SHA-256/byte-size ledger equality: **True**.
Replaying all receipts from a fresh spool leaves receipts and feed versions unchanged: **True**. The fixture subscriber received **588** character/guild keys from the initial import, so the version check is not vacuous. It is disabled after verification, retaining its queue as evidence without tripping future age guards.

## Comparison scope

All columns of the eight listed source tables are compared. `pop_samples.classes` and `races` are legacy text columns containing JSON objects; object key order is canonicalized before hashing. No values or counts are rounded or excluded.
File archive paths/modification times, execution timestamps, zero-data phase logs, stable identity ids and native operational chunk/file receipts are implementation metadata and are not expected to equal legacy import bookkeeping. Source file hashes and byte sizes are compared separately.
The first replay caught guild realm-suffix display differences in Classic Era. The native writer now applies the legacy display expansion using realm spellings present in the incoming file, and the same original byte hashes were replayed into a fresh native fixture. No intentional source-statistic difference remains in this sample.
This is census source parity for these samples. It is not a claim of downstream census/serving parity, large-file throughput, all add-on section coverage or production readiness. Unsupported captured sections remain queued without remote acknowledgement. No fetchers or production writes were run.

## Reproduction

The harness is `go-site/internal/ingest/parity/replay.py`; pass the compiled `wcingest`, retained stage `20261116-210437`, and an isolated run directory. It requires local fixture databases only, checks original receipt SHA-256 and size, copies exact bytes, invokes the real Python importer and native validate/import commands, compares row hashes, then repeats imports through a fresh spool.
The retained detailed report is `Documents/MarketLensData/go-native/parity-20261210-v3/parity-report.json`. PostgreSQL integration tests additionally cover live identity, duplicate/concurrent imports, crash rollback, chunk checkpoint recovery, R2 corruption and acknowledgement ordering.
