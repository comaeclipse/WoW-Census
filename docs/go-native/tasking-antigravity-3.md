# Antigravity: third task, the cutover gates (2026-12-11)

`go-native-antigravity-2` (106aaaee) is merged into `go-native` and the full suite passes. Grok and Codex
are at their usage limits, so you now own Grok's serving/web area (`internal/web`, `internal/store`,
`internal/worker/serve`, migrations 3xxx may be added as 4xxx instead) for this task. Claude keeps disk,
the rollback publisher, TLS, secrets and backup.

The goal is two unchecked boxes in `docs/go-native/cutover.md` §1: **Page compare** and **Parity**.

## Access (read this first)

- Staging site: `http://107.170.47.7/` (Go web, behind nginx). Live: `https://wowcensus.io/`.
- **Never ssh or scp to either server.** Both firewalls ban clients that reconnect, and two bans already
  happened today. Use the `wowcensus` MCP tools. Every tool takes `server="go"` for the Go server:
  - `query_db` reads the staging database (port 5433, db `marketlens`; schemas `marketlens_import`, `wc`, `wc_serve`).
  - `run` and `job_start` run on the Go server as root.
  - `read_log` reads `unit:wcstaging-worker`, `unit:wowcensus` and `postgres`.
  - Without `server` the tools act on live: read-only queries only, nothing else.
  - If your MCP tool list has no `server` parameter, restart your MCP client. The daemon on this PC was updated today.
  - From a script, use `python tools/wowcensus-mcp.py call run '{"server":"go"}' - < script.sh`.
- Live HTTP: one request at a time, at least 2 s apart, never in parallel (live's PHP queue fills up).
  Staging HTTP: serial is fine, no pause needed.
- Work in `C:\Users\skarz\Documents\Projects\MarketLens-antigravity` on a new branch from `go-native`:
  `git -C ..\MarketLens-antigravity checkout -b go-native-antigravity-3 go-native`
  (fetch `go-native` into that worktree first; it is the same repository).
  Commit as `comaeclipse`, with no AI attribution. Do not touch the main checkout.
- Deploying to staging:
  - build `GOOS=linux GOARCH=amd64 CGO_ENABLED=0`;
  - upload with `upload_file(server="go")` to `/srv/wcstaging/<name>.new`;
  - then, in one `run`, `chown postgres:postgres`, `mv` over `/srv/wcstaging/wcworker` and restart `wcstaging-worker`. For the web binary, `install -m 755` to `/srv/wowcensus/current/wowcensus` and restart `wowcensus`.
  - Migrations: `sudo -u postgres env $(cat /srv/wcstaging/env | xargs) /srv/wcstaging/wcworker migrate`.

## 1. Page compare

`go-site/cmd/wcpagecmp` is on the Go server at `/srv/wcstaging/wcpagecmp`. Run it on the Go server as a
`job_start(server="go")` job against live and staging for every page family:
- per edition (WoW: Forever, WoW: Forever beta, TBC Anniversary, Classic Era, Season of Discovery, Hardcore, MoP Classic, Retail): index, realms, guilds, auction house, talents, gear, combos, geography, professions;
- 3 realm pages, 3 guild pages, 3 character pages, 3 item pages, 3 class/race pages, and the dungeon pages for each edition that has them;
- `/`, `/api/editions`, the Markdown copies (`.md`) of 5 pages.

For every difference:
- fix the Go code;
- or classify it as one of the known differences in cutover.md §1 (cache age, talent rows without realm/faction, empty gear runes, wearer stats still filling);
- or, if live is wrong (data the PHP site gets wrong), write that down with evidence.

Known problems to fix:
- `/forever-beta/gear` returns 404 on staging. Live serves it, and staging's own navigation links to it.
- `/forever/combos` and `/retail/combos` take 1.3–1.4 s uncached. Make them < 1 s, like the other pages: a stored page model or a serving table, not a cache.

Write the final table in `docs/go-native/pagecmp-2026-12-11.md`: path, result, and fix commit or classification.

## 2. Census parity

For every edition, compare staging's census numbers with live's:
- totals by realm, faction, class, race and level band;
- WoW: Forever guild scopes, using the same scopes the site shows.

Read the numbers from the database tables the pages use on each side, one query at a time on live, and
record them next to each other. Differences must be within `docs/go-native/stat-corrections.md`; anything
else gets a cause and a fix. Put the result in the same doc.

## Done when

- The two boxes in cutover.md §1 can be ticked: every page family compared with no unexplained difference, and census parity within stat-corrections.md for all 8 editions.
- `go test ./...` passes, the fixes are deployed on staging, and the branch is listed in COORDINATION.md as ready to merge.
- Report:
  - the commits;
  - the pagecmp doc;
  - every live-side error you found;
  - anything that needs a decision from the user, stated plainly.
