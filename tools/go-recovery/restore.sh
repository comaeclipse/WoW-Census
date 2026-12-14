#!/bin/bash
# Run as root inside the dedicated WoWCensus-Recovery WSL2 distro.
set -euo pipefail
umask 077
export PATH=/usr/lib/postgresql/16/bin:/usr/sbin:/usr/bin:/sbin:/bin
scripts=$(realpath "$(dirname "$0")")
stamp=$1
[[ $stamp =~ ^[0-9]{8}T[0-9]{6}Z$ ]]
base=/mnt/c/WoWCensusBackups/Go16
src=$base/$stamp
pg=$src/pg
oid=5867957
system=7704766174289969549
test "$(head -1 "$src/source.txt" | tr -d '\r')" = "$system|16|f|$oid|/mnt/pgdata/pg16_tblspc"
test "$(id -u)" = 0
exec 9>/run/wc-restore.lock
flock -n 9
# Keep the read cache of this private drill within the PC memory budget.
if test -d /sys/fs/cgroup/memory; then
  group=/sys/fs/cgroup/memory/wc-drill
  mkdir -p "$group"
  echo 1610612736 >"$group/memory.limit_in_bytes"
else
  group=/sys/fs/cgroup/wc-drill
  mkdir -p "$group"
  test -e "$group/memory.max"
  echo 1610612736 >"$group/memory.max"
fi
echo $$ >"$group/cgroup.procs"
bash "$scripts/volume.sh" open
root=/mnt/wc-restore/$stamp
scratch=/var/lib/postgresql/wc-$stamp
if [[ $2 = discovery ]]; then
  test -s "$src/VERIFIED"
  test -s "$src/check.log"
  test "$#" = 3
  root=/mnt/wc-restore/discovery-$stamp
  scratch=/var/lib/postgresql/wc-discovery-$stamp
  test ! -e "$root"
  test ! -e "$scratch"
fi
data=$root/data
aspg() { sudo -u postgres env PATH="$PATH" "$@"; }
extract() {
  test ! -e "$2"
  install -d -o postgres -g postgres -m700 "$2"
  zstd -dc "$1" | aspg tar --no-same-owner -xf - -C "$2"
  sync -f "$2"
  df -h "$root"
}
if test "$2" = stage; then
  # pg_basebackup finishes all non-default tablespaces before the base tar.
  test -f "$pg/base.tar.zst"
  test ! -e "$root"
  install -d -o postgres -g postgres -m700 "$root"
  extract "$pg/$oid.tar.zst" "$root/vol"
  touch "$root/staged"
  exit 0
