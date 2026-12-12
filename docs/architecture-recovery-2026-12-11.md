# Architecture recovery — December 11, 2026

The brief is **not complete**. The production recovery and interim guards below
are deployed. The exact rolling membership replacement, incremental serving
metadata/pages/rosters, complete public-route audit, local compute restoration,
and server-wide database work/temp budgets remain open.

## Deployed recovery

- Enabled `pg_stat_statements` (`track=all`), I/O timing, lock-wait logging at
  200 ms, and large-temp logging through a controlled three-second maintenance
  restart. No statistics were reset. Rollback/config evidence is under
  `/var/lib/wowcensus-maintenance/statement-monitoring-20261211T233237Z`.
- Removed all 20 obsolete `census_dirty_*` triggers after checking that each
  enabled Go replacement trigger exists. The 23 Go feed triggers remain.
  The old table/functions are retained for rollback; other PHP-era triggers
  remain until their replacement is demonstrated.
- Added durable permanent-error quarantine and failure alerts. Original source
  files stay retained and are not acknowledged. Transient import and scheduled
  job failures back off exponentially; repeated scheduled failures raise a
  durable alert. External Resend delivery is configured and actual inbox receipt
  has been confirmed by the user (details below).
- Fixed the recovered Forever path that looped over 100 operations inside one
  large transaction. Recovery now freezes a durable realm-assignment snapshot
  before source writes, and normal chunk receipts checkpoint the bounded
  transactions. Chunk versioning permits safe replay of older partial plans.
- Completed source hashes skip parsing/upserts on subsequent transport receipts.
  A completed receipt also skips preparation on replay.
- Split API fetching, transport, and import scheduler areas. A network crawl
  no longer holds the import-area lock. Producer/import-drain ownership races
  are normal deferred work, rather than failures of the API job.
- Reduced collection reconciliation from 5,000 to 200 identities, census claims
  from 500 to 100, and moved collection re-emission after character work.
- Added committed-input event guards to the four worst timers. Empty/unchanged
  statements emit nothing. Events are separate per transaction, not a shared
  generation row. Rollbacks, racing arrivals, and late lower-ID commits are
  tested. These guards **do not replace the full computations when data changes**.
- Replaced the auction job's multi-item history sort with indexed per-item
  latest-name probes. Removed unconditional name-dictionary and admin-model
  warm-up loops from the web process.
- Item HTTP handlers use serving wearer counters and no longer execute the
  raw full-inventory wearer/pool fallback. The older detailed comparison model
  is not populated by these handlers. Serving-model completeness, including
  any omitted comparison fields and unfinished Retail wearer backfill, remains
  an acceptance gap; missing data must not be described as zero wearers.
- Bounded web pools (data 4, separate site pool 2), query/lock time and total
  page-loader duration. Added loopback-only heap/GC/goroutine/pool metrics.
  Applied GOMEMLIMIT / MemoryHigh / MemoryMax: web 384 MiB / 512 MiB / 768 MiB;
  ingest 384 MiB / 768 MiB / 1 GiB; worker 192 MiB / 256 MiB / 512 MiB.
  These are service safeguards, not a completed server-wide database budget.

Source commits: `08271a09`, `2d40a58f`, and subsequent recovery commits on
`codex/architecture-recovery`. Deployment scripts record binary checksums and
rollback paths. The current web release after the queue-order fix is
`/srv/wowcensus/releases/20261212T001004Z-reliability-queue`.

## Exact blocking evidence

Historical ingest PIDs 85109 and 85612 timed out updating the per-edition
`wc.activity_tracked` row in `record_activity`. Long census transactions held
that shared counter. Both ingestion and census also exhausted the advisory
lock table; census activity was observed holding 5,000 advisory locks.

After lock logging was enabled, ingestion PID 88541 waited on transaction
585925, held by census PID 88550, while inserting/updating `wc.feed_pending`.
The collection consumer re-emitted a collection before processing the rest of
its character batch, retaining that queue-row lock during subsequent work.
The queue-order fix moves that operation to the transaction tail. Further
controlled contention/crash testing is still needed before closing P0.

