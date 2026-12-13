# Rolling release runbook and production checkpoint

13 December 2026 UTC. Code 6323c739 and b620b075 on go-native. Production
binding v6 remains 8ded1b6b. No reconciliation, web or worker restart by
this release. Do not replace the live pack worker with this checkout.
Integrate the active Antigravity and Grok releases first, including 3013.

## Installed and verified

All four missing source indexes were built concurrently on vol_pgdata under
the wc-budget heavy and singleton bootstrap advisory locks with pressure,
disk and queue checks. Serial maintenance, 64 MiB work memory, 768 MiB temp
limit and volume temp tablespace. A lock timeout left the /who index invalid.
Concurrent reindex succeeded. The definition, table, key order, validity and
readiness checks in [preflight](../../tools/rolling-preflight.sql) passed for
all five including the existing Forever index. No duplicate index built.

| New index | Bytes |
|---|---:|
| rolling_location_identity_day | 603373568 |
| rolling_verified_identity | 29040640 |
| rolling_who_identity | 2768896 |
| rolling_seller_identity | 8192 |

| UTC | Migration | SHA-256 |
|---|---|---|
| 00:22:04 | 2039 | 790ff77cc09e6833a4cd9cca2d564c4e6a028ccbb809b6602c02942de4b6cbc6 |
| 00:22:04 | 2040 | b5ddce70cdcb8e7b95db50b9a04cd034d0a47ffacb22b69ef9879111ffb4fa3b |
| 00:28:22 | 2048 | 7d1e3fcebf984e430b02bc93af939532e448258664afdd06679e6d4060691f7f |
| 00:28:22 | 2052 | dc1fed9a9dc9b7bb7a1b65a32ebe17c79632649996f0cfb58de14d7361f96ada |

2048 and 2052 installed atomically. Production staged with all 57 direct and
39 indirect/truncate triggers disabled in the same transaction. Consumer,
bootstrap and expiry off. Zero release rows. The wc_web fallback matched
3,491 rows across eight editions in both directions with EXCEPT ALL. This
checks the fallback only. The new Go reader and worker are not live.

## Admission and bootstrap

1. Recheck the shared coordination log, active budget leases, pack/guild work,
   collection cursors, foreground lag, ingestion and current disk usage.
   Do not overlap heavy bootstraps. Keep 12 GiB root start, 6 GiB hard, 5 GiB
   volume, both probes, two heavy slots and 4 GiB concurrent temporary budget.
   The installed relations do not establish production peak capacity. Include
   queue, index and WAL growth and both filesystems in a canary. The 200k
   synthetic fixture used 25,714,688 bytes for members and indexes only.
2. Run preflight and verify the ledger, actual definitions and absence of
   another source rollout. Recheck inventory deltas, retained snapshots,
   binding exceptions and changed metadata. Stage a combined worker and web
   build with identical serving contracts and a tested previous binary.
   Keep wcbind and incremental capture running. Never reset binding_slice.
3. Under shared admission with the consumer binary ready, run
   [rolling-activate.sql](../../tools/rolling-activate.sql) using psql -X
   against marketlens port 5433 on the Go host. This is first activation only.
   The script takes short DDL locks and enables the triggers and consumer in
   one transaction. Failed admission rolls back. Drain pre-activation writers
   before freezing the high water. Start the combined worker with
   WC_ROLLING_SHADOW=1. Verify consumer commits and change versions before
   enabling rolling_expire then rolling_bootstrap in wc.job. Do not enable
   the global published flag. No manual parallel walkers.
4. Verify bounded 128-key pages, high water, after_identity, retries and
   deadline catch-up. Watch pg_stat_statements, physical reads, temp usage,
   WAL, root and volume, foreground latency, feed_pending age and lock waits.
   Pause bootstrap on regressions. Keep consuming changes. The high water
   is immutable after admission. Completion disables the bootstrap job.
5. A metadata correction, missing join or truncation creates a transaction
   ticket in wc.rolling_gap. Resolve affected keys under the same budget,
   retain concurrent tickets, and clear only the verified writer IDs.
   A global ticket blocks every edition. Revalidate the affected scopes.
   Never delete the whole queue or infer historical ownership from a name.

## Per-edition release

Migration 2056 and the matching worker add optional independent range
processing. Apply together before enabling the job. Under the same admission
lock, once capture is verified and expiry healthy, run
`tools/rolling-admit-edition.sql` with a reviewed edition. It refuses open
bindings, gaps, collection work, feed backlog and a started global walk.
It authorizes a private bootstrap only. The worker seeks the next occupied
primary key, probes at most 4,096 consecutive IDs, applies at most 128
matching members and commits that edition's cursor with its changes.
An empty page can advance the cursor. Completion disables the job and
leaves publication off. Use the same frozen through_identity in certificates
for every scoped range. A lower cutoff cannot authorize a scoped route.
Never reset the singleton or scope rows. A later expressly enabled global
walk skips completed editions at the same high water. Disabling the job
leaves capture and expiry active. Do not roll back to a global-only worker
with scoped work admitted and the job enabled.

