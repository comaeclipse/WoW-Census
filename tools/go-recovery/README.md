# Go PG16 recovery on the operator PC

The separate [daily discovery task](DISCOVERY.md) consumes an already
verified generation on this PC. It never changes archive contents,
verification receipts or backup retention.

Use only with the Go cluster on 107.170.47.7, PostgreSQL 16 port 5433,
system identifier 7704766174289969549. The historical cluster name
is replica. The source must be writable. A physical generation covers
the whole cluster, including marketlens, goatcounter, global roles,
vol_pgdata OID 5867957 and the WAL needed for consistency. This is a
point-in-time copy through the backup end, without ongoing WAL shipping.

## Schedule and alerts

* Windows Task Scheduler runs **WoWCensus Go PG16 verified backup** daily
  at 02:15 PC time under the signed-in operator. Start when available is
  enabled. The operator session, existing authenticated wowcensus-mcp
  daemon and PostgreSQL forward must be available. The scheduled task
  references this checkout. Keep the reviewed files in place.
* Inspect Get-ScheduledTaskInfo and C:\WoWCensusBackups\Go16\scheduled.log,
  FAILED, LATEST, and the named generation. The same directory is restricted
  to the operator and SYSTEM. Protect the PC as production. Raw archives
  contain private data and secrets. Never commit them or transfer them
  to an unencrypted share.
* A failed attempt records FAILED and tries to write a short wc.alert_event.
  The Go capacity timer checks the last restored capture age every five
  minutes. It alerts after 36 hours, even if the PC never runs. The
  verification receipt stores generation, UTC times and SHA-256 of the
  checksum file. It contains no database contents. Check the timer and
  alert delivery independently. The PC also has an 08:30 freshness check.
* Run python -E -s -u tools/go-recovery/backup.py manually only if idle.
  One lock covers capture, restore and rotation. Initial reserve is 28 GiB
  on C. During transfer require 6 GiB locally and 16/10 GiB on the server.
  The temporary login expires after five hours. Check for a leftover
  wc_backup_ role and active replication sessions after a PC interruption.
  Do not remove any in-use role or slot. The temporary slot normally ends
  with the WAL sender. The backup uses a spread checkpoint, low scheduling
  priority, server zstd level 1 and 24 MiB/s limit on base data. Streamed
  WAL is additional. Never relax normal ingestion and disk guards.
* Rotate only previously enrolled, complete, verified Go PC generations
  after a newer verified restore. Keep two when at least 32 GiB remains
  before rotation, otherwise one. Retain verification logs. Incomplete,
  unrecognized, manually pinned (managed marker removed) and unrelated
  backups are never rotated. Insufficient capacity fails closed. Review
  partial generations separately. This policy does not change any source
  data retention.

## Local verification

The installed PostgreSQL 17 Windows client captures server-generated
PG16 tar archives using the existing loopback forward. Configuration is
collected separately from /etc/postgresql/16/replica, /etc/fstab and the
PG16 systemd overrides. Check all include paths again after changes.
Use PostgreSQL 16 Linux binaries for physical verification and recovery.
The isolated WSL2 WoWCensus-Recovery distro uses Ubuntu 24.04 with
postgresql-16, zstd, python3-fusepy, fuse, cryptsetup and btrfs-progs.
The restore scratch volume is an encrypted compressed file inside that
distro on C. The local-v2.key stays in the protected PC directory.
It unlocks disposable scratch only. The original tar generation can
be recovered independently of WSL, the key and the share.

For a fresh PC, establish equivalent directory ACLs, verified binaries,
daemon and private WSL distro first. Use bash volume.sh create once as
root in that distro and run install.ps1 once on Windows. Use open to
reuse the volume. The optional encrypted-share setting is for a separately
approved scratch volume only. Never reuse a partially extracted path.
To finish a completed capture that has no prior drill, use backup.py
--verify followed by its UTC generation ID. Failure preserves the
archives and partial scratch for diagnosis. Stop any remaining private
server, check mount paths and use fresh scratch before retrying.

The PC runner checks each SHA-256 natively before passing the digest of
SHA256SUMS to WSL. Direct two-argument restore.sh runs check all six files
inside Linux. The private drill cgroup limits memory including file cache
to 1.5 GiB. Direct I/O on the backing loop device avoids double caching.
Check the per-generation capture.log for native client errors.
The drill checks SHA256SUMS, configuration inventory, cluster identifier,
the manifest, tablespace map and WAL range. It uses read-only WAL tar
access beneath a private writable overlay. Startup fsync can copy the
whole WAL to that overlay on the local WSL disk. Allow that much free
space plus 6 GiB after capture, and account for scratch image growth.
The runner checks this reserve before starting the drill. It rewrites only the scratch
map and scratch configuration, listens on a private Unix socket only,
checks representative primary keys, statistical bounds and 128 identity
owners, then stops cleanly. For marketlens visibility maps reported during
replay, the private copy checks visible and frozen tuples via pg_visibility
in a rolled-back diagnostic transaction. Review any warnings, missing
relations or failed checks before retrying. VERIFIED follows clean shutdown.
The test cluster is disposable. Never use the scratch directory as a
running service. Native PostgreSQL page checksums were off at enrollment.
Archive and manifest SHA-256 checks do not detect pre-existing logical
corruption.

## Recovery without the PC harness

1. Keep a read-only copy of the generation. Confirm its checksum-file
   digest against the independent receipt when available. Check every file
   with sha256sum after removing Windows carriage returns from SHA256SUMS.
   Confirm source.txt, PG16 architecture, locale, extensions, mount capacity
   and WAL timeline. Allow space for uncompressed data and WAL.
2. On an isolated compatible Linux host, prepare empty 0700 PGDATA and
   tablespace directories owned by postgres. As postgres extract base.tar.zst
   into PGDATA, 5867957.tar.zst into the separate tablespace directory and
   pg_wal.tar into PGDATA/pg_wal. Create PGDATA/pg_tblspc/5867957 as a
   symlink to that absolute tablespace destination. Require the original
   tablespace_map during verification. Run PG16 pg_verifybackup -m with
   the generation's pg/backup_manifest and PGDATA. Do not skip WAL parsing.
3. After success, change the working tablespace_map to the new absolute
   path. Use the private configuration and socket restrictions in restore.sh.
   Inspect config.tgz separately. Never restore the original fstab, secrets,
   service overrides, replication, network or archive settings blindly.
   Start with pg_ctl and wait for WAL recovery. Confirm cluster ID, replay
   end, location, representative contents and identity ownership using
   check.sql and tools/rolling-binding-status.sql. Remove only the restored
   temporary capture role. Stop cleanly before any relocation.
4. For disaster recovery, explicitly fence the old writer and reconcile
   later inputs against durable receipts before accepting traffic. Restore
   reviewed TLS, authentication, external configuration, mount dependency,
   service and admission settings. Verify the tablespace mount before
   PostgreSQL starts. Keep applications and schedulers disconnected until
   the recovered database and outstanding ingestion state are accepted.
   This drill never promotes, redirects or overwrites a production service.
