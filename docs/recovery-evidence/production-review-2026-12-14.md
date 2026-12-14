# Go recovery review, 14 December 2026 UTC

Production host 107.170.47.7, PG16 port 5433. The review began on December 13 in Chicago. All times below are UTC. Reviewed the [shared checklist](../go-native/RECOVERY-CHECKLIST.md), [coordination](../go-native/COORDINATION.md), the rolling release, binding checkpoints, storage evidence, current worker and deployment records. Running worker SHA-256 5caa12caf9656135aadd63c344a8cb575628896e137a8df65c2ac97d88e4b5fa matches a3a777ad. Read-only probes used short timeouts and existing counters. The only scheduler write disabled the finished item-wear backfill.

## Decision

**Seven editions have finished their required identity walks. Zero can publish today.** The smallest review queue is Hardcore at 738. There is no requirement to wait for Forever to resolve unrelated identities. Migration 2056 allows edition-specific admission and certification. Production wc.run_seen skips an independently published edition and records catch-up for fallback. The realm and home readers support edition routing, but the worker still calls both legacy functions for each edition. Those functions have no equivalent skip. Keep their schedules and fallback data until the corresponding scope has verified expiry, parity and a safe retirement path.

## Identity ledger

Repeatable-read snapshot at 02:01:08. The December 12 inventory had 10,114,923 records, 1,567,394 already bound, 8,547,529 missing and 7,983,311 in the frozen 60-day target. The walker has examined **2,019,210** (25.29% of target), bound **1,443,946** (71.51% of examined), classified **575,166** unresolved and **98** ambiguous. These are record decisions, not unique people. The 564,218 older missing rows are outside this walk. No inventory was rerun.

| Edition and source | Examined | Bound | Unresolved | Ambiguous | Planned unvisited |
| --- | ---: | ---: | ---: | ---: | ---: |
| Classic inspect | 9,510 | 959 | 8,551 | 0 | 0 |
| Classic Beta inspect | 4,400 | 49 | 4,351 | 0 | 0 |
| Classic Progression inspect | 23,996 | 13,902 | 10,094 | 0 | 0 |
| Hardcore inspect | 967 | 520 | 447 | 0 | 0 |
| MoP Classic inspect | 3,423 | 325 | 3,098 | 0 | 0 |
| Retail Armory | 652,125 | 622,618 | 29,409 | 98 | 0 |
| Retail inspect | 3,400 | 667 | 2,733 | 0 | 0 |
| SoD Armory | 11,921 | 11,896 | 25 | 0 | 0 |
| SoD inspect | 696 | 337 | 359 | 0 | 0 |
| Forever inspect | 22,175 | 416 | 21,759 | 0 | 0 |
| Forever /who | 396,101 | 270,799 | 125,302 | 0 | 0 |
| Forever ClassicPlus | 442,928 | 82,954 | 359,974 | 0 | 1,043,338 |
| Forever verified | 447,568 | 438,504 | 9,064 | 0 | 3,739,785 |
| Forever Armory | 0 | 0 | 0 | 0 | 1,174,720 |
| Forever Taiwan | 0 | 0 | 0 | 0 | 3,558 held |

Other Armory slices had zero frozen target. Retail closed 2,700 below its frozen inventory. A finished key range can contain already corrected, reviewed or deleted records. Do not reopen it to make totals equal. **5,957,843** enabled targets remain, down 1,376,072 from the recorded 7,333,915. With Taiwan the estimate is **5,961,401**. Verified and ClassicPlus advanced on successive probes. Forever Armory is deliberately sequenced behind verified. Taiwan has no admitted walk. No collection cursors were active.

Across history and changes the live review table held **685,140** nonpending keys, including 543,205 without dated matches, 110,366 missing evidence (including four Taiwan), 31,471 missing region and 98 ambiguous. These overlap historical decisions. Do not add them together. Incremental counters were 833,127 attempts, 465,918 new bindings, 367,208 unresolved and one ambiguous. At the snapshot 2,049 Retail changes were pending, oldest 01:59:17.475. The queue had cleared at 01:43:28. An earlier burst reached 2,017 at 01:47:36, oldest 01:47:25.799, then fell to 472 by 01:47:57. A bounded audit matched 128/128 recorded bindings to current survivor roots.

