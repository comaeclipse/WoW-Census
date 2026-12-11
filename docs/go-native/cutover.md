# Cutover runbook: live PHP → Go server (107.170.47.7)

ARCHITECTURE §10 step 4. Every production step needs the user's approval on the day. Live work goes through the wowcensus MCP tools (one connection, serial). The Go server gets one persistent SSH session.

Names:
- **live** = 162.243.9.180, PG16 `16/main`, DB `marketlens`;
- **staging** = the Go server's PG16 `16/replica` on port 5433, DB `marketlens`, which subscribes to live (`docs/go-native/staging.md`).

## 0. Go/no-go (all must hold)

- [x] **Codex:** every live writer has a Go job, tested, all 12 disabled; enable config in `go-site/internal/ingest/CUTOVER.md` (merged `deed494e`).
  Not covered and accepted: standalone guild/appearance transports; identity repair/merge stays operator-run.
- [x] **Grok:** no page reads a PHP-computed table (`8c52271a`, `docs/go-native/serving-reads-2026-12-11.md`).
- [ ] **Page compare:** `wcpagecmp` (one path at a time, ≥ 2 s between live requests) shows only cache-age differences, plus the known ones: talent rows without realm/faction, empty gear runes, wearer stats empty until the backfill reaches a character.
- [ ] **Parity:** census parity on staging against live is within `stat-corrections.md` for every edition, WoW: Forever guild scopes included.
- [ ] **Staging steady state for 7 days:**
  - feed lag p99 < 60 s;
  - no consumer `last_error`;
  - the ARCHITECTURE §9 metrics recorded in `wc.job_run` and `wc.server_health_sample`.
- [ ] **Disk on the Go server:** after the first load, at least 15 GB free with the guard at 6 GiB.
- [x] **Rollback publisher ready on the Go server:** `wal_level=logical` on `16/replica` (set and restarted 2026-12-11 19:55 UTC; subscription `wc_staging` resumed at once).
- [x] **Origin TLS:** live's Cloudflare origin certificate (`*.wowcensus.io`, valid to 2041) is in `/etc/ssl/wowcensus/` on the Go server, copied with the MCP `copy_between_servers` (never displayed). nginx listens on 443 (http2). `curl --resolve wowcensus.io:443:107.170.47.7` returns 200 (2026-12-11).
- [ ] **Secrets:** the user has run `wowcensus-install-secrets` (Discord, shoutbox hash key, admin hashes). `tools/import-community.py` has run once.
- [x] **Backup:** taken 2026-12-11 20:27–20:58 UTC: `C:\WoWCensusBackups\live-base-20261211T2027Z.tar.zst` (12.0 GB, sha256 d4e92543… matches the stream hash computed on live, slot dropped). a fresh `pg_basebackup` of live taken that day: run `python tools/stream-live-backup.py C:/WoWCensusBackups` on the PC. It runs pg_basebackup on live as postgres to stdout (-Ft, -X fetch, temporary physical slot, 30 MB/s cap, zstd), streams it to the PC (~12 GB, ~35 min), then drops the slot. Rehearsed 2026-12-11; live had no other database backup.

## 1. Uploads first (no data loss)

Companion uploads stay in R2 until acknowledged, and the pull job is paused next.

1. Point `/upload` and `/discord/interactions` at the Go server (nginx on live: `proxy_pass` to the Go server for those two paths). The Go server only stores submissions; `ingest_submissions` stays disabled.
2. Pause the companion pull task on the user's PC (Codex's scheduled task) and stop any running or manual `import-live.py`.

## 2. Freeze live writers

On live, stop and disable every writer timer:
- `wowcensus-hourly-armory`, `-blizzard-discovery`, `-raiderio-discovery`, `-daily-auctions`, `-daily-professions`;
- `-armory-spec-counts`, `-forever-class-profiles`, `-home-observations`, `-auction-retention`;
- any census build;
- every other running PHP/Python writer service.

Then check:
- `pg_stat_activity` shows no writer sessions (wowcensus role, non-idle);
- no locks in `wowcensus-heavy.log`.

PHP keeps serving read-only pages.

## 3. Final sync

Run `wccutover` on the Go server with `-live` pointing through `pg-live-tunnel.service` (`127.0.0.1:5442`, opened strictly `default_transaction_read_only=on`) and `-target` pointing at the Go server's PG16 cluster (`127.0.0.1:5433`, DB `marketlens`):

1. Capture live's current WAL LSN **L** and wait until `wc_staging`'s `latest_end_lsn >= L` and `wc.feed_pending` has drained all rows older than that moment:

```bash
wccutover lsn \
  -live "$LIVE_TUNNEL_URL" \
  -target "$TARGET_DB_URL" \
  -sub wc_staging \
  -state /srv/wcstaging/cutover-state.json
```

2. **Guild aliases.** `census_guilds` is not replicated. Re-copy the old-URL aliases from live through the tunnel (already done once on 2026-12-11, 599,724 rows):
   `\copy (SELECT source_game, legacy_id, id FROM marketlens_import.census_guilds WHERE legacy_id <> '' AND legacy_id IS DISTINCT FROM id) TO STDOUT` from live into a scratch table, then `INSERT INTO wc.serve_guild_alias ... ON CONFLICT DO NOTHING`.

## 4. Validate (serial; the large tables take minutes each)

