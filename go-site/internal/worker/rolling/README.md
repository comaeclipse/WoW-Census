# Exact rolling membership: implementation and publication gates

The worker registers this private scheduler path only with `WC_ROLLING_SHADOW=1`.
Keep it off in production. No website reader uses the shadow. Before activation,
resolve the identity gaps documented in the recovery checklist, verify index and
disk budgets, install capture and enable the durable consumer. The worker checks
both guard settings and the capture function. These startup checks alone cannot
certify source coverage. Shadow transactions suppress public cache invalidations.

For UTC day D, current N-day activity includes days D-N+1 through D. The previous
7-day comparison is D-13 through D-7; the previous 30-day comparison is D-59
through D-30. Observations on the same UTC day contribute once per canonical
identity and scope, regardless of sightings/imports. Edition, region, realm and
collection memberships are independent. Edition counts come from the edition
membership, never the sum of collections or daily chart bins.

The user's December 12 clarification makes realm windows **current-realm only**.
Activity from all retained observations follows the canonical character to one
current realm. Location confirmation time (profile fetch or sighting) selects
location; it never supplies activity. Equally authoritative conflicting current
locations produce `coverage/realm_unknown` contributions, not two realm counts.
Current-location candidates include census, Armory, inspects, guild rosters,
reviewed /who, ClassicPlus (day precision), and verified realm IDs mapped
within edition and region. Never treat a Forever Blizzard ID as region-unique.

`rolling_member` stores one indexed row per canonical identity, with edition,
a versioned lossless payload and its earliest expiration deadline. The payload
groups identical scope states without merging their independent contributions;
each state retains its earliest valid observation, last recent day and a 60-bit
presence map relative to that day. Flags record the
contribution actually applied, earliest current 7/30-day activity supplies
cohort charts, and `next_day` indexes the next actual contribution change.
Expired daily chart bins are removed separately through an indexed bounded
delete; pruning one histogram bin does not rewrite its contributing identities.
Lifetime counts
mean identities with actual observed activity; they do not imply that all
listed characters have a known login. A separate listed/known population and
unknown-login coverage remain necessary for homepage metadata parity.

`Apply` canonicalizes explicitly merged identities, locks only affected identity
keys in sorted hash order, rereads current facts, and applies contribution
differences in the caller's feed transaction. `Expire` reads indexed due keys
then takes the same identity locks and rereads applied state. Expiration uses
no source reader and performs no full-window distinct scan. Duplicate deliveries
write no members, counts, cohorts or invalidations. Counter keys include 64
disjoint identity shards; ingestion never directly updates these counters.

Migration 1035 replaces only an **empty, unpublished** prototype table; it
refuses populated prototype state rather than dropping contributions. Payload
decoding rejects truncation, unknown versions, duplicate scopes and overflows.
Limits are 4,096 scopes/identity, 256 KiB/payload and 16,384 loaded scope states
per processing batch. A budget violation fails the transaction for retry/item
isolation; it never silently truncates membership. No producer supplies SQL.

`Bootstrap` uses a durable primary-key cursor and a frozen initial high-water
mark, processing at most 256 canonical identities per transaction. Change capture
must be enabled first so new identities and concurrent corrections are queued.
Completion disables the bootstrap job without publishing. Restart resumes the
committed cursor. The scheduler admits one heavy bootstrap via HoldBootstrap,
defers for open collection cursors and checks Yield between 128-key pages.
Each invocation starts at most eight pages within a two-second launch window.

The authoritative reader reads census character/daily/location observations with
native bindings taking precedence over legacy bindings. Explicit merge lineage
is unioned; display names never merge identities. Native source coverage includes
profile/snapshot logins, inspects, ClassicPlus, Taiwan, verified and reviewed /who
sources, guild-member logins and seller first/last/history observations. Fetch
times and discovery/listing times do not imply activity. Retained Armory snapshots
preserve historical login days after a latest-profile update. Alias chains use a
shared dictionary; cycles fail rather than silently multiply/split membership.

PostgreSQL fixtures cover these sources under `wc_worker`, plus explicit merges,
native binding corrections, overlapping collections, realm changes, observation
deletion, unknown login/listing exclusion, duplicate replay, concurrent replay,
concurrent source commits during aggregation, failure before ack, restart and
quiet-period expiration. Randomized day sets check the bitmap math against exact
sets. These are component tests, not the requested end-to-end acceptance test.

Before publication:

- Draft 2048 captures insert/update/delete transition rows on 19 source tables,
  including both endpoints of merge changes, history and snapshot deletions.
  Direct collection reconciliation emits each bounded identity batch. Still test
  indirect alias changes, source metadata corrections, realm mapping changes,
  truncation handling and cross-table writer races. Measure transition table
  overhead on real imports before installing triggers, even with capture off.
- Resolve retained unbound sources with provenance. Run tools/rolling-source-coverage.sql
  as a diagnostic only. A clean sample cannot establish completeness.
- Verify plans on representative histories. Identity-indexed native historical
  reads can still be costly for identities with large histories; point/range
  indexes or typed source projections may be required. Never replace one full
  scan with many costly historical scans without measuring the pipeline.
- Prebuild migrations 2039/2040 indexes CONCURRENTLY under the production disk
  guards and verify the exact index definitions and validity before recording
  those migrations. Migration 1032's initial shadow state needs a measured disk
  budget and safe retirement plan for the superseded state. The 200k-identity
  local storage experiment is reproducible with `WC_ROLLING_STORAGE=1 go test
  -run TestCompactStorageFootprint200k -v ./internal/worker/rolling`; this is
  **not** either requested R2-to-website acceptance workload.
- Implement readiness/unknown-data metadata, race/class/zone serving facets,
  current-window website reads, and explicitly labeled historical snapshots.
- Complete bounded shadow bootstrap, statistical parity and expiration catchup.
  Do not use an incomplete shadow table as a zero-valued public statistic.
- Restore PC preprocessing and validated bounded transport, and test both 200k
  workloads from R2 retrieval through committed serving statistics with crashes,
  duplicates, sustained input and concurrent uncached HTTP traffic.
- Remove the superseded full-window/freshness/pack/roster jobs only after their
  replacements have passed parity and the controlled production workload.
