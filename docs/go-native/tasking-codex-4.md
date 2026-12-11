# Codex: finish (2026-12-11)

Continue on `go-native-codex-3` (119cde08) in `C:\Users\skarz\Documents\Projects\MarketLens-codex`. Merge the
newest `go-native` first (`git merge go-native`); it has moved since your base. Same rules as
`tasking-codex-3.md`:
- MCP tools only, never ssh/scp;
- live is read-only;
- commit as `comaeclipse` with no AI attribution;
- your migrations are 2xxx.

## 1. Correct the inventory (`docs/go-native/php-inventory.md`)

Claude checked these rows; change them:
- **`wowcensus-forever-class-profiles`** is not a gap. The Go race and class pages read
  `wc_serve.profile_build` / `wc_serve.profile_level`, which the Go profile consumers maintain
  (`internal/store/profiles.go`, `ForeverRaceProfileTables`). No Go SQL reads `forever_race_profile_*` or
  `forever_class_profile_rollup`; those names appear only in comments. Mark it replaced, and name the consumers.
- **Shoutbox, blog, admin, Discord, upload**: the Go routes already exist in `internal/web/server.go`:
  - `/shoutbox`, `/shoutbox.php`;
  - `GET`/`POST /blog.php`;
  - `/admin`, `POST /admin/cache/flush`;
  - `/discord/interactions`, `/upload`.

  Mark them replaced, with the route names. Check each one writes the same tables as the PHP handler. Read the PHP under `laragon-php/` and compare INSERT/UPDATE targets. List any table PHP writes that Go doesn't.
- **Traffic**: the access log was rotated, so take counts from the data instead. For every data-bearing row, give the newest row timestamp and the row count of the last 30 days in the table it writes, read-only on live. A writer with no rows in 30 days is a retire candidate, not a port.

## 2. The two adapters

For `ack-character-bundle.py` with the guild/activity bundles, and for the appearance pilots (`import-classic-appearance-pg.py`, `import-appearance-pilots-pg.py`):

1. First, the §1 data check: when did each last write, and how many rows in 30 days.
2. If it wrote in the last 30 days, port it as a `wcingest` transport (`manual_submissions` / `stage-file` input), with a parity test on a retained real input.
3. Otherwise put it on the retire list with the date it last wrote. The user decides.

## 3. R2 ingest parity (the important one)

This is the open item from your last task, unchanged.
- Input: the 31 uploads pulled on 2026-12-11, in the spool `C:\Users\skarz\AppData\Local\Temp\claude\s\961164192402\scratchpad\r2trial\spool`. Copy the files out of the spool; never modify it.
- Build two local databases from the same base (local PostgreSQL 18 on port 5433, role skarz; never write to `marketlens_local`).
- Import the uploads with `wcingest` into one, and with the Python importer (local only, no ack, no live) into the other.
- Diff every table either wrote, row by row.
- Note: blank-realm WoW: Forever buckets are placed by votes from existing characters. Both databases must start from the same character rows, or placements will differ for that reason alone.

Write `docs/go-native/ingest-parity-r2-2026-12-11.md`. Every difference is fixed or explained.

## Done when

- The inventory has no **missing** row.
- The retire list has dates.
- R2 parity has no unexplained difference.
- `go test ./...` passes after merging `go-native`.
- COORDINATION.md says the branch is ready to merge.

Report:
- the commits;
- the retire list, one line per item;
- the parity result in numbers.
