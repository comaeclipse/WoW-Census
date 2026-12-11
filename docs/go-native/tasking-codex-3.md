# Codex: third task, nothing left on PHP (2026-12-11)

`go-native` is at `1b5e870b` or later. Since your last round, these landed:
- the WoW: Forever blank-realm recovery in Go ingest (b9b295be): it places all 30 blank buckets of the real R2 uploads exactly like Python;
- `WC_INGEST_TARGET=production` (b30e6a1e);
- the `leveling` section (5636c2bb);
- Antigravity's class-spell and `group_key` changes in `internal/ingest/combatlog` and `internal/ingest/dungeons` (106aaaee).

Read them before touching those packages.

The site is cut over when **nothing on live runs PHP or Python for data or requests**. Your
writer matrix (`go-site/internal/ingest/CUTOVER.md`) covers the five timers and the companion pull.
This task finds and closes everything else.

## Rules

- Work in your worktree `C:\Users\skarz\Documents\Projects\MarketLens-codex`:
  - start a new branch from the newest `go-native`: `git fetch` is not needed, it is the same repository;
  - run `git checkout -b go-native-codex-3 go-native` there.
- Commit as `comaeclipse`, with no AI attribution. Your migrations are 2xxx.
- Servers: **never ssh or scp.** Use the `wowcensus` MCP tools.
  - Without `server`, the tools act on live: read-only (`query_db`, `read_file`, `read_log`, and `run` with read-only commands only).
  - With `server="go"` they act on the Go server (staging).
  - If your tool list has no `server` parameter, restart your MCP client.
- Do not deploy to staging without merging the newest `go-native` first: three agents share it.
- Ownership:
  - you own `internal/ingest`, `cmd/wcingest`, and new packages you create;
  - Antigravity owns `internal/web`, `internal/store` and `internal/worker/serve`;
  - if you need a route registered in `internal/web/server.go`, add only the route lines and say so in your report.

## 1. Live inventory (read-only)

On live, list every:
- systemd timer and service under the wowcensus/marketlens/discord names, every cron entry, and every script in `/usr/local/bin` they call;
- nginx `location` that reaches PHP-FPM or another backend. Separate GET pages from POST/upload/webhook endpoints, e.g. `/discord/interactions`, upload receivers, shoutbox, admin, `/api/*`;
- PHP or Python file that writes to PostgreSQL. Grep the release under `/srv/wowcensus/current` for INSERT/UPDATE/DELETE/COPY and the callers.

Write `docs/go-native/php-inventory.md`, one row per item with:
- what it does;
- how often it runs, or how much traffic it gets (from the nginx access log, last 7 days);
- the Go replacement: an existing job, route or consumer named exactly, **missing**, or **retire**. Use retire only with a reason: no traffic, superseded, or a manual one-off tool.

## 2. Port everything marked missing

For each missing item that has data flowing or traffic:
- implement it in Go: a `wc.job`, a `wcingest` transport, or a POST route;
- with tests against real retained inputs, matching Python/PHP output, like your writer matrix rows.

The R2 receiver side is already Go. Check especially:
- the Discord `/submit` interactions endpoint and its saved submissions;
- the shoutbox;
- the standalone guild/activity bundle and the appearance-pilot transports your CUTOVER.md lists as "outside";
- `ack-character-bundle.py`;
- homepage observation writers;
- every Python tool `import-live.py` calls on the server.

Items you think should be retired go in a short list for the user, one line each with the reason. Do not retire anything yourself.

## 3. Ingest parity on the real R2 uploads

The 31 uploads pulled today (2026-12-10 16:44Z → 2026-12-11 09:16Z) are in the spool
`C:\Users\skarz\AppData\Local\Temp\claude\s\961164192402\scratchpad\r2trial\spool`:
- read it, don't modify it; copy the files elsewhere if you need a writable spool;
- `marketlens_local` already has them imported by Python today.

Steps:
1. Build two local databases from the same base, with the local PostgreSQL 18 on 5433 and role skarz. Use `CREATE DATABASE ... TEMPLATE` from a small fixture, or from `wc_trial` if it fits. **Never write to `marketlens_local`.**
2. Import the 31 uploads with `wcingest` into one and with `tools/pull-companion-uploads.py`'s importer (local mode, no ack, no live) into the other.
3. Diff every table either side wrote, row by row.

Every difference gets fixed or explained in `docs/go-native/ingest-parity-r2-2026-12-11.md`.

## 4. Production service units (not enabled)

On the Go server, write (don't enable or start):
- `/etc/systemd/system/wcingest.service`: `wcingest run`, role `wc_ingest`, `WC_INGEST_TARGET=production`;
- an env template `/srv/wcstaging/wcingest.env.example` with variable names only, **no secrets**;
- `/srv/wcstaging/enable-writers.sql`: the exact `UPDATE wc.job` list from your writer matrix plus anything from §2.

Then update `docs/go-native/cutover.md` §6 to use them.

## Done when

- `php-inventory.md` has no **missing** row left;
- the R2 parity doc shows zero unexplained differences;
- the units and SQL are on the Go server, disabled;
- `go test ./...` passes;
- the branch is listed in COORDINATION.md as ready to merge.

Report the retire list to the user plainly.