## Actual measurements

The original post-cutover audit measured a 34.9-minute zero-ingest window and
derived approximately **1.19 GB/hour WAL, 10.7 GB/hour temp, and 142 GB of PG
block reads in that window**. Its physical-read samples were 14–68 MB/s.
Those are the baseline audit's estimates/rates, not a new matched benchmark.

An isolated local PostgreSQL 18 fixture imported 200,000 character-day sightings
for 2,000 characters through the production preparation/chunk/receipt path:

| Metric | Initial import | Duplicate source under a new receipt |
|---|---:|---:|
| Elapsed | 62.812 s | 0.077 s |
| Cluster WAL delta | 100,815,016 B | 8,296 B |
| Sighting inserts | 200,000 | 0 |
| Maximum sightings per transaction | 100 | 0 |
| Job slices | 2 | 1 |

The fixture includes a write-audit trigger used to verify transaction bounds.
WAL includes that instrumentation. There is no representative pre-change
200,000-sighting benchmark. This test covers source writes, hash deduplication,
chunk resumption and receipts; it does **not** establish all downstream aggregate
or sustained queue-throughput acceptance criteria. The separately run full Go
suite used real PostgreSQL integration tests. Targeted tests cover producer/drain
collisions, quarantine, crash resumption, realm stability, and committed-input
event races. Vet passes. Staticcheck reports the same 17 pre-existing findings
as the original `9217c16a` checkout; no new findings remain from this change.

Isolated origin probes against the production data used Redis disabled and
page-cache TTL/stale both zero. Logs confirm model-cache MISS:

| Route | Earlier production MISS | Isolated recovery probe |
|---|---:|---:|
| `/forever/item/13064` | 9,566.9 ms | 98.203 ms |
| `/forever/item/270227` | 11,949.0 ms | 13.113 ms |
| `/forever/item/24222` | 6,338.0 ms | 13.268 ms |
| `/retail/item/215174` | 4,531.8 ms | 58.422 ms |
| `/retail/item/194399` | 2,733.4 ms | 11.562 ms |
| `/forever/` | not paired | 4.340 ms |
| `/retail/` | not paired | 4.313 ms |
| `/forever/gear` | not paired | 9.642 ms |
| `/retail/gear` | not paired | 3.317 ms |
| `/` | not paired | 14.906 ms |

These are individual requests under different temporal workloads, not
population-level p95 estimates. They do not prove every public route is cheap,
or that serving-table freshness and statistical coverage are complete.

Production observation: **December 11, 6:15:44–6:20:43 pm CST**
(December 12, 00:15:44–00:20:43 UTC), 11 samples over 299.973 seconds:

| Metric | Observed |
|---|---:|
| WAL delta | 61,518,304 B |
| Temp-file delta | **2,801,249,458 B** |
| PG block reads (8 KiB blocks) | **25,649,881,088 B** |
| Physical root-disk reads | **17,061,785,600 B** |
| Host CPU busy / I/O wait | 38.47% / 5.06% |
| Maximum sampled feed depth / age | 59 / 7.142 s |
| Maximum sampled waiting locks | 0 |
| Minimum free disk | 12,642,717,696 B (**11.775 GiB**) |
| Web maximum sampled cgroup memory | 313,315,328 B |
| Ingest maximum sampled cgroup memory | 545,288,192 B |
| Worker maximum sampled cgroup memory | 19,963,904 B |
| Web / ingest / worker CPU time | 24.689 / 0.177 / 1.876 s |
| Observed service restarts / new deadlocks | 0 / 0 |

Raw samples and the numeric summary are in `recovery-evidence/`. PG block reads
can hit the OS cache and are separate from physical disk reads. Sampled zero
waiters does not prove zero sub-sample lock waits. Memory includes cgroup-charged
file cache and is not Go heap. This window includes old full-window work and
**disk-guard refusals**, so it is not a healthy matched normal-workload benchmark.
Do not extrapolate it into a claimed daily saving. The temp and read totals
show that steady-state architectural acceptance still fails.

