# Verified population pilots, December 14 UTC (December 13 Central)

## Completion and coverage

Close a historical lane once its frozen eligible keys have a recorded decision, with nonrecoverable inputs explicitly held and new evidence handled by the incremental queue. Retain source records and decisions. A review with insufficient evidence stays unresolved until a resolver input changes. No expiry of evidence, speculative merges, repeat full walks or zero-review target. A held lane still needs an explicit disposition before closure.

Certify a statistic for the population it actually measures. Seen counts distinct canonical characters with linked dated activity by UTC day. It does not estimate all players. A source record may overlap a counted character. Do not add review rows to the result. Show incomplete coverage on the same page. The realm statistic instead measures the existing game-specific membership grouped by realm, region, race and class. Home uses tracked identities, exact trailing and prior 168 hours, daily bins and last observation. Test each against its own inputs. Never extrapolate a verified edition certificate to global, region, collection or transferred-realm identity statistics.

Require frozen traversal or explicit evidence holds, capture before private bootstrap, an empty relevant change queue, no blocking gaps, no due contributions, independent reference parity, deployed readers, disclosure, rollback and public verification. Keep legacy for every unproved scope. Keep ingestion, concurrency, temp and disk budgets. Close recovery only after final scope cutovers, redundant computations actually stop, and the existing 24/72 h observations meet the checklist. No credit here for future observation windows.

## Evidence about reviews

Job 20261214-030812-review-impact, cutoff 03:08 UTC. One bounded, read-only pass with a per-source high key, excluding new or pending changes. The database continued moving. This is a measured cohort, not a transactionally frozen copy of the previous 685,140. Individual review keys and reasons remain in PostgreSQL. The audit emits aggregates only.

| Edition | Reviewed | Raw-key candidates | 7 days | 30 days | 60 days |
| --- | ---: | ---: | ---: | ---: | ---: |
| Hardcore | 738 | 184 | 21 | 23 | 466 |
| Season of Discovery | 807 | 107 | 2 | 8 | 343 |
| Classic | 8,611 | 6,790 | 16 | 172 | 7,805 |
| Classic Beta | 4,351 | 431 | 0 | 0 | 4,351 |
| Classic Progression | 10,594 | 4,858 | 116 | 234 | 10,354 |
| MoP Classic | 3,129 | 2,100 | 3 | 45 | 2,778 |
| Retail | 35,161 | 623 | 7,442 | 24,351 | 33,865 |
| Forever | 621,227 | 4,828 | 37,261 | 196,769 | 621,227 |
| Total | 684,618 | 19,921 | 44,861 | 221,602 | 681,189 |

All had a source row and an activity date. The windows count rows with potentially relevant activity including profile login snapshots. Outside a window the measured activity cannot increase it. Inside a window the additional unique contribution is unknown. None had an identity on the reviewed row. 593,030 lacked a dated match, 31,471 lacked region, 60,019 lacked evidence and 98 were ambiguous. The 19,921 raw candidates were inspections without sufficient corroboration. The audit found no new authoritative resolution. It cannot establish that all sources are disjoint, certify the absence of another representation or prove that future evidence is impossible. ClassicPlus, WHO and Taiwan use their existing recorded resolver decisions for ownership. The pass measures dates there, without a second candidate search. Keep the 3,558 Taiwan hold separate from the reviews. Migration 2062 suppresses same-evidence updates and peer notifications.

Hardcore had 291 Armory reviews and 447 inspections. SoD had 448 and 359. The full unlinked counts also include older records outside those review sets. Hardcore had 291 profiles and 657 inspections, SoD 2,492 and 454. No extra recent activity found among those older rows. Even if every recent review were unique and new, the measured seven-day additions from those rows would be at most 21 and 2 respectively.

Post-processing checks found 31,486 of 31,777 Hardcore profiles and 12,756 of 15,248 SoD profiles with valid same-edition canonical owners. The incremental Armory lane recorded 291 Hardcore attempts, zero bindings and 291 unresolved. SoD recorded 1,784 attempts, 860 bindings and 924 unresolved. Attempts can repeat across evidence changes. Neither edition had pending work. These counts do not establish universal binding of new arrivals. No synthetic live source rows were inserted.

## Pilot results

Frozen high water 8,856,102. Initial capture limited to Hardcore and SoD. All 104 triggers enabled with the consumer, expiry and shadow worker. The worker seeks by edition in pages of 128, yields to the shared resource budget and disables bootstrap on completion. No global traversal. Hardcore ran 03:02:46–03:18:39, SoD 03:21:04–03:24:49. Classic was added separately at 03:26 with the same cutoff. It remains private. A Forever datasets gap from 03:13:38 remains open. Migration 2063 filters unchanged dataset membership going forward without deleting existing evidence.

| Check | Hardcore | SoD |
| --- | ---: | ---: |
| Identity keys, no merges | 40,238 | 17,003 |
| Verified last 7 / prior 7 | 2,633 / 4,199 | 516 / 1,062 |
| Verified last 30 / prior 30 | 8,148 / 35,153 | 2,259 / 12,559 |
| Verified 60 / all / prior all | 37,670 / 40,238 / 38,101 | 13,414 / 17,003 / 16,375 |
| Cohort and day bins / differences | 474 / 0 | 607 / 0 |
| Earlier legacy all / 30 / 7 | 40,268 / 8,069 / 2,559 | 17,004 / 2,252 / 468 |
| Realm groups / differences | 211 / 0 | 128 / 0 |
| Home current / prior at facet release | 2,990 / 3,878 | 573 / 1,036 |
| Unlinked rows disclosed | 948 | 2,946 |