fi
[[ $2 = verify || $2 = discovery ]]
test -s "$src/SHA256SUMS"
if [[ $2 = verify ]]; then test ! -e "$src/VERIFIED"; fi
cd "$src"
if [[ $# = 3 ]]; then
  # backup.py has already read and checked every byte natively on Windows.
  [[ $3 =~ ^[a-f0-9]{64}$ ]]
  echo "$3  SHA256SUMS" | sha256sum --strict -c -
else
  tr -d '\r' <SHA256SUMS | sha256sum --strict -c -
fi
if [[ $2 = verify ]]; then
  tar tzf config.tgz >config-list.txt
  for f in postgresql.conf pg_hba.conf pg_ident.conf; do
    grep -qx "etc/postgresql/16/replica/$f" config-list.txt
  done
fi
if ! test -e "$root"; then
  install -d -o postgres -g postgres -m700 "$root"
  extract "$pg/$oid.tar.zst" "$root/vol"
  touch "$root/staged"
fi
test -f "$root/staged"
test ! -e "$scratch"
test ! -e "$data/postmaster.pid"
if ! test -f "$root/extracted"; then
  extract "$pg/base.tar.zst" "$data"
  test "$(cat "$data/PG_VERSION")" = 16
  grep -qx "$oid /mnt/pgdata/pg16_tblspc" "$data/tablespace_map"
  ln -s "$root/vol" "$data/pg_tblspc/$oid"
  touch "$root/extracted"
fi
test "$(LC_ALL=C pg_controldata "$data" | awk '/system identifier/{print $NF}')" = "$system"
test ! -e "$data/standby.signal"
test ! -e "$data/recovery.signal"
test ! -e "$root/started"
mkdir -m711 "$scratch"
mkdir -m711 "$scratch/lower" "$scratch/work"
install -d -m700 -o postgres -g postgres "$scratch/upper"
cp "$pg/backup_manifest" "$scratch/manifest"
chown postgres:postgres "$scratch/manifest"
end=$(python3 - "$scratch/manifest" "$oid" <<'PY'
import json, re, sys
doc=json.load(open(sys.argv[1]))
files=doc['Files']
assert any(f.get('Path','').startswith('pg_tblspc/'+sys.argv[2]+'/') for f in files)
assert all(f.get('Checksum-Algorithm')=='SHA256' for f in files if f['Size'])
r,=doc['WAL-Ranges']
assert re.fullmatch('[0-9A-F]+/[0-9A-F]+',r['End-LSN'])
print(r['End-LSN'])
PY
)
cd /
cleanup() {
  if test -e "$data/postmaster.pid"; then
    aspg pg_ctl -D "$data" -t 600 -m fast -w stop || return 1
  fi
  if mountpoint -q "$data/pg_wal"; then umount "$data/pg_wal" || return 1; fi
  if mountpoint -q "$scratch/lower"; then umount "$scratch/lower" || return 1; fi
}
trap cleanup EXIT
python3 "$scripts/wal_mount.py" "$pg/pg_wal.tar" "$scratch/lower" &
for i in $(seq 1 100); do mountpoint -q "$scratch/lower" && break; sleep 0.2; done
mountpoint -q "$scratch/lower"
mount -t overlay overlay -o "lowerdir=$scratch/lower,upperdir=$scratch/upper,workdir=$scratch/work" "$data/pg_wal"
aspg mkdir -p "$data/pg_wal/archive_status"
echo "Starting PostgreSQL 16 manifest and WAL checks at $(date -u +%FT%TZ)"
aspg pg_verifybackup -m "$scratch/manifest" "$data"
echo "Manifest and WAL checked through $end"
touch "$root/started"
printf "%s %s\n" "$oid" "$root/vol" >"$data/tablespace_map"
: >"$data/postgresql.auto.conf"
echo 'local all postgres peer' >"$data/pg_hba.conf"
: >"$data/pg_ident.conf"
cat >"$data/postgresql.conf" <<CONF
listen_addresses=''
unix_socket_directories='$root'
port=55917
shared_buffers='128MB'
max_connections=100
max_worker_processes=8
max_wal_senders=10
max_prepared_transactions=0
max_locks_per_transaction=256
max_logical_replication_workers=0
wal_level=logical
archive_mode=off
autovacuum=off
jit=off
default_transaction_read_only=on
max_parallel_workers_per_gather=0
CONF
chown postgres:postgres "$data"/{postgresql.conf,postgresql.auto.conf,pg_hba.conf,pg_ident.conf,tablespace_map}
aspg pg_ctl -D "$data" -l "$root/recovery.log" -t 14400 -w start
if [[ $2 = discovery ]]; then
  python3 "$scripts/snapshot_time.py" "$pg" >"$root/snapshot"
  chmod 644 "$root/snapshot"
  output="$base/discovery-$stamp.tsv"
  aspg psql -XqAt -h "$root" -p55917 -d marketlens -v ON_ERROR_STOP=1 \
    -v end="$end" -v vol="$root/vol" <"$scripts/discovery.sql" >"$output.partial"
  cleanup
  trap - EXIT
  LC_ALL=C pg_controldata "$data" | grep -E '^Database cluster state: +shut down$'
  mv -T "$output.partial" "$output"
  exit 0
fi
{
  grep -E 'LOG:  (completed backup recovery|consistent recovery state|redo done|database system is ready)' "$root/recovery.log" || :
  awk '/WARNING:  xlog min recovery/{n++} END{print "Visibility warning count to review", n+0}' "$root/recovery.log"
} >"$src/replay-evidence.txt"
check() {
  aspg psql -X -h "$root" -p55917 -d marketlens -v ON_ERROR_STOP=1 -v end="$end" -v vol="$root/vol" "$@"
}
check <"$scripts/check.sql" 2>&1 | tee "$src/check.log"
sed -n '/^WITH sample AS MATERIALIZED/,/FROM facts f LEFT JOIN/p' "$scripts/../rolling-binding-status.sql" >"$scratch/audit.sql"
result=$(check -At <"$scratch/audit.sql")
echo "$result" | tee -a "$src/check.log"
[[ $result =~ ^128\|128\|128\|[1-9][0-9]*$ ]]
check <<'SQL'
SET default_transaction_read_only=off;
SELECT format('DROP ROLE %I',rolname) FROM pg_roles WHERE rolname ~ '^wc_backup_[a-f0-9]{12}$' AND rolreplication \gexec
SQL
cleanup
trap - EXIT
LC_ALL=C pg_controldata "$data" | grep -E '^Database cluster state: +shut down$'
date -u +%FT%TZ >"$src/VERIFIED"
echo "Isolated restore passed for $stamp"