### Wall-clock throughput

wcbind journal page results through approximately 01:42, including time spent yielding. Change work is counted separately.

| Lookback | History examined | Bound | Examined/h | Bound/h | Incremental attempts | Enabled walk at fixed aggregate rate |
| --- | ---: | ---: | ---: | ---: | ---: | ---: |
| 1 h | 130,029 | 74,935 | 130,029 | 74,935 | 48,803 | 45.8 h |
| 6 h | 1,263,343 | 759,709 | 210,557 | 126,618 | 247,195 | 28.3 h |
| 24 h | 1,924,960 | 1,359,279 | 80,207 | 56,637 | 778,610 | 74.3 h |

The mix changes. A source-specific cross-check at 01:47:57 found 51,488 verified decisions in one hour and 424,544 in six hours. At those rates verified alone needs about **53–73 hours** before the Armory walk can start. ClassicPlus at 52,856/h or 419,680 per six hours implies about **15–20 hours**. Freed slots could shorten the verified leg. No measured Forever historical Armory rate exists yet. There is no defensible deadline for clearing missing evidence, Taiwan, or publication. Do not use the fastest aggregate estimate as a closing date.

History uses a frozen high key, strict keyset advance, an unbound check, exclusion of existing reviews, source recheck and atomic checkpoint. The timer prioritizes pending changes, takes the existing bootstrap slot and yields to foreground pressure. The journal recorded 60 deferrals in an hour, including feed lag and the 512-key guard. Completed slices are excluded. When enabled walks finish, the 10-second timer remains for changes, with no recurring historical scan. No cursor reset or evidence-free retry was performed.

### Incoming rows

All 28 source binding and arrival triggers enabled. Of 5,170 observed inserts, 3,018 (58.4%) had an identity at insertion. Armory bound/inserted were Classic 1/61, Progression 1/502, Hardcore 0/291, MoP 1,110/1,141, Retail 1,095/1,138, SoD 0/916 and Forever 811/1,121. Other sources and Beta had no observed inserts. **New records are not consistently bound at insert.** The counters do not link later repairs to this cohort. An empty pending queue can coexist with unresolved reviews.

## Rolling gates by edition

Walk completion uses closed ranges. Coverage lists outstanding nonpending review keys across both lanes. These counts do not measure the percentage of players covered.

| Edition | Walk | Capture | Bootstrap | Coverage blocked by | Expiry | Rolling parity | Publish |
| --- | --- | --- | --- | ---: | --- | --- | --- |
| Hardcore | Complete | Off | 0% | 738 | Off | Untested | Hold |
| SoD | Complete | Off | 0% | 806 | Off | Untested | Hold |
| MoP Classic | Complete | Off | 0% | 3,129 | Off | Untested | Hold |
| Classic Beta | Complete | Off | 0% | 4,351 | Off | Untested | Hold |
| Classic | Complete | Off | 0% | 8,611 | Off | Untested | Hold |
| Classic Progression | Complete | Off | 0% | 10,594 | Off | Untested | Hold |
| Retail | Complete | Off | 0% | 34,023 plus pending | Off | Untested | Hold |
| Forever | 18.00% | Off | 0% | 622,888 and open walks | Off | Untested | Hold |

The rolling consumer is disabled, 0/57 direct, 0/39 indirect and 0/8 facet triggers enabled. No scope, member, edition bootstrap, release or facet certificates. Global cursor 0 with no high water. Zero recorded gaps while capture is off cannot prove completeness. Previous production comparisons of 8 home, 3,493 seen and 78,027 realm rows validated fallback only.

First eligible edition must resolve its reviews with real evidence and complete required sources. Under existing admission check capacity, active cursors and queues, enable transactional capture and expiry, bound bootstrap to the frozen high water, drain concurrent changes and independently verify current-realm, distinct-window, expiry, fallback and rollback behavior before certifying. Realm and home also require facet certification and drained due work. No unsupported exclusion of quarantined records.

## Production job evidence

24 hours ending about 01:44:37. Runtime is successful-run mean and all-attempt elapsed total. WAL and temp are decimal GB measured **during** job intervals by wc.job_run. The scheduler measures cluster WAL position and database temp counters, including concurrent work. These numbers overlap and cannot be summed or claimed as exclusive savings.

