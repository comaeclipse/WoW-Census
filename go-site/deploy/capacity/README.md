# Go production capacity and recovery

Go host 107.170.47.7, marketlens on PostgreSQL 16 port 5433. The cluster name replica is historical. Confirm pg_is_in_recovery() is false before installing. The PG18 instance is separate.

## Monitoring

Install root-owned, non-writable-by-postgres copies of sample.py, run.sh, report.sql, schema.sql and restore-drill.sh under /usr/local/lib/wc-capacity. Run schema.sql once with psql -X -v ON_ERROR_STOP=1 against marketlens as postgres. Install the service and timer files under /etc/systemd/system, reload systemd and enable wc-capacity.timer. To pause only this monitoring, disable that timer. Retain the collected samples. No website release or scheduler restart is involved.

The five-minute service reads df-equivalent statvfs values and a few fixed directory sizes. Its first successful run each UTC hour records allocation for all non-session user heaps, materialized views, indexes and TOAST in marketlens. Each OID includes main, FSM, VM and init forks. Parent names attribute TOAST and indexes to their owner. Counters come from pg_stat_user_tables. Other queries use only tiny binding and bootstrap progress records and system catalogs. No scheduled COUNT or SUM over application heaps. The --baseline option is for installation checks only. No automatic deletion is configured. The collector currently costs about 0.3 MiB per hourly snapshot including its index.

Run as an operator on the Go server, via the existing connector.

    sudo -u postgres psql -X -p5433 -d marketlens -v hours=24 -f /usr/local/lib/wc-capacity/report.sql
    systemctl list-timers wc-capacity.timer
    journalctl -u wc-capacity.service -n 10

The report uses the earliest and latest available samples in the selected window. Check elapsed time. A moved OID changes filesystem allocation without increasing net bytes. Dropped and recreated objects may offset. Counter resets and service restarts break rate comparisons. A dead-row estimate is a diagnostic, never a byte count. Changes to files outside PostgreSQL, other clusters and filesystem accounting explain residuals. Concurrent migration, serving, receipt processing and normal imports can write the same tables. The workload labels assign physical ownership only. Compare historical binding counters, change-lane counters, rolling cursor, bundle sessions, feed activity and table writes together. Bundle sessions are point samples and can miss short runs. A positive remaining count with no historical progress can reflect prioritization of incoming changes.

The last result is withheld until three complete UTC days with all 24 hourly intervals, stable counters, no sampled character-bundle session, no active historical or rolling progress, rolling completion and no enabled historical backlog. It averages the latest seven qualifying days at most and removes changes in retained WAL and live spill files. Review for unobserved backfills and deployments. Blank runway for a non-growing filesystem means no finite exhaustion date inferred. For each retention cycle compare inserts and deletes, new allocation and reuse, job results and free-space changes. Do not reset statistics.

The first commissioning samples through 2026-12-13 15:00 UTC used the full source total as an upper bound for remaining. Later samples count enabled unfinished slices against need60, matching tools/rolling-binding-status.sql. Use differences of examined and bound for throughput. Changes, prior decisions and deleted rows can shorten a frozen range. Check pending change tickets separately.

Warnings enter the existing wc.alert_event outbox at 20 GiB root or 15 GiB volume. Critical levels are 16 and 10 GiB. The ingestion guards remain 12 and 5 GiB. Changes escalate promptly and unresolved alerts repeat after 12 hours. Missing mount is critical. Stale sampling over 90 minutes alerts when the checker is running. The checker cannot report its own complete outage. Check the systemd timer independently. At warning, check recent daily growth and active bulk imports. At critical, defer optional historical batches before starting more work. Preserve current submissions, the change lane, normal API schedules and retention. No automatic workload stops were added.

## Backup and restore

The installed [PC procedure](../../../tools/go-recovery/README.md) captures
the Go cluster with the PostgreSQL 17 Windows client, streamed WAL and
server-side zstd. Restoration, manifest checking and WAL parsing use
PostgreSQL 16 on isolated Linux. Enroll the PC once by inserting the
singleton default row in wc_capacity.backup_status. The capacity timer
alerts if no verified capture within 36 hours is recorded. This is distinct
from backup task exit status. A missed or failed run cannot advance the
server receipt. An error after successful restoration, including rotation,
can still cause a failed PC task with a valid server receipt.

The older tools/stream-live-backup.py targets the former host and a single stdout archive. It cannot verify this Go cluster. Do not count an image of root alone, an old seed manifest, or a schema-only export as a current backup. Current mapping is vol_pgdata, OID 5867957, /mnt/pgdata/pg16_tblspc. Resolve OIDs afresh on every backup.

For a physical backup use a PostgreSQL 16 pg_basebackup client on the existing authorized backup destination with enough space. Stream through the approved connection. Use a new empty protected directory, tar directory output, included streamed WAL, SHA-256 manifest and the normal spread checkpoint. Never stage the full cluster on either production disk. Example options for an already configured backup-side libpq connection to the Go primary follow.

    pg_basebackup -D "$NEW_EMPTY_BACKUP_DIR" -Ft -X stream -c spread --manifest-checksums=SHA256 --max-rate=30M

Before starting verify the remote endpoint, server version, free capacity, replica slots and tablespace inventory. Monitor primary WAL retention and abort the backup if it threatens normal intake. Archive the PG16 Debian configuration from /etc/postgresql/16/replica, systemd mount dependency, mount identity and tablespace inventory alongside the protected backup. Preserve spool data separately for replay. Store and verify SHA-256 for every archive and the backup_manifest at the destination. Require base.tar, pg_wal.tar and a separate <oid>.tar for every user tablespace, currently 5867957.tar. WAL archiving was off at inspection. This procedure provides a consistent backup, not continuous PITR.

On a separate recovery host, use fresh 0700 directories owned by postgres. Unpack base.tar into PGDATA, pg_wal.tar into PGDATA/pg_wal and each tablespace archive into its own directory on the recovery volume. Link PGDATA/pg_tblspc/<oid> to that directory. Run pg_verifybackup -m /protected/backup_manifest "$PGDATA" before changing tablespace_map. After verification, set the restored working copy's tablespace_map to the restored OID and absolute path for each entry. Never link a drill to production paths. Restore the matching external configuration with local recovery paths, no upstream connections, private sockets, no public listeners, no outgoing archive/restore hooks and no application workers. Check pg_tablespace_location, pg_relation_filepath, representative reads, index validity and the startup mount dependency. Record the backup ID and drill result.

restore-drill.sh exercises this layout on a disposable PG16 cluster with a private socket, a second filesystem and synthetic data. It requires root to create private directories and runs PostgreSQL as postgres. It prints its own temporary paths on success. Verify the test processes have exited and remove only those disposable paths. This is a procedure test and provides no evidence that production data was backed up.
