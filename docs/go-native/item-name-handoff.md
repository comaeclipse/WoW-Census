# Item-name dictionary handoff

Migration 3020 is validated on PostgreSQL 16.16 and is not deployed. This is the release sequence for an authorized deployment agent. Do not apply a later step in the same action as an earlier one. Do not build the release binary until this branch has been merged with current `go-native`.

Codex's rolling publication is a different gate. No census edition is approved for that route. This handoff does not publish rolling membership and does not change `internal/worker/rolling`.

## What is already true

Branch `go-native-grok-routes`. As of this handoff, `go-native` had moved to `b620b075` (migration 2052 and the seen-activity route). Merge that, and anything newer, before building. The binary has to contain the live worker, web, and ingest fixes, including Codex's binding release and any Antigravity pack or roster fixes that are already in production.

PostgreSQL 16.16 tests (`server_version_num` 160016), including a 5,514-row live auction sample, passed for precedence, out-of-order corrections, equal-timestamp ties, duplicate snapshots, bootstrap resume, concurrent imports, the publication gate, and an `en-US` ICU database. The cluster default collation is `C`. Name SQL pins `COLLATE "C"`.

## Four separate steps

1. **Install.** Apply migration `3020_item_names.sql` through the normal migrator. Checksum, sha256 of that file:

   `e79dc7260362c96eb38680569a4503554f5cd7e9c8024eb49a76cb06bff89316`

   After apply, `wc.schema_migrations` for version 3020 must have that checksum. Stop if a different 3020 checksum is already recorded. The job `serve_item_names` is inserted disabled. `published_at` stays null. The trigger maintains the dictionary for new snapshots. Website and auction readers keep their previous queries.

2. **Bootstrap.** Deploy the worker from this integrated revision first, so it registers `serve_item_names`. Then run `go-site/deploy/item-names/bootstrap.sql`. It enables the job and refuses if advisory lock `(classid 30563, objid 1000)` is already granted. That lock is the shared bootstrap slot (`sched.HoldBootstrap`), also used by `serve_page_fresh`'s item bootstrap, wcbind, and rolling shadow. Codex recorded on 2026-12-13 that index builds are using the maintenance and bootstrap locks. Do not enable this job until that lock is free. The job copies existing names in 128-page transactions, 3.5 s statement timeout, under the slot, and stops at `done_at`. It does not mark the dictionary ready or published. Wait until `done_at` is set. A second run reads one state row and returns.

3. **Readiness.** Run `go-site/deploy/item-names/ready.sql`. It compares a bounded per-item sample with the snapshot winner. It does not sort an edition. A mismatch raises and does not publish.

4. **Publication.** Run `go-site/deploy/item-names/publish.sql`. Only then do `SavedItemNames`, `LatestScanName`, `RecipeTaught`, auction gap-fill, and the Forever CSV metadata lookup read `wc_serve.item_name`. The web name map reloads within ten minutes. Restart the web process before measuring the dictionary path.

Until step 4, an incomplete dictionary cannot change a displayed or imported name.

## Behavior that starts at publication

Approved 2026-12-12: after publication, deleting or aging out snapshots does not remove the winning name. The old queries re-read remaining snapshots, so they lose that name. The dictionary keeps it. A later observation that wins precedence still replaces it. There is no delete trigger and no recompute from history.

The six-hour no-write draft is not in this migration. A newer winning capture is stored even when the name is unchanged. Skipping that timestamp let a later, older correction replace a newer observation. A duplicate snapshot (`ON CONFLICT DO NOTHING`) still does not write. A losing observation still does not write. Equal `(game, captured_at)` cannot occur twice in `local_auction_snapshots` because of the primary key. A merge batch that still ties orders by name, crafter, item source, then category, in byte order, and that result does not depend on input order.

Auction gap-fill before publication is still newest `captured_at`. After publication it copies the dictionary name, which is the page's winner, not necessarily the newest capture. A name the API sent is stored as sent.

## Disk and the bootstrap slot

Measured on the 16.16 dictionary built from 5,514 sample snapshot rows: 253 rows, average tuple width 138 bytes. The small table's heap was 48 KB and its indexes 156 KB; those are mostly allocation, not the steady per-row cost.

`marketlens_livecopy` has 88,291 distinct `(source_game, item_id)` values in 1,731,667 snapshot rows (580 MB). Production retail snapshots were about 11 million rows. At the sample's rows-per-item ratio that is about 673,000 retail items. Scaling the whole sample by that retail factor is about 2.0 million dictionary rows. Scaling by the snapshot volume (about 5 GB, roughly 8.6 times the sample) is about 760,000 rows.

Plan 500 bytes per row steady and 1 KB per row while updates are waiting for vacuum. `captured_at` is in `item_name_by_name`, so a newer timestamp is not a HOT update. That is about 0.8–2 GB, not a second copy of the snapshot table. Bootstrap commits every 128 heap pages, so the WAL is checkpointed rather than held as one multi-gigabyte transaction. The realistic write count is one insert per distinct item plus a replacement when a later page wins precedence.

Keep the table on the default tablespace. The 5 GiB volume already holds `local_auction_snapshots`. Do not start the bootstrap if root free minus 2 GB would cross the 12 GiB start guard. Remeasure free space that day. The last recorded free space, 16.18 GB at 2026-12-12 21:34, had room; it is not a current measurement.

The job also takes one heavy slot and defers when temp files, connections, ingest lock waits, or feed lag are already high.

## Rollback

Reader rollback, any time after publication: `go-site/deploy/item-names/unpublish.sql`. The next request uses the previous snapshot queries. The web process can keep the published map for up to ten minutes.

Full removal, only while unpublished, in one transaction: `go-site/deploy/item-names/rollback-remove.sql`. It refuses a different 3020 checksum. It drops the trigger, functions, tables, and job, and deletes the migration row.

## What this release does not do

It does not retire `serve_pack_pages`, change pack or roster code, or turn on rolling membership. Race-window counts, item-comparison tables, and auction acceptance measurements are still open and are not part of this deploy.
