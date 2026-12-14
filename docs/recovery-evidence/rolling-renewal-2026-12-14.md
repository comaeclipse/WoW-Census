# Automatic rolling verification and staged release

Go production 107.170.47.7, December 14 UTC (December 13 evening Central). This continues [the two pilot releases](verified-pilots-2026-12-14.md). The owner requested removal of the public notices. Commit 2b2bd86e removed that copy. The internal coverage accounting and verified-owner policy remain in force.

## Live routes and post-import evidence

Classic finished all 117,673 keys at 04:03:23. Bounded raw-source comparison job 20261214-040802-classic-reference matched all seven counts and 825 bins. Jobs 20261214-040923-classic-verified-route and 20261214-040943-classic-facets-release activated verified seen and independently checked homepage and realm routes. All 2,865 realm groups matched. Home reported 16,833 and 21,477 for its trailing and prior 168-hour intervals at epoch 1797221378. The first facet admission yielded when a prerequisite was unavailable. A dry run and a second atomic comparison succeeded.

At 04:10 an Armory transaction created coarse gap tickets for unbound snapshot owners. Normal fallback worked. Previously the capture function joined snapshots to the current profile, then lost the natural key if its owner was null. Migration 2067 now queues the exact edition, character ID and region in the existing transactional feed. A bounded lookup after commit resolves a now-visible owner. If still unbound, the later profile binding emits the identity and the reader includes retained snapshot history. Old and new owners still receive invalidations. No new queue, schema for raw data, or forged ownership.

Job 20261214-041419-snapshot-references compared current raw activity including the new observations. The table below shows the post-import check. The three restore transactions at 04:14:49, 04:15:51 and 04:16:06 accepted only the exact writer IDs verified, the current totals, ready readers and drained changes. Each recorded the updated evidence digest. No unrelated tickets were cleared.

| Edition | 7 / prior 7 | 30 / prior 30 | 60 / lifetime / prior lifetime | Bins | Differences |
| --- | --- | --- | --- | ---: | ---: |
| Hardcore | 2,639 / 4,200 | 8,150 / 35,153 | 37,670 / 40,238 / 38,101 | 474 | 0 |
| SoD | 516 / 1,062 | 2,259 / 12,559 | 13,414 / 17,003 / 16,375 | 607 | 0 |
| Classic | 14,209 / 22,441 | 36,292 / 82,525 | 100,278 / 117,673 / 102,250 | 825 | 0 |

Hardcore changed from 2,633 to 2,639 verified characters in seven days. At 04:21:21 Cloudflare HITs and the Go origin agreed for Classic (117,673 / 36,292 / 14,209), Hardcore (40,238 / 8,150 / 2,639) and SoD (17,003 / 2,260 / 517), ordered lifetime, 30 and 7 days. At 04:22 another SoD observation advanced 30 days to 2,261 while the prior published snapshot still matched at the edge and origin. A pending profile review can temporarily make the corresponding edition ineligible during ingestion. The existing completed snapshot, publication queue and one-hour HTML policy remain.

## Daily operation

- The existing rolling_expire job runs the check after successful expiry. It processes one eligible edition per tick, using a two-second context, 100 ms lock timeout, 1.2 s statement timeout and a repeatable-read transaction. It does not refresh a withdrawn route, publish a private edition or reset bootstrap. A query failure yields to other editions. Errors never roll back expiry.
- Only previously verified standard editions can renew. The first check after UTC midnight proposes the current date privately. Existing readiness must pass with intact triggers, active capture, no relevant gaps, unfinished walks, pending reviews, cursors or feed changes and no due members. A recent expiry success is required. A failed gate rolls the date and its invalidation back. Home and realm have their own due gates. The initial independent evidence hash is retained on renewal.
- Every hour and at rollover, the worker compares edition counters to first-day cohorts and checks range bounds, prior lifetime and window relations. It also probes 32 source keys by indexed cursor per edition, comparing raw dates to decoded contribution flags, earliest date and the 60-day bitmap. It excludes merged lineages from the simple reference. No evidence means no renewal. A mismatch withdraws publication, clears parity and records catch-up. Inspect wc.rolling_validation for date, previous certificate day, cumulative probes, attempts, cursor and latest status. The hourly sampling budget is 768 keys per active edition per day. Independent full comparisons are reserved for first publication and actual gaps or recovery, not daily runs.
- All three live editions passed their first raw probes by 04:16:55. A PG16 test advanced across a UTC boundary, confirmed due and pending work prevented renewal, then verified renewal after drainage and withdrawal on a deliberately wrong counter. Isolated PG16 binding, rolling and feed suites and the PG18 census suite passed. An isolated migrated database also exercised the first-release transaction with an outstanding snapshot ticket.
- Job 20261214-042235-verify-utc-boundary is a one-time read-only witness for December 15 00:00 UTC (December 14 18:00 Central). It records pre-boundary certificates and due work, then checks renewal, drain, facets, origin and public HITs for up to 90 attempts. It holds no maintenance lock during the wait and cannot publish. The worker renews independently. The live boundary has not elapsed.

## Remaining editions

The finite existing maintenance job 20261214-041855-standard-editions-rollout runs tools/rolling-standard-rollout.py as postgres. It waits for Classic Progression (admitted at 04:08:38), then tries Classic Beta, MoP Classic and Retail in that order. It acquires the shared data-refresh lock only for short guarded admission and publication operations. It preserves the common high water, skips existing releases and never recreates a completed cursor. Busy gates defer. New post-cutoff identities before admission, mismatched evidence, unsupported merges, unrelated gaps, timeouts or changed snapshots can leave a scope private. An independent release failure is logged and does not grant permission to publish another scope. The initial reference can retire only matching snapshot tickets, including the Classic Progression ticket from writer 1933818 after parity. Home and realm require a separate same-snapshot comparison with bounded temp and time. This finite job exits after its list. It is not needed for daily renewal.