| Job | Interval | Successful / attempts | Mean / total seconds | WAL GB | Temp GB |
| --- | --- | ---: | ---: | ---: | ---: |
| census_seen_windows | 15 min | 96/99 | 145.73 / 13,990 | 20.916 | 102.904 |
| census_realm_windows | 15 min | 96/108 | 25.61 / 2,459 | 3.519 | 2.486 |
| home_activity_windows | 15 min | 96/96 | 14.26 / 1,369 | 2.325 | 4.122 |
| serve_page_fresh incremental | 1 min | 1,440/1,440 | 0.391 / 563 | 1.353 | 2.343 |
| serve_pack_fold | 1 min | 1,438/1,442 | 0.414 / 597 | 2.173 | 0.654 |
| serve_roster_fold | 1 min | 1,416/1,457 | 2.034 / 2,952 | 19.295 | 3.118 |

- Seen remains the exact distinct-window fallback. It can skip a published edition through wc.run_seen. Keep the scheduler for other editions and certificate lapse.
- Realm maintains current realm, race and class windows. Verify current-realm moves, retractions, week/day expiry and facet routing. The scheduler still directly calls wc.census_realm_windows.
- Home maintains tracked, recent, prior and daily activity and prunes activity_day. Verify exact-hour boundaries, quiet expiry, daily bins and retained pruning before stopping wc.home_activity_windows.
- Fresh runs bounded change folds. No retained top-level calls to the old zone/realm refresh functions. Pack published December 13 at 00:31:12. Its old scheduler is disabled with no 24-hour runs.
- Guild published December 13 at 03:19:52. Old scheduler disabled, last success 03:18:59. The old wc.serve_roster_step function remains for rollback, its cursor is idle with December 12 timestamp and there is no retained top-level call in pg_stat_statements. The active replacement drained both queues to zero during inspection and handled another burst. Six statement timeouts in 24 hours, last December 13 at 15:55:56. Do not redeploy or reset the marker.

### Item-wear retirement

At 01:47:10 job 20261214-014714-retire-wear-backfill disabled only wc.job.serve_item_wear_backfill under the shared data-refresh lock. All seven profile editions had done markers, the exact recursive discovery query returned no outstanding edition and 1,378 successful calls in 24 hours processed zero rows. Last positive run December 12 at 22:55:37. Classic Beta had no qualifying profile source.

Compared counts from wc.serve_item_applied by edition and item against both players and inspected in wc.serve_item_wear with full joins in independent short snapshots. All 91,442 item groups across 3,028,495 applied records matched. One large Retail range hit the read-only 2.3 s limit and passed in smaller ranges. This proves count parity against the applied ledger only. No raw gear replay. Preserved wc.serve_item_backfill and the live serve_armory_sample consumer. After retirement, applied inserts rose by 60 and wear updates by 118 between 01:47:21 and 01:47:57. For a newly eligible edition check the same discovery query under the shared budget. Rollback is to re-enable only this job with all cursors intact.

### Direct CPU observations

Matched active SQL to consecutive PostgreSQL backend PID samples and summed user and kernel ticks from /proc. These are lower bounds that miss statement edges and any parallel helpers. No per-job 24-hour CPU history is retained. No job was forced.

| Normal run | Observed backend CPU | Wall time |
| --- | ---: | ---: |
| Seen | 43.93 CPU s in a 68.32 s sample | 198.06 s full run |
| Realm | 17.71 CPU s | 46.82 s |
| Home | 5.34 CPU s | 10.45 s |

### Resource and reliability measurements

