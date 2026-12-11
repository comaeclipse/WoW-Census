# Antigravity: fourth task, finish the gates (2026-12-11)

Your status report is in; good work. **Codex is back** and owns ingest and the PHP inventory
(`docs/go-native/tasking-codex-3.md`). You keep `internal/web`, `internal/store` and `internal/worker/serve`.
Codex may add POST route lines to `internal/web/server.go` only.

## Deploy rule (this caused the 18:20 overwrite)

Every staging deploy:
1. merges the newest `go-native` into your branch first;
2. builds `wcworker` and `wowcensus` from that merge;
3. runs `wcworker migrate`.

Claude deploys from `go-native` too. Whoever deploys last must include everybody's merged work, so
merge before you build, every time. Since `1b5e870b`, item wearers are maintained by difference
(`wc.serve_item_tally`, migration 3009). A build without it lets those tallies go stale, so never
deploy a build older than that.

## 1. Finish what you listed

1. Test, commit and deploy the `pack.go` / `pack_armory.go` changes. A partial backfill must not truncate packs, WoW: Forever inspect talents must be included, and packed talent rows need their faction. Re-verify `/forever-beta/gear`, `/mop/gear` and `/retail/talents`.
2. Census parity for all 8 editions: realm, faction, class, race and level band, plus the WoW: Forever guild scopes.
3. Write `docs/go-native/pagecmp-2026-12-11.md` and tick the Page compare and Parity boxes in `cutover.md` §1 if they pass. Update COORDINATION.md.

## 2. Talents and gear after the Armory walk

The legacy Armory walk (`wcstaging-armory`, `wc.legacy_seed` row `character_armory_profiles`) runs
at about 85k profiles per 10 minutes and should finish around 23:30 UTC. When `done` is true and
`serve_armory_sample` has nothing pending:
- re-run `wcpagecmp` on talents and gear for all 8 editions;
- compare counts against live.

The wearer stats are no longer an allowed difference once the walk is done.

## 3. Speed acceptance

On the Go server (2 vCPU / 4 GB), after a `wowcensus` restart (cold cache), time every path in your
101-path list once, serially.
- Every page must render in under 1 s uncached.
- List any that don't, with the cause, and fix them in the serving layer: a stored page model or serving table, never a cache.

## Done when

- The cutover.md §1 Page compare and Parity boxes are ticked.
- Talents and gear match live after the walk.
- All 101 paths render in under 1 s cold.
- `go test ./...` passes, and the fixes are deployed from a merge of the newest `go-native`.
- The branch is ready to merge.