Auction imports resumed: at least 67 completed market submissions and 436,778
changed source rows were observed after recovery v2, plus a completed companion
save. Hourly Armory completed successfully. The whole daily-auction job has not
been demonstrated complete. Twenty submissions were quarantined for missing
Auctionator region provenance, and two transient submissions remained pending
at the end of this observation. The disk guard again paused some starts. These
are unresolved P0 outcomes, not success claims.

Follow-up at December 11, 6:38 pm CST: verified redundant deployment candidates
and server-side archive copies were removed, reclaiming **386,430,840 B**.
The local bundles, actual rollback binaries, source files, and receipts remain.
The original 12 GiB start / 6 GiB hard disk guards were preserved. Ingestion
resumed: eight completed companion saves (27,781 changed source rows) and 92
auction submissions (436,778 changed source rows; later duplicate submissions
changed zero facts). One transient submission and 20 quarantined submissions
still remained. All three Go services were active. Free disk remained close to
the start guard; this cleanup is not a substitute for eliminating recomputation.
Cleanup evidence is in `recovery-evidence/candidate-cleanup.json`.

## Why the PC path disappeared

`docs/go-native/cutover.md` records the PC companion pull task being disabled at
21:33 UTC and server writer jobs being enabled during the cutover. The native
writer matrix in `go-site/internal/ingest/CUTOVER.md` maps the former PC pull
task to server `companion_pull`, import, acknowledgement and prune jobs. Its
"local-only" wording describes development/parity validation, not production
compute placement. There is no recorded architectural rationale for moving
downloads, parsing and normalization to the droplet. The intended PC/remote
split has **not yet been restored**.

## Recurring-work audit and remaining implementation

| Job/work | Justification with no new input | Remaining correction |
|---|---|---|
| `census_seen_windows` | None when its observation-day anchor and sightings are unchanged | Guard skips clean runs; replace changed runs with exact membership and indexed expiry |
| `census_realm_windows` | None when winners/collection anchors are unchanged | Replace with contribution deltas and expiry |
| `serve_page_fresh` | Metadata should be maintained at commit | Remove scans and replace all counts/freshness metadata; separate zone/realm serving maintenance |
| `serve_pack_pages` | None without relevant profile/gear changes | Replace indexed-position whole packs with stable incremental serving rows |
| `serve_guild_roster_active` | None without roster/profile changes; fixed activity cutoff | Durable affected-guild processing, exact removals and profile-to-roster dependencies |
| `serve_item_wear_backfill` | One-time reconciliation only | Finish, retain cursor and permanently stop once done; avoid inventory edition rescans |
| `home_activity_windows` | Real clock boundaries can expire activity | Replace repeated distinct scans with exact rolling membership/expiry |
| `companion_pull` | Polling external upload availability is necessary without push notifications | Restore PC download/parse/normalize/dedup stage; transmit bounded validated batches |
| `companion_ack` | Pending durable acknowledgements need delivery/retry | Query pending outbox only; retain receipt-before-ack invariant |
| Armory/discovery/auction/profession API jobs | External state can change without local input | Bound source work/cursors, preserve rate limits, conditional fetches and unchanged-body guards |
| `refresh_ingest_cache` | No work if its queue is empty | Verify/replace all remaining invalidation paths before removing cache warming |
| `seed_ingest_queues` | One-time reconciliation only | Currently disabled; retain resumable cursor |
| `ingest_prune` / retention jobs | Time causes retained data to expire | Indexed due work, bounded transactions and scope-specific maintenance |
| `wc_reindex` | A weekly calendar is not evidence that reindexing is needed | Measure bloat/benefit and replace unconditional maintenance policy |
| Health sampling / job-history retention | Observability and elapsed retention are relevant | Keep bounded, low-cost sampling/retention |
| Web name/admin warming loops | None without a reader or changed input | Unconditional loops removed; the requested name fallback still needs a serving dictionary |