The old collection-pair counts and anchor are different measures. Independent Python sets derived from dated source evidence matched all rolling values. Facet checks used same-snapshot SQL including all 14 daily values. Public HTML on /hardcore/ and /sod/ matched the Go origin for the three displayed counts and disclosure on MISS then HIT around 03:26. An earlier cached HIT still had legacy values. Normal completed-snapshot publication and purge cleared it. No manual eviction, global purge, TTL or Redis change.

- Reference jobs 20261214-032011-hc-reference and 20261214-032433-sod-reference. Seen hashes 27e4e635c269c4555da473c235197616d2b5936cd233b373321a4cdf8cf0ea4a and 2df58bacea9949da2c498bcef81c1bac833e885c6692d529e8195f371ee152b1.
- Route jobs 20261214-032057-hc-verified-route2 and 20261214-032510-sod-verified-route used current totals, day, cutoff, disclosure count and reader assertions inside repeatable-read transactions. A savepoint introduced a pending feed key, confirmed ineligibility and rolled it back. The first Hardcore attempt rolled back on an assertion reading its own write in the same statement. Separate statements passed.
- Facet jobs 20261214-032402-hc-facets-release and 20261214-032519-sod-facets-release recorded the exact reference hashes in wc.rolling_facet_release. The first scheduled realm pass skipped SoD. Hardcore's skip flag later cleared while the two clocks shared a guard. Migration 2065 separates deadlines. Job 20261214-032808-hc-realm-deadline-proof confirmed both realm skips while both home routes were overdue. The expiry job processed six changes in 95 ms at 03:28:28, restoring both home routes. Keep pruning activity_day.
- Both seen skips returned zero, left catch-up markers and retained legacy timestamps through the 03:26:44 run. That run took 104.231 seconds with 87.77 MB WAL and 1.337 GB temporary writes during the interval. Prior runs took 184.608 and 115.359 seconds with 1.389 and 1.337 GB temporary writes. Not enough to attribute a sustained reduction. Other editions still dominate the workload. While seen ran, the worker deferred bootstrap and expiry. R2 continued and acknowledgements drained.

The 03:29:57 home run finished in 8.622 seconds. Both legacy timestamps stayed at 03:14. At 03:30:21 both pilots were eligible for all three reads. No blocked sessions, feed backlog or unsent R2 acknowledgements at that sample. Classic reached 3,712/117,673 (3.2%) in 235 seconds including deferrals. At that early rate about two hours of private bootstrap remained, excluding certification.

At 03:31:59 Classic reached 12,800 of 117,673 keys (10.9%). The average since admission now projects 45 minutes remaining. The jump after the heavy job released its slot shows why the estimate is sensitive to contention. PG18 census, store and web suites passed from an isolated copy of the staged tree.

## Remaining work and rollback

At 03:29 the verified Forever source had 3,639,073 remaining. Examined 82,240 in 1 h, 342,632 in 6 h and 548,280 in 24 h. The 1–6 h pace gives 44–64 h. ClassicPlus had 944,178 remaining with 80,128, 339,312 and 542,088 examined respectively, about 12–17 h. One-hour bindings were 80,559 and 22,886. The 24 h totals include inactive time. These estimates cover traversal only. Armory waits on verified evidence for 1,174,720 keys. No measured Armory rate. Keep v8 automatic, the old seed disabled and Taiwan on evidence hold. Available memory 1,861 MiB, root free 18,150 MiB, attached free 26,275 MiB. No guard changed.

- Certificates for epoch day 20801 lapse at 00:00 UTC on December 15 (6 pm Central December 14). Do not simply advance the day. Recheck independent reference, new activity, expiration, capture and facets before renewal. The scheduler catches up missed legacy work if eligibility lapses. The pilots prove scoped skips, not permanent retirement. First live UTC rollover, actual concurrent pilot arrivals and sustained cost remain unproved.
- For Classic wait for completion and drain. Run tools/rolling-seen-reference.py with the edition after checking capacity. The reference refuses merged roots and unsupported sources. Verify unlinked coverage and public reader behavior before a separate release. The small-pilot facet script is intentionally limited to Hardcore and SoD. Classic Progression, Classic Beta, MoP Classic, Retail and Forever remain on legacy. A new scoped admission requires an explicit single-edition append to capture_editions under maintenance admission, committed before tools/rolling-admit-edition.sql. Old snapshots or post-cutoff identities require review. Do not change the high water or reset a cursor.
- Production directory /var/lib/wowcensus-maintenance/architecture-recovery/rolling-pilot-20261214. Migrations 2059–2065 applied. 2060 used a concurrent build on vol_pgdata. Active worker 61f679645d1189e556189aaeef6e2422a619f199e0b14d70a3f3b9c290230a28, web b6855cda0726fa6d09b94e19b673da2d2ba301310d656ede2c5cd42ad80039df. The web was built on the deployed cache release, which includes separate workspace changes. Standby initially failed cold census JSON validation and was retried successfully before switching traffic. The worker uses the existing WC_ROLLING_SHADOW switch. No backup changes.
- Roll back a pilot with tools/rolling-route.sql under data-refresh admission and publish=false for that edition, which also removes facet eligibility. Verify catch-up, legacy timestamps and web snapshots before any binary rollback. Keep the current reader and catch-up worker until rollback is complete. Retained prior files are web.before2, worker.before61 and worker.before. Preserve release and review evidence, capture, queues and the index.
- Isolated PG16.16 binding, rolling and feed suites passed, including expiry, concurrent replay, pending work, scope extension, fallback and independent deadline tests. The feed contention test now waits for skipped leases to expire. No production lease changed.