- Two vCPUs. A 60.16 s sample during the seen job showed 96.34% busy and 3.34% I/O wait. Device counters showed root 46.3 MiB/s read and 19.7 MiB/s written, attached volume 7.8 and 5.1 MiB/s. PG16 generated 76.74 MB WAL, marketlens temp delta zero during that minute. Swap moved 658 pages in and 6,881 out (2.57 and 26.88 MiB). This was an active burst. At 01:49:12 load was 1.64 / 2.16 / 1.96, 1,511 MiB available of 3,915, 450 MiB swap occupied, root 18,973 MiB available of 78,284, attached volume 26,716 of 50,617. Retain 12/6 GiB root and 5 GiB volume guards.
- 287 health samples over 23 h 55 min through 01:48:05 showed 147.65 GB WAL and 131.97 GB temp growth. Feed high water 111,429 in the audit window, oldest observed 368.32 s and sampled age p99 119.56 s counting empty as zero. These samples cannot establish per-entry latency compliance. The 60 s target is unproven.
- One-time history SQL with the rawkeys and binding_slice signature accounted for 40,262 calls, 10,802 execution seconds, 21.32 GB statement WAL and zero temp writes in retained pg_stat_statements through 01:44 (reset December 11 at 23:32, entries can be evicted). This excludes downstream work. Incremental identity changes, feed folds, publication, ingest and HTTP continue after history. The three window schedules continue until retirement. The intervals overlap and the history total cannot be subtracted from a 24-hour total.
- No blocked sessions on spot checks. In the prior 24 h through 01:44, PG16 marketlens logs contained seven deadlocks, 32 lock timeouts and 128 statement timeouts. Last deadlock December 13 at 21:12:14 involved concurrent character_armory_items inserts and trigger deletion. Last lock timeout December 14 at 00:13:28. Last statement timeout December 13 at 18:24:24 before this review's bounded parity probe. Excludes a test-database deadlock.
- Companion 472 imports and 472 sent acknowledgments in the sampled 24 h, zero unsent. Pull job 1,329 successful and nine failed (eight unsupported classic_beta, one disk guard). Guarded skip of the unsupported receipt is live. 24/24 pulls succeeded after 01:20 through the 01:44 probe. Later cohort of 471 acknowledgments created within 24 h had 471 sent, median 60.8 s and p99 224.7 s from creation to send. This measures receipt acknowledgment, not end-to-end upload latency.
- Go HTTP journal through approximately 01:42, origin requests including non-2xx. 1 h n=840 p95/p99 272.5/1,250.4 ms, four 5xx. 6 h n=7,738 224.0/1,230.8 ms, 21 5xx. 24 h n=37,247 216.7/1,439.2 ms, 99 5xx (94 HTTP 503, five 500). All four recent errors predated the 01:23 web fix. First 459 subsequent logged requests had zero 5xx.

At 01:57:04 a second 60.13 s sample ended at 84.74% busy and 7.86% I/O wait. Root reads/writes 65.3/3.57 MiB/s, attached volume 2.36/0.80 MiB/s. WAL 41.12 MB and temp 198.56 MB. Swap 1,003 pages in and 1,230 out. At 02:01:07 load 2.82/3.16/2.53, RAM available 1,989 MiB, swap occupied 674 MiB, root free 17,990 MiB, volume free 26,686 MiB. Public Forever returned 200 in 91 ms. No blocked sessions, unsent acknowledgments or item-wear backfill starts after retirement at the last check. The identity worker was processing changed records first. No evidence of rewalking completed history. Updates to still-unbound records can reopen reviews, so attempts are not unique keys.

## Completion plan

Percentages measure records examined, eligible editions certified or specified jobs retired. They do not estimate engineering effort.

| Workstream | Percentage complete | Current blocker | Next action | Estimated completion | Legacy retirement status |
| --- | ---: | --- | --- | --- | --- |
| Frozen history | 25.29% examined | Verified before Forever Armory, Taiwan hold | Continue bounded v8 work | 53–73 h for verified at recent source rates, Armory follows | Finite history, ongoing change processing |
| Identity walks | 87.5% of editions | Forever | Preserve closed ranges | After remaining dependencies | No repeat walks |
| Rolling | 0% certified | Reviews in all eight, capture off | Review Hardcore evidence first, check admission per edition | No defensible date | Three windows active |
| Original five computations | 40% retired | No published edition | Skip seen when certified, verify facet fallback before retiring realm and home | After parity | Fresh and pack full work retired |
| Guild and item-wear legacy work | 100% retired | Observation open | Check ongoing feed and fold | Retired | Cursors retained |
| A11/A12 | 0% | Final cutover pending | Start both observations after validation | Cutover +24 h and +72 h | Closure pending |

### Acceptance

This is a pre-cutover observation. No A11 or A12 credit. The 24 h and 72 h clocks start together only after final validated systemic cutover. Existing A1–A10 requirements still apply. No new architecture, additional historical walk, change to Redis, guard reduction, forced window execution or broad cache purge.