At 04:23:17 Classic Progression had 44,801 of 157,813 keys, about 28.4%. The observed rate since admission projects roughly 37 minutes more before reference checks. The guard yields to normal ingestion and the competing Forever worker. No reliable publication time for the larger editions yet.

Forever v8 continues unchanged. At 04:23 verified had 3,410,305 left and ClassicPlus 727,378. At 04:19 the preceding one and six hours recorded 248,608 / 514,888 verified and 236,128 / 501,200 ClassicPlus attempts. Implied traversal ranges are 14–40 and 3–9 hours. The 1,174,720 dependent Armory keys and 3,558 held Taiwan records remain separate. The Forever datasets gap from 03:13 and 257 post-cutoff identities require proof before activation. No standard-source certification was extended to Forever.

## Costs and acceptance

Successful runs only. Per-run means from wc.job_run. The adjacent three runs before publication (02:40–03:20) and three after (03:21–04:09) exclude the temporary fallback at 04:10. The longer baseline covers 96 runs per job before 03:20.

| Computation | Prior day seconds | Adjacent before / after seconds | Adjacent temp MB before / after | Adjacent WAL MB before / after |
| --- | ---: | ---: | ---: | ---: |
| Seen | 138.69 | 148.22 / 113.43 | 1,354.51 / 1,337.56 | 193.95 / 79.93 |
| Realm | 24.55 | 28.90 / 24.66 | 15.94 / 15.94 | 12.66 / 13.20 |
| Home | 14.08 | 9.78 / 9.01 | 35.91 / 35.79 | 5.33 / 7.92 |

Interval WAL and temp include concurrent work. Seen temp exceeded the 24-hour baseline of 1,078.54 MB. No sustained savings claim. After 04:14 the first 93 successful expiry ticks used 2.85 seconds in total and recorded zero interval temp. Worker journal entries beginning with window job= report eligibility at statement start, elapsed microseconds and changed rows for each edition, including catch-up. No legacy jobs were forced for a benchmark.

At 04:22 the preceding 24 h had 287 health samples, 128.18 GB WAL and 139.18 GB temp growth. Sampled oldest-feed age p99 was 119.3 seconds, not a per-submission latency measurement. Available 72 h history covered only about 62 hours and included older recovery incidents. Eight unsupported classic_beta pull failures and one disk guard refusal preceded the earlier ingest fix. All 183 pulls since 01:20 succeeded through 04:23, zero unsent acknowledgements or blocked sessions at that sample. These are pre-cutover measurements. A11 and A12 begin together after final validated systemic rollout. Never count these samples as post-cutover acceptance.

## First per-edition timings

The 04:25 realm and 04:26 seen calls measured eligibility and elapsed time in the worker. All three eligible editions returned zero changed rows on both passes. Times are wall seconds per call. They include dispatch overhead. Legacy calls in other editions are different workloads, not counterfactual costs for the three live editions.

| Edition | Realm seconds | Seen seconds | Home seconds |
| --- | ---: | ---: | ---: |
| Hardcore | 0.0165 | 0.0155 | 0.0130 |
| Season of Discovery | 0.0096 | 0.0059 | 0.0080 |
| Classic | 0.0186 | 0.0100 | 0.0171 |
| Classic Progression | 0.410 | 5.160 | 0.0581 |
| Classic Beta | 0.960 | 5.830 | 0.0074 |
| MoP Classic | 0.798 | 5.295 | 0.1189 |
| Retail | 5.418 | 21.127 | 1.8205 |
| Forever | 13.519 | 67.469 | 8.1313 |

The seen job used 104.944 seconds, with 45.62 MB WAL and 1,373.84 MB temp growth during the interval. The three rolling seen calls together took about 31 ms. While the worker was in the legacy calls, home deadlines accumulated and the overdue scopes fell back. The next expiry ran at 04:28:29, processing 31 changes in 280 ms. At 04:28:55 all three had zero due seen contributions, clear rolling feeds and eligible realm and home reads. All three origin and Cloudflare HIT counts matched the current database, including SoD 2,261 over 30 days. No intervention was needed.

At 04:30 the scheduled home job also skipped all three statistical recounts and kept maintenance active.

## Deployment and rollback

Migrations 2066 and 2067, worker activation and edition timing are logged by jobs 20261214-041341-rolling-validation-2066, 20261214-041343-worker-auto-renew, 20261214-041416-snapshot-delivery-2067 and 20261214-042214-edition-window-timing. Active worker df14779e76ba2b3e6e716b031db9f9ec3807d6734c9f2bed1aa453a82eca6729. Prior snapshot-aware build 88017f167ba2edac117a0609dba377830b77eb3e9ae37951d69b6671eb7589d6, retained as worker.beforelogs under /var/lib/wowcensus-maintenance/architecture-recovery/rolling-pilot-20261214. Never downgrade to a worker without rolling_snapshot support while that trigger or queued kind exists. To withdraw a route use tools/rolling-route.sql with publish=false under admission. Automatic renewal respects withdrawal. Keep the three legacy schedules for other editions and safety fallback. Preserve pruning, catch-up, all history, review keys, evidence and backups.
