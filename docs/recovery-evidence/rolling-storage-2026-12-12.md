# Rolling state storage and component validation, December 12

Local PostgreSQL 18; isolated disposable databases. No writes to
`marketlens_local` or production. These are storage/component experiments, not
the requested R2 retrieval-to-website acceptance tests or production savings.

| Layout | Identities | Scope memberships | Heap B | Index B | Total B | B/identity | Projection at 8.7m identities |
|---|---:|---:|---:|---:|---:|---:|---:|
| Original per-scope row, two secondary indexes | 200,000 | 800,000 | 72,024,064 | 68,173,824 | 140,247,040 | 701.24 | 5.682 GiB |
| Implemented lossless grouped payload, identity PK and due index | 200,000 | 800,000 | 17,670,144 | 8,011,776 | 25,714,688 | 128.57 | 1.042 GiB |

Original fixture: four independent scopes, 20% active. Compact fixture: four
independent scopes, 20% active, plus divergent activity in one collection for
every seventh identity. Average encoded payload: 23.74 B. Inserts commit in
batches of at most 256 identities. Compact storage test completed in 2.15 s;
this timing excludes source parsing, queues, aggregation and HTTP publication.

Projection scales this fixture's relation size, not production's measured
distribution. It excludes source indexes, scope dictionaries, counters, cohorts,
queued concurrent changes, transient WAL, dead tuples and deployment rollback
space. It is **not** permission to spend the droplet's remaining headroom.
Existing 12 GiB start / 6 GiB hard guards remain unchanged.

Reproduction:

- Original/illustrative layouts: run `tools/measure-rolling-storage.sql` only in
  a new empty disposable database. Its 48/96-byte illustrative payload tables
  are not the implemented codec and are excluded from the comparison above.
- Implemented layout: from `go-site`, set `WC_TEST_ADMIN_URL` to the local
  disposable-database administrator and `WC_ROLLING_STORAGE=1`, then run
  `go test -count=1 -run TestCompactStorageFootprint200k -v ./internal/worker/rolling`.

The implemented codec preserves independent scope states, applied flags,
comparison cohorts and deadlines. It rejects truncation, overflow, duplicate
scope IDs, unknown versions and excessive payload/scope sizes. Random round-trip
tests include shared and divergent state. Expiration reads stored state only;
daily chart bins expire by an indexed bounded delete, independently of identity
deadlines. This avoids identity rewrites merely to remove an expired chart bin.

Component PostgreSQL tests cover duplicate no-write behavior, source corrections
and deletions, merge lineage, rollback, concurrent replay, concurrent source
commits, bootstrap high-water/restart, UTC boundaries and quiet expiration.
Current-realm tests follow the user's clarification: all retained activity moves
to one current realm, former realm contributions retract, ambiguous current
locations retain edition counts and explicit unknown-realm coverage. Remaining
current-location sources and durable correction/delete capture still gate
publication. The prototype remains disabled and is not yet a website source.

CPU, peak memory, physical IO, lock waits, full queue drain and HTTP p95/p99
were not measured by this storage experiment. Those remain required in the
shared architecture acceptance checklist; no performance-completion claim is
made from these numbers.

Final component validation: rolling, census, feed, scheduler, serving and
wcworker package tests passed against disposable PostgreSQL databases. Rolling
tests additionally verify a contended identity lock fails within the transaction
budget, rolls back cleanly and succeeds on retry; four changed scope states
write one identity row. The rolling suite passed after the realm clarification
(14.868 s). A two-worker decoder fuzz run passed 63,821 executions in 3 s;
`go vet` passed for rolling, feed, scheduler and wcworker. Rolling operations
enforce a four-second context, 3.5-second statement timeout and 500 ms lock wait.
