# Rolling production preflight, December 12, 2026

Read-only on the Go host, PostgreSQL 16 port 5433. At 22:03 UTC the collection
cursor had 11 entries in the legacy phase and one in applied. All three window
jobs remained enabled. No rolling migration, bootstrap, publication or retirement
was performed. The existing rolling_forever_profile_identity index was ready
and valid on forever_armory_profiles(identity_id).

## Binding coverage blocks activation

[Reproduce the block sample](../../tools/rolling-source-coverage.sql) in a
read-only transaction. Counts refer to individual retained source rows. They
can overlap within and across sources. Repeatable sampling depends on physical
layout. The last column uses the current UTC day and the preceding 59 days.

| Source | Sampled | Bound identity | Unbound with recent activity |
|---|---:|---:|---:|
| Verified | 19,277 | 0 | 19,277 |
| Forever profiles | 4,830 | 24 | 4,806 |
| ClassicPlus | 6,119 | 0 | 6,119 |
| Armory profiles | 12,705 | 7,283 | 2,932 |
| Reviewed /who | 3,310 | 0 | 3,310 |

The indexed reader joins these sources by identity_id. Rows without a binding
cannot be recovered by walking wc.character_identity. Some observations may
also appear in census. No unique-character deficit can be inferred from this
sample. Migration 1002 explicitly excludes Forever from unique region-wide
Armory ID matching. A current name holder alone cannot prove historical
ownership. Reconcile retained evidence against source-specific keys and
identity events, quarantine ambiguous ownership, and measure exact residual
coverage by source before freezing the bootstrap range. Re-run parity after
concurrent changes drain.

## Disk and release gates

At 22:03 UTC df reported 16,209,973,248 bytes free on / and 43,107,160,064
on /mnt/pgdata. Above the 12 GiB root guard this leaves 3,325,071,360 bytes.
The checklist's prior 2.7 GB peak estimate would leave only about 625 MB of
margin and excludes any additional historical binding work and capture backlog.
The new volume is a separate filesystem. Capacity there cannot be counted on /
without explicit placement. Measure actual queue, WAL, index build, temp,
cohort and corrected population peaks before approving placement or moving
history. Neither guard changed.

The draft 1032 checksum changed to support a verified prebuilt merge index.
No 1032 entry was present on production. Existing local databases that applied
the earlier draft need a fresh fixture or reviewed migration reconciliation.
Never overwrite an applied checksum. Review 1032, 1035, 2039, 2040 and 2048
together before installation. Confirm the full source trigger inventory,
write overhead, metadata dependencies and correction races. Keep the worker
flag off and the existing readers live pending these checks. Publication also
requires independent statistical parity, serving facets, coverage and expiry
readiness. No 24/72-hour observation clock has started for rolling.
