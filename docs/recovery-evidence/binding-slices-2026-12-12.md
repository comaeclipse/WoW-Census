# Identity reconciliation checkpoint, 12 December 2026 UTC

**23:25 UTC production handoff.** The timer now runs v5 from 695eebd2,
SHA-256 56bb96ebb0f93e439be153f595e7c0bc3636d1a7647418aea6352d6ebe20775e.
v4 trials were from c45b6af2. Verified the first v5 invocation committed
128 SoD bindings and deferred at 512 foreground entries. The queue drained.
The timer wakes ten seconds after completion, up to 64 pages per invocation.
Check systemctl show wcbind.service -p ExecStart and journalctl -u wcbind.
Do not run v3 history alongside the new slices.
14 recent slices enabled, including five waiting for Forever collections.
Taiwan stays held because the reader has no realm evidence for that source.
Do not manufacture 3,558 identical failures. Four examples remain quarantined.
Four Armory editions have no recent missing keys. The remaining slices resume
from wc.binding_slice, not the superseded wc.binding_walk.
Pause with `systemctl disable --now wcbind.timer`, let the service finish,
and preserve all captures, queues, audit rows and checkpoints. The previous
units are /srv/wcstaging/wcbind-2049/wcbind.before5.{service,timer}.
For rollback, restore the units with the service's -history flag removed.
Keep migrations 2051/1032/1035 and the empty unpublished rolling tables.
Use [the bounded status query](../../tools/rolling-binding-status.sql) against
PG 16.16 port 5433 on the Go host. Preserve reviewed keys and source cursors.
Never rerun the inventory to poll status.

## Frozen one-time inventory

[Inventory](../../tools/rolling-binding-inventory.sql) used 2,048-block TID
ranges with stable insert/update/delete counters across the pass. Counts refer
to source rows, not unique identities. The 7/30/60 columns are nested unbound
counts from primary source activity dates ending Dec 12 UTC. Snapshot dates
and other ownership evidence are separate publication checks.

| Source | Edition | Total | Bound | Unbound | 7 | 30 | 60 |
|---|---|---:|---:|---:|---:|---:|---:|
| forever_armory_profiles | forever | 1175432 | 712 | 1174720 | 747784 | 1137844 | 1174720 |
| character_inspects | classic-beta | 15298 | 0 | 15298 | 0 | 0 | 4400 |
| character_armory_profiles | sod | 14332 | 0 | 14332 | 669 | 2438 | 11921 |
| external_tw_characters | forever | 3558 | 0 | 3558 | 0 | 3558 | 3558 |
| external_verified_characters | forever | 4187373 | 20 | 4187353 | 0 | 2807027 | 4187353 |
| character_armory_profiles | classic | 105599 | 105599 | 0 | 0 | 0 | 0 |
| external_who_sightings | forever | 396105 | 4 | 396101 | 0 | 200741 | 396101 |
| character_inspects | classic | 10974 | 0 | 10974 | 0 | 345 | 9510 |
| character_armory_profiles | hardcore | 31493 | 31493 | 0 | 0 | 0 | 0 |
| character_armory_profiles | classic-progression | 146020 | 146020 | 0 | 0 | 0 | 0 |
| character_inspects | hardcore | 1177 | 0 | 1177 | 0 | 0 | 967 |
| character_inspects | classic-progression | 24629 | 0 | 24629 | 0 | 460 | 23996 |
| character_inspects | sod | 791 | 0 | 791 | 0 | 2 | 696 |
| character_inspects | mop-classic | 4460 | 0 | 4460 | 0 | 38 | 3423 |
| character_armory_profiles | mop-classic | 309285 | 309285 | 0 | 0 | 0 | 0 |
| external_classicplus_characters | forever | 1486270 | 4 | 1486266 | 0 | 795456 | 1486266 |
| character_inspects | retail | 4494 | 8 | 4486 | 0 | 199 | 3400 |
| character_inspects | forever | 22175 | 0 | 22175 | 0 | 4019 | 22175 |
| character_armory_profiles | retail | 2175458 | 974249 | 1201209 | 125944 | 375491 | 654825 |
| Total | All | 10114923 | 1567394 | 8547529 | 874397 | 5327618 | 7983311 |

564,218 missing bindings fall outside the primary 60-day target. Keep older
evidence for name reuse, transfers, retained snapshots and lifetime metrics.
Skip fully bound Armory editions. Use scoped keysets, not a second global walk.
Admission excludes active collection editions because both writers can queue
the same canonical identities and downstream census aggregates. The old global
cursor check was conservative. At 23:24 all 15 active cursors were Forever.
The global heavy and bootstrap slots, pressure checks, disk guards, four-second
transaction budget and 250 ms lock timeout still apply. v5 also defers at
512 foreground feed entries and waits for verified data before Forever profiles.

## Production benchmark and release

2051 applied 22:55:05, SHA-256 8b0d1bbeb9ea045a3a4f0597f04c36289d4200fa19c06345afb9c4c17df35a99.
1032 and 1035 applied 22:57:08, SHA-256
e1123b6a10ae0332ae317964a414c760da203f489e1c1802c8a813fb44eb645f and
422733b30241679a6f5a73568f0e03e704d5259cb43d12a354d56425f68852a6. Five private rolling tables
and nine indexes including the concurrent merge-parent index were verified
on vol_pgdata. 106,496 bytes including indexes on the five tables at rest plus
8,192 for the merge-parent index. Reader, consumer, bootstrap and expiration
remain disabled. No legacy job retired. No public scope is certified.

Historical v4 trials used actual committed pages. First SoD page bound 16.
The following 12 pages bound 928/928 in 7.654 s (121/s), 8,243,792 statement
WAL bytes, 1,684 shared block reads, zero temp blocks written, 2.08 sampled
PostgreSQL CPU seconds, 8,840 KiB peak sampled private backend memory, one
sampled waiting lock server-wide, foreground queue peak 2,400 then drained.
Peak sampled free-space decreases were 4,546,560 bytes root and 319,488 volume.
Inspect trial across Classic, MoP Classic, Retail and SoD examined 1,792 and
bound 331 in 6.579 s (272 and 50 rows/s respectively), 12,519,756 statement
WAL bytes, 8,082 shared block reads, zero temp blocks written, 2.05 sampled
backend CPU seconds, 11,636 KiB peak sampled private memory, zero sampled
waiting locks. Root and volume decreases were 372,736 and 606,208 bytes.
These are short-run peaks including unrelated disk activity, not a full-scale
forecast. Shared reads can hit OS cache. Eight Retail pages skipped 8,192 keys
without a source rewrite. Before v5, 2,736 examined, 1,275 bound, 1,461
quarantined (882 no region, 579 no dated match), zero classified ambiguous.
At 23:24 all 137 newly inserted profiles were bound (44 Retail, 49 MoP Classic,
44 Forever). No new inserts observed for other sources. No extrapolation.

## Remaining gates

A scope can publish without an all-time walk only after proving all relevant
activity including retained snapshots has complete ownership, concurrent
changes have drained, and expiry and independent parity pass. Current global
publication flags cannot certify a subset. Never turn them on for partial
data. Remaining source index prebuilds, 2048 capture, scoped readiness, peak
disk measurement, independent parity and cutover remain open. Keep the three
window jobs. A global ETA cannot be inferred from non-Forever batches.
