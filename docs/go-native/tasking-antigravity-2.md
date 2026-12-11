# Antigravity: second task (2026-12-11)

Your dungeon/combat-log consumers are merged into `go-native` (182d709f), and so are owner
`'antigravity'` (1017) and your consumers' owner change (4001). Codex and Grok are
unavailable, so you now also own the two Codex follow-ups below.

## Workspace rule (important)

Do **not** switch branches in `C:\Users\skarz\Documents\Projects\MarketLens`: that checkout is
shared and must stay on `go-native`. Your last run left it on `go-native-antigravity`, and two
other commits landed on your branch by accident. Work in your own worktree:

```
git -C C:\Users\skarz\Documents\Projects\MarketLens worktree add C:\Users\skarz\Documents\Projects\MarketLens-antigravity -b go-native-antigravity-2 go-native
```

Commit there as `comaeclipse`, with no AI attribution.

## 1. The Codex follow-ups you raised (you own `internal/ingest/combatlog` and `internal/ingest/dungeons` for this)

1. `marketlens_import.ingest_combatlog_class_spells`, written in `combatlog.Prepare`:
   - exactly the table and semantics in your COORDINATION note;
   - a migration in your 4xxx range;
   - `GRANT SELECT TO wc_worker`.
2. Drop `group_key` from `dungeons/import.go`'s `ON CONFLICT DO UPDATE`, so a duplicate upload of a grouped run is a no-op.
3. Tests:
   - re-importing a combat log and re-uploading a grouped run change nothing;
   - a combat log import fills `combatlog_class_spells` through your consumer, matching `tools/combatlog-player-stats.py` on your 6 real logs.

## 2. Cutover tooling: `go-site/cmd/wccutover`

`docs/go-native/cutover.md` §3–§5 are manual today. Write one Go command, run on the Go
server, that does them safely and serially. It connects to two databases:
- `-live`: read-only, the live server reached through the SSH tunnel;
- `-target`: the Go server's `marketlens`.

Subcommands:

- `lsn`: prints live's `pg_current_wal_lsn()`, then waits until the target subscription's
  `latest_end_lsn` passes it and `wc.feed_pending` has nothing older than that moment.
- `validate`: for every table in `pg_publication_tables WHERE pubname='wc_staging'` (read on
  live), compares `count(*)` and `sum(hashtext(row of the published columns only)::bigint)`
  on both sides.
  - Use the column list of the publication, because the target has extra Go-only columns
    (identity_id and others).
  - Run one table at a time, smallest first.
  - Print a table of results; exit non-zero on any mismatch.
  - Allow `-tables a,b` and `-resume` (skip tables already reported OK in a local state file),
    because the large tables take minutes each.
- `sequences`: reads every sequence in `marketlens_import` on live and sets the target's
  sequence to live's `last_value + 1000`. Then it checks `nextval` would exceed `max()` of the
  owning column, and prints what it changed.
- `single-writer`: disables and drops subscription `wc_staging` on the target (`ALTER ...
  DISABLE; SET (slot_name = NONE); DROP`). It requires `-yes`, and refuses unless `validate`
  passed in the state file.

Rules:
- the live connection must be opened `default_transaction_read_only=on`;
- never write to live;
- nothing runs in parallel against live;
- set `statement_timeout` per table generously, but always set it.

Test it locally against two local databases:
- a logical publication/subscription between two databases on the local PostgreSQL 18 (5433)
  is fine;
- or, if that's awkward, two databases filled from the same fixture, with one row changed to
  prove `validate` catches it.

Document usage in `docs/go-native/cutover.md` §3–§5, replacing the manual SQL there with
`wccutover` commands.

## Done when

- `go test ./...` passes;
- both follow-ups have tests;
- `wccutover` has tests for `validate` (catches a changed row, a missing row, and an extra Go-only column), `sequences` and the `single-writer` guard;
- your worktree branch is ready to merge, and listed in `docs/go-native/COORDINATION.md`.
