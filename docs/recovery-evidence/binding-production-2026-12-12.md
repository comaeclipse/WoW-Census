# Production identity reconciliation, December 12, 2026

## Release and ownership

Codex, PostgreSQL 16.16 on the Go host, times UTC. The Go worker and ingest
binaries stayed online and unchanged. Claude's independent work can proceed.
Do not restart legacy_armory_step or enable WC_ROLLING_SHADOW. The binding
timer automatically admits history only after collection cursors clear.
At 22:34 there were 11 open. Source changes can drain during the wait.
No statistical reader changed and no legacy window job was retired.

| Time | Release | Checksum (SHA-256) |
|---|---|---|
| 22:22:30 | aa02d85a, 2049 identity_backfill | 2e9af8597826ca9a34d96d3841e9fffd208849fa577acc29e0901dbf8e89a9cf |
| 22:22:49 | first wcbind canary | d63314e81930c1aacd1d77e2c63f80567a204c256fabef8d1ab541df1fe935d9 |
| 22:24:12 | 45cb4fce, wcbind-v2, timer e66c93ef | 15f0fbb2e8c1bf75e77c28ac89ac834994823ab61988b9462a4093d8adbd8aad |
| 22:31:14 | 6ffa8b6d, active wcbind-v3 | 38388d7c3e57f538a64f13c7af89eb2dcbc12517c54e825e2ba3dcd13c74aab9 |
| 22:34:09 | 75640629, 2050 binding_provenance | fa11849786b69afc18ae03b0c3e81c25c26f72c1fc44bfe95881f01907bf447a |

Release directory is /srv/wcstaging/wcbind-2049. Installed units are in
/etc/systemd/system. Active service hash
cedc127f5e38a01228a1b885fa17db42e64f51a4f78b2e7f1f79b5d6c52ce3b7,
timer ebe57282559e79c0ae01ada8c974291698470308cb139df3bebe92164bc8abd3.
The service uses the worker budget file after the base environment, the
maintenance connection, 1 pool connection and a separate budget lock session,
20% CPU quota, 128 MiB memory limit, a 25 s page launch window, max 32
commits of up to 32 historical keys, 4 s transaction deadline and 250 ms
lock timeout. HoldBootstrap and Yield run per page. The 30 s timer
continues with keyed checks after history completes. No routine history rescan.

**Pause/rollback.** Run `systemctl disable --now wcbind.timer` and let any
active service finish. Capture stays on, preserving pending keys. For a v3
binary regression, verify the v2 hash above and restore the original unit with
`install -m 0644 /srv/wcstaging/wcbind-2049/wcbind.service /etc/systemd/system/wcbind.service`
then `systemctl daemon-reload`. For 2050, check the current migration checksum
and verify rollback-2050.sql SHA-256
35c1c51fcbe1bf3b51fc634bdefbdad32d0294bc504f2f338f288a607e265adc.
Run `sudo -u postgres psql -X -v ON_ERROR_STOP=1 -p 5433 marketlens -f /srv/wcstaging/wcbind-2049/rollback-2050.sql`.
Forward and inverse executed in one transaction before the final 2050 deploy.
2049 is additive. Keep the cursor, exceptions and evidence. Never clear source
bindings en masse. Verify the current PK and owner against binding_applied
before any individual correction. A later source write can supersede the audit.

## Why coverage was missing

- 1016 and wc.legacy_seed show that the original profile walk stopped at
  retail / eu / 216644470 with done=false. The inspect phase follows profiles
  and had no cursor. Copied rows predate the native writers. 2050 removes the
  older trigger's live name allocation on unbound replays and the inspect
  trigger's blind legacy-only fallback. Current Go writers supply identities.
- Forever profiles (2006), ClassicPlus (2015), verified and reviewed /who
  (2017), Taiwan (2023) gained nullable identity columns without a corresponding
  old-row seed. New Go imports pass resolved IDs. Exact historical writer
  provenance is unavailable for each row. The evidence supports an incomplete
  migration, not an assertion that every NULL came from a particular writer.
- 2049 captures NULL inserts, corrections, key moves and deletions on all seven
  sources. 2050 requeues quarantined verified/profile peers when evidence arrives.
  Physical PKs use native comparisons. Root resolution follows explicit merges,
  flags name moves and possible duplicates, and never assigns a historical name.
  Realm evidence includes alias chains, explicit source-region keys and dated
  class/race matches. A Forever numeric ID alone is insufficient. Taiwan rows
  without sufficient evidence stay quarantined. No guessing from a current name.
- These checks do not certify every pre-existing non-NULL binding. Further work
  includes checking later changes to cross-table evidence, conflict review and
  validating the live native writers under real uploads, including name reuse.
  Neither the audit nor the change-attempt counters are public statistics.

## Binding coverage

Baseline before the canary. Profile and external rows marked sample use
SYSTEM block sampling (seed 42), not an extrapolation. Inspects and Taiwan
are direct counts. Repeated source rows are not unique characters.