Only the UTC census seen summary and cohorts have a route. Legacy census
counts collection-identity pairs at its last observed day. The replacement
counts canonical identities on UTC calendar days. Independently reconstruct
distinct activity and investigate differences. Do not certify merely because
legacy counts happen to agree. Validate the reader's semantics with Grok.

* Require all target bindings and older evidence, no open scope cursors,
  no unknown current realms or unaccounted observations, full source change
  coverage, drained edition changes, current expiry and reference parity
  across edition, region, current realm and collection. Include day bins,
  first cohorts, prior windows, quiet days, transfers, merges and deletions.
* Record reviewed evidence and its real SHA-256. Insert one wc.rolling_release
  row with published=false, edition, UTC epoch day, through_identity and
  evidence_sha256. Set coverage_ok, parity_ok and reader_ok only after their
  respective proofs. Prefer the global frozen through_identity. For earlier
  scoped release require independent proof of the highest included edition
  ID at freeze and complete concurrent capture. Never choose a lower bound
  merely to pass the gate. Empty or missing routes serve legacy.
* Deploy reader before permitting any skip. Run
  `psql -X -p 5433 -d marketlens -v edition=retail -v publish=true -f tools/rolling-route.sql`
  substituting the reviewed edition. Verify wc.rolling_ready, wc.read_seen,
  the website and cache invalidations. Compare the same snapshot against
  independent results. Certificates lapse at UTC midnight. Revalidate before
  renewal. Watch wc.rolling_catchup. The worker skips only eligible edition
  recounts and rebuilds missed legacy data when eligibility lapses.
* Homepage requires exact trailing 168-hour intervals, listed population,
  observation metadata and activity-day pruning. Realm pages require
  game/race/class and day/week facets. Keep both computations and the
  legacy seen scheduler until the entire required output of each is proven.

## Rollback

Run the same route command with `-v publish=false` for the affected edition.
The reader returns to the last committed legacy result immediately. That
result may lag if recounts were skipped. Verify the scheduled catch-up
rebuilds it and clears the edition debt, then verify caches and website.
For a planned rollback warm the legacy result under the heavy budget first.
Keep other editions online. Disable rolling_bootstrap in wc.job if necessary.
Keep change capture and the consumer running to preserve replay. If the
consumer must stop, monitor queue growth and withdraw every certificate
before stopping capture. Any missed writes require gap reconciliation and
fresh certification before reuse. Do not drop source indexes, audit rows,
queues, migrations or rolling state. The staged, unpublished deployment
requires no destructive rollback. Restore prior binaries only after checking
compatibility with the current concurrent releases.

## Observations at 00:31:08 UTC

v6 examined 20,988 and bound 20,857 over 1,763 s including scheduler waits
and 93 queue deferrals. Retail Armory has 627,760 planned keys remaining,
about 14.6 h at 11.90 examined/s. Across slices 40,778 examined, 39,125 bound,
1,648 unresolved, five ambiguous and 7,942,533 planned unvisited. Zero pending
tickets. Four earlier Taiwan examples separate. Ten Forever cursors remain.
The canceled legacy seen job recovered at 00:26:54. All three jobs enabled.
264/264 new Armory inserts bound, Retail 83, Forever 86 and MoP Classic 95.
Other sources had no observed inserts. All five ambiguous Retail profiles hit
the 33-candidate cap with no strong owner. Of 146 Retail no-dated-match rows
sampled, 105 had compatible traits and realm, 14 same-day overlaps and five
exact timestamps before ownership checks. No forced matches.

During index work 50/50 loopback homepage HTTP 200, p95 33.9 ms. Minimum
observed free 14.88 GB root and 42.45 GB volume. Database temp increased
1,027,023,932 bytes including concurrent work. Separate 63.85 s sample 30/30
HTTP 200, median 12.7 ms, p95 21.2 ms. Foreground queue 0–640, oldest 2.89 s.
Four feed plumbing queries across consumers used 485 ms, 1,198,481 WAL bytes,
89 shared reads, zero temp writes. Excludes consumer handlers. Binding SQL
6,611,699 WAL bytes, 4,235 shared reads, zero temp writes. Database temp grew
34,152,448 bytes. Later 37.2 s backend sample 1.57 CPU seconds, 39,936,000
physical read bytes, peak private 8,844 KiB and zero lock waits in 22 samples.
Binding SQL 8,101,130 WAL bytes and zero temp writes. Sampling misses short
processes. At checkpoint 15.08 GB free root, 42.45 GB free volume.