Validate every table in `pg_publication_tables WHERE pubname = 'wc_staging'` one table at a time, smallest first, comparing `count(*)` and `sum(hashtext(row of published columns only)::bigint)` on both sides (automatically excluding extra Go-only columns on target):

```bash
wccutover validate \
  -live "$LIVE_TUNNEL_URL" \
  -target "$TARGET_DB_URL" \
  -pub wc_staging \
  -state /srv/wcstaging/cutover-state.json \
  -timeout 15m
```

- Any mismatch prints `MISMATCH`, records `validate_passed: false` in the state file, and exits non-zero, stopping the cutover.
- To check a subset or continue after an interruption, pass `-tables t1,t2` and/or `-resume` (skips tables already recorded `OK` in the state file):

```bash
wccutover validate \
  -live "$LIVE_TUNNEL_URL" \
  -target "$TARGET_DB_URL" \
  -pub wc_staging \
  -state /srv/wcstaging/cutover-state.json \
  -resume
```

**Sequences.** Logical replication does not carry them. Advance every sequence in `marketlens_import` on target to live's `last_value + 1000` and verify `nextval` exceeds `max()` of each owning column:

```bash
wccutover sequences \
  -live "$LIVE_TUNNEL_URL" \
  -target "$TARGET_DB_URL" \
  -schema marketlens_import
```

## 5. Single writer

Disable and drop subscription `wc_staging` on target (`ALTER SUBSCRIPTION ... DISABLE`, `SET (slot_name = NONE)`, `DROP SUBSCRIPTION`). This refuses unless `-yes` is passed and `validate` passed for every published table in the state file:

```bash
wccutover single-writer \
  -target "$TARGET_DB_URL" \
  -sub wc_staging \
  -state /srv/wcstaging/cutover-state.json \
  -yes
```

Then:
1. Enable the Go jobs:
   - Codex's ingest jobs with the settings in `go-site/internal/ingest/CUTOVER.md`:
     - hourly Armory: `hourly_armory`, `refresh_ingest_cache` (`-hourly-limit 400`, API and cache credentials);
     - `blizzard_discovery` (Blizzard credentials); `raiderio_discovery` (optional API key);
     - `daily_auctions` and its cache refresh (API and cache credentials);
     - `daily_professions` (`-professions-limit 1000`);
     - companion/desktop pull, import, manual, ack and prune jobs (ingest token, remote ack flag);
   - `UPDATE wc.job SET enabled = true WHERE name IN ('auction_retention', 'data_retention')`;
   - `ingest_submissions`.
2. Start `wcingest`. `wcworker` is already running.
3. Resume the companion pull task against the Go server.

## 6. Production unit and enablement artifacts

The disabled production unit is `go-site/deploy/wcingest.service`; install it as
`/etc/systemd/system/wcingest.service`. Copy
`go-site/deploy/wcingest.env.example` to `/srv/wcstaging/wcingest.env` and fill
the values from the deployment secret store. The exact writer update is in
`go-site/deploy/enable-writers.sql`; review it after the PHP freeze and apply it
only after the subscriber has drained. Do not enable or start these artifacts
as part of a code deployment.

## 7. Rollback path

1. **Go server:** create `PUBLICATION wc_rollback FOR TABLE <the wc_staging list>`, with column lists that leave out Go-only columns.
2. **Live:** create `SUBSCRIPTION wc_rollback ... WITH (copy_data = false)` from the Go server, through a tunnel set up the other way.
   - Live's PHP triggers do not fire for applied rows.
   - Live then follows the Go system.
3. **Rolling back:**
   1. stop the Go writers;
   2. wait for `wc_rollback` to catch up;
   3. drop it;
   4. re-enable the live timers and PHP;
   5. switch the origin back.

## 8. Switch the origin

1. Cloudflare: point the `wowcensus.io` A record (proxied) at 107.170.47.7.
2. Purge the cache.
3. Watch the following, then remove the live nginx proxy for `/upload` and `/discord/interactions`:
   - Go access logs;
   - `wc.server_health_sample`;
   - the feed lag;
   - the error rate.

## 9. After

- Drop the logical slot `wc_staging` on live once `wc_rollback` is no longer needed. The 4 GB cap applies until then.
- Live stays stopped but intact, as a backup, until the user approves retiring it (§10 step 5).
- **Legacy bridge:** the triggers keep emitting for writes to `characters` and observations. Once Codex's ingest emits natively for every writer, drop the legacy triggers (`wc.install_legacy_feed` counterpart) so changes are not emitted twice. `wc.legacy_identity` stays: it maps the existing `characters` rows to identities.

## Cutover log, 2026-12-11

- 21:33 UTC live frozen: 9 writer timers disabled, cron `wowcensus-data` and `wowcensus-census-dirty-compact` renamed `*.cutover-disabled`; PC companion pull task disabled.
- Final LSN 1D9/B2B23FF0 reached on the Go server; `validate`: 156 tables, 0 mismatches.
- 22:04 `sequences` (5 advanced), `single-writer` (subscription `wc_staging` dropped), 13 writer jobs enabled, `wcingest` enabled and started.
- 22:06 Cloudflare: `wowcensus.io` and `www` A records -> 107.170.47.7 (proxied), cache purged. `d.wowcensus.io` still points at live.
- Not yet done: `wc_rollback` publication/subscription (§7); live's `wc_staging` slot still exists (drop after rollback is settled, §9).
