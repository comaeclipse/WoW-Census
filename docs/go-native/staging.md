# Staging on the Go server (107.170.47.7)

Set up 2026-12-11 (ARCHITECTURE §10 step 2).

## How it is connected

- **Live** (`wal_level=logical` since 2026-12-11 05:06 UTC):
  - Publication `wc_staging`, owned by wowcensus, covers the 158 `marketlens_import` tables that have a primary key.
  - The 25 tables without one are all derived `census_*` tables. They are left out, so live writes to them are unaffected.
  - Logical slot `wc_staging`; the `max_slot_wal_keep_size` of 4 GB applies to it.
  - Tables created on live later are not published until added with `ALTER PUBLICATION wc_staging ADD TABLE`.
  - DDL is not replicated, so a live release that changes a published table must make the same change on staging first.
- **Go server:** the PG16 cluster `16/replica` (port 5433, DB `marketlens`) was the physical replica. It was converted in place, without a copy, the same way `pg_createsubscriber` does it:
  1. replay paused;
  2. the slot created on live (consistent point `1D3/4A32C110`);
  3. promoted with `recovery_target_lsn` at that point (timeline 2);
  4. subscription `wc_staging` created with `copy_data=false, create_slot=false, streaming=on`;
  5. the origin advanced to `1D3/4A32C110`, then enabled.
- The tunnel `pg-live-tunnel.service` (127.0.0.1:5442 → live :5432) carries the subscription as `go_replica`.
- **Old physical slot:** `go_replica` on live was dropped 2026-12-11 (user approved). The remaining walsender named go_replica is the subscription's connection: the role is reused.

## What runs on staging

- `/srv/wcstaging/wcworker`, built from go-native, running as the service `wcstaging-worker` (user postgres).
  - Environment in `/srv/wcstaging/env`.
  - Disk guard at 6 GiB: the disk is 77 GB and the copy alone is 46 GB.
- All migrations through 3003 are applied (156 s on PG16). The legacy feed triggers are `ENABLE ALWAYS`, so they fire for replicated changes.
- **First load:**
  - `/srv/wcstaging/seed.sh` (transient unit `wcstaging-seed`) calls `wc.legacy_seed_step(20000)` (migration 1012) until it returns 0.
  - It pauses while `wc.feed_pending` holds more than 300k rows. Progress is in `wc.legacy_seed`.
  - It can be stopped and restarted at any point.
- **Dropped on staging only:** the frozen copies of live's derived census tables, to free 11.7 GB:
  - `census_characters`, `census_seen`, `census_sightings`, `census_cnt_zone_day`, `census_guilds`, `census_cnt_guild`, `census_cnt_race_day`, `census_guild_counts`.
  - They stopped updating at the cut. The wc tables replace them.
  - Go-site pages that still read them work only from cache until the go-native web build is deployed.
- PG18 on the Go server: `max_wal_size` lowered from 4 GB to 1 GB (its database is 316 MB).

## Throughput measured during the first load (2 vCPU / 4 GB)

| Stage | Rate |
|---|---|
| Legacy walk | ~380k keys/min |
| Bridge (`legacy_bridge`) | ~139k keys/min |
| Census consumer | ~43–57k identities/min |

The census consumer sets the pace: about 4 h for the full load.

wc storage is about 1 KB per character at 660k characters, which would be about 13 GB at full size. Re-measure after the load. `wc.legacy_identity` is bridge-only and is dropped at cutover.

## Checks

- **Subscription:** `select * from pg_stat_subscription` on staging, and `pg_replication_slots` on live.
- **Queue:** `select consumer, count(*), count(*) filter (where last_error is not null) from wc.feed_pending group by 1`.
- **After the first load:** compare the wc counters with live's legacy tables, serially and paced, edition by edition.