Still required: full trigger replacement inventory;
complete controlled P0 reconciliation; exact rolling membership/expiration;
incremental realm/zone/race serving counters; committed freshness metadata;
incremental page packs and rosters; all-route indexed-query verification;
local Go preprocessing and bounded authenticated batch transport; server-wide
heavy-query/temp budget; PostgreSQL role/pool alignment; workload-based checkpoint
and WAL compression tuning after waste is removed; verified obsolete storage
cleanup; and the complete nine-part acceptance suite with matched before/after
workloads and longer sustained-ingestion observations.

## Approved statistical definitions and implementation status

The user approved current UTC calendar-day windows, automatic expiration during
quiet periods, and canonical identity uniqueness across an edition. For UTC day
D, the current N-day interval is [D-N+1,D], inclusive. Independent region, realm
and collection membership must remain available; overlapping collection totals
must never be added to produce edition totals. Alias changes, explicit identity
merges, transfers, source corrections and deletions must retract obsolete
contributions while preserving genuinely distinct identities.

The new local rolling package stores a 60-day presence bitmap per identity and
scope, earliest valid activity, applied contributions and indexed expiration
deadlines. Counter shards contain disjoint identity sets, avoiding an edition
counter row on import transactions. PostgreSQL tests pass concurrent replay,
duplicate no-write checks, corrections/removals, scope changes, quiet expiration
without source reads and transaction rollback. Randomized membership tests
compare with explicit day sets. Census and native authoritative source readers
are implemented, including historical Armory snapshot logins; source fixtures
under `wc_worker` cover 13 adapter/evidence cases. Listings/fetches add no play.
Bounded bootstrap has a durable cursor and frozen initial high-water mark;
concurrent source changes survive acknowledgement and failure-before-ack tests.
**This engine is disabled and undeployed**: complete dependency/change-event
coverage, production-sized read plans, bootstrap execution, known/unknown-login
metadata, serving facets/integration, parity and sustained acceptance remain
required. The production interim guards still preserve the old statistical
definitions. Activation gates are documented in
`go-site/internal/worker/rolling/README.md`.

## External failure delivery, December 11, 7:51 pm CST

Production now uses the existing send-only Resend key and verified site sender
`contact@wowcensus.io`, delivering to the user-approved address
`jordan.meeter@gmail.com`. Alert-only migrations 1033 and 2038 were deployed;
rolling migration 1032 was deliberately not deployed. The new independent
`wcalert.timer` sends at most one digest of 50 incidents each minute. Job alerts
and ingestion alerts capture durable notification snapshots in their original
transactions. Resolution cannot delete an unsent snapshot. Digests retain a
frozen body and provider idempotency key, exponential retry, malformed-message
quarantine and bounded indexed retention. No database transaction or connection
is held during HTTP. Authentication/sender failures back off six hours; provider
response bodies, credentials and source payloads are not included in messages.

The sender uses one connection under `wc_maint`, a 5-second statement timeout,
1-second lock timeout, 24 MiB Go memory target, 48 MiB MemoryHigh and 96 MiB
MemoryMax. Source ingestion and existing disk guards were unchanged. Local real
PostgreSQL/HTTP tests passed retry payload stability, concurrent digest claims,
50-incident bounds, quarantine and incident resolution retention.

Resend accepted the labeled test at 01:51:08 UTC December 12 (provider ID
`01a267f2-65b8-7da9-9991-5feec4a393fd`), and accepted the existing-incident digest
one second later. Outbox check: 0 unbatched events, 2 accepted digests, 0 retrying
or quarantined digests. The user subsequently confirmed actual inbox receipt.
Resend idempotency keys expire after 24
hours, so an ambiguous send left unresolved beyond that interval can duplicate
an email. Ingestion receipts/statistical counters are unaffected by this email
delivery limitation. Rollback is to disable/stop `wcalert.timer`/`wcalert.service`
and retain the durable outbox; installation evidence is job
`20261212-015108-install-production-alerts` on the Go server.