| Source | Edition | Bound / examined | Measurement |
|---|---|---:|---|
| Armory | retail | 9,291 / 20,698 | sample 1% |
| Armory | classic | 978 / 978 | sample 1% |
| Armory | hardcore | 311 / 311 | sample 1% |
| Armory | classic-progression | 1,518 / 1,518 | sample 1% |
| Armory | mop-classic | 2,973 / 2,973 | sample 1% |
| Armory | sod | 0 / 103 | sample 1% |
| Forever profiles | forever | 24 / 4,830 | sample 0.5% |
| Verified | forever | 0 / 19,277 | sample 0.5% |
| ClassicPlus | forever | 0 / 6,119 | sample 0.5% |
| Reviewed /who | forever | 0 / 3,310 | sample 1% |
| Taiwan | forever | 0 / 3,558 | direct |
| Inspects | retail | 0 / 4,494 | direct |
| Inspects | classic | 0 / 10,974 | direct |
| Inspects | classic-beta | 0 / 15,298 | direct |
| Inspects | classic-progression | 0 / 24,629 | direct |
| Inspects | forever | 0 / 22,175 | direct |
| Inspects | hardcore | 0 / 1,177 | direct |
| Inspects | mop-classic | 0 / 4,460 | direct |
| Inspects | sod | 0 / 791 | direct |

## Production canary and validation

Selected 48 unbound keys, including recent records, via bounded index probes.
All 44 applied rows were reread against the original PK and checked against
the canonical survivor and edition. Zero mismatches, 40 distinct roots. The
four linked Forever profiles share owners with verified rows. Independent
checks on the first eight inspects confirmed raw binding, class, race, realm
and observation interval. Four Taiwan keys have no verified realm or
contemporaneous census match. No ambiguous decision and no pending change
remained. This deliberately selected cohort is not a success-rate estimate.

| Source | Edition | Newly bound | Quarantined |
|---|---|---:|---:|
| Inspects | retail | 8 | 0 |
| Armory | retail | 4 | 0 |
| Verified | forever | 20 | 0 |
| ClassicPlus | forever | 4 | 0 |
| Reviewed /who | forever | 4 | 0 |
| Forever profiles | forever | 4 | 0 |
| Taiwan | forever | 0 | 4 |

The 32-key change run took 3.566 s, about 9 keys/s during processing, including
100 ms spacing. The v3 12-key replay took 1.348 s. Source attempts include
retries. History has processed 0 of approximately 9,816,753 rows (pg_class).
This includes already-bound rows. At most 1,024 historical keys per activation
and a 30 s idle interval imply a lower bound of about 80 hours after admission,
before run time, retries and deferrals. No measured historical ETA. The
rolling bootstrap remains off. Production parity, quiet-period catch-up,
serving readiness, and post-retirement measurement are outstanding.
Use [the bounded status report](../../tools/rolling-binding-status.sql).

## Resource evidence

Binding relations including indexes grew from 98,304 to 196,608 bytes on
vol_pgdata. Per-statement pg_stat_statements samples for the six source UPDATE
shapes totaled 739,433 WAL bytes and zero temporary blocks written (8 inspect,
4 ClassicPlus, 20 verified, 4 Armory, 4 /who and 4 Forever profile updates).
This excludes queue, audit, cursor, DDL and other statements. Statement entries
can be evicted. Peak observed pending keys 36, then zero. The database-wide
temp counter rose 1,319,664,728 bytes from 22:22:49 to 22:31:43 with other
jobs active. Deadlocks stayed at 51. No waiting lock at the final probe.
These are short observations, not a peak forecast for the complete backfill.

At 22:31:30 root had 16,277,667,840 bytes free and the volume 43,106,840,576.
Keep the 12 GiB root start guard, 6 GiB hard guard and separate 5 GiB volume
guard. Device counters from 22:21:29 to 22:31:30 showed sda averaging 0.68 ms
per completed read and 0.36 ms per write under light mixed traffic, compared
with vda 0.13 ms and 1.24 ms. These device-level numbers do not measure
saturation. Prefer SET LOCAL default_tablespace='vol_pgdata' for the new rolling
relations and explicitly TABLESPACE vol_pgdata for the new concurrent indexes.
Verify actual placement including indexes. The prior 1.7 GB persistent estimate
fits the volume, but root WAL, source heap updates, bloat, active queues and temp
peaks still require measurement during history. No history relocation or guard
reduction. No PC offload. Indexed database evidence and locks dominate these
small pages, and there is no measured benefit to remote preparation.

PG 16.16 tests passed for binding, migrations, rolling, source, inspects,
ForeverPulse, ClassicPlus and Taiwan. The Windows C-locale cluster failed two
accented-name assertions. Both full identity and Armory suites passed unchanged
on an isolated PG 16.16 ICU cluster. Production C.UTF-8 confirmed DÁRK and Dárk
normalize to the same key. This validates the case-folding explanation only.
