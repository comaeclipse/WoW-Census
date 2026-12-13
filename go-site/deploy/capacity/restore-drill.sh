#!/bin/bash
# Synthetic PG16 source, private sockets only. Never targets the live cluster.
set -euo pipefail
export PATH=/usr/lib/postgresql/16/bin:/usr/bin:/bin
test "$(id -u)" = 0
mountpoint -q /mnt/pgdata
test "$(df -B1 --output=avail / | tail -1)" -gt $((20<<30))
test "$(df -B1 --output=avail /mnt/pgdata | tail -1)" -gt $((15<<30))
base=$(mktemp -d /var/tmp/wc-drill.XXXXXXXX)
vol=$(mktemp -d /mnt/pgdata/wc-drill.XXXXXXXX)
chown postgres:postgres "$base" "$vol"
exec sudo -u postgres env PATH="$PATH" bash -s -- "$base" "$vol" <<'DRILL'
set -euo pipefail
base=$1
vol=$2
umask 077
cd "$base"
export PGHOST="$base" PGPORT=59581 PGDATABASE=postgres PGUSER=postgres
trap 'for d in "$base/src" "$base/restored"; do if test -f "$d/postmaster.pid"; then pg_ctl -D "$d" -m fast -w stop; fi; done' EXIT
initdb -D "$base/src" --auth-local=peer --auth-host=reject --no-locale -E UTF8 >/dev/null
mkdir "$vol/source" "$vol/restored" "$base/restored"
opts="-c listen_addresses='' -k $base -p $PGPORT -c shared_buffers=16MB -c max_connections=12 -c archive_mode=off"
pg_ctl -D "$base/src" -l "$base/source.log" -o "$opts" -w start
psql -X -v ON_ERROR_STOP=1 <<SQL
CREATE TABLESPACE vol_pgdata LOCATION '$vol/source';
CREATE TABLE public.a(i int PRIMARY KEY);
INSERT INTO a VALUES (100);
CREATE TABLE public.b(i int, v text) TABLESPACE vol_pgdata;
CREATE UNIQUE INDEX b_idx ON b(i) TABLESPACE vol_pgdata;
INSERT INTO b SELECT i,repeat(md5(i::text),300) FROM generate_series(1,1234)i;
SQL
oid=$(psql -XAtc "select oid from pg_tablespace where spcname='vol_pgdata'")
pg_basebackup -Ft -D "$base/backup" -X stream -c fast --manifest-checksums=SHA256
pg_ctl -D "$base/src" -m fast -w stop
cd "$base/backup"
sha256sum base.tar "$oid.tar" pg_wal.tar backup_manifest > SHA256SUMS
sha256sum -c SHA256SUMS
tar -xf base.tar -C "$base/restored"
tar -xf "$oid.tar" -C "$vol/restored"
tar -xf pg_wal.tar -C "$base/restored/pg_wal"
chmod 700 "$base/restored" "$vol/restored"
ln -s "$vol/restored" "$base/restored/pg_tblspc/$oid"
pg_verifybackup -m "$base/backup/backup_manifest" "$base/restored"
# Only the isolated working copy may be remapped, after manifest verification.
printf '%s %s\n' "$oid" "$vol/restored" > "$base/restored/tablespace_map"
pg_ctl -D "$base/restored" -l "$base/restored.log" -o "$opts" -w start
test "$(psql -XAtc "select pg_tablespace_location(oid) from pg_tablespace where spcname='vol_pgdata'")" = "$vol/restored"
test "$(psql -XAtc "select (select sum(i) from a),count(*),sum(length(v)) from b")" = '100|1234|11846400'
psql -XAtc "select relname,pg_relation_filepath(oid) from pg_class where relname in ('a','b','b_idx')"
pg_ctl -D "$base/restored" -m fast -w stop
trap - EXIT
echo "Verified disposable drill $base $vol"
DRILL
