#!/bin/bash
# Remove only a verified disposable drill. Never remove the capture.
set -euo pipefail
cd "$(dirname "$0")"
[[ $1 =~ ^[0-9]{8}T[0-9]{6}Z$ ]]
exec 9>/run/wc-restore.lock
flock -n 9
bash volume.sh open
src=/mnt/c/WoWCensusBackups/Go16/$1
test -s "$src/VERIFIED"
test "$(cat "$src/managed")" = "7704766174289969549 $1"
test -s "$src/pg/backup_manifest"
test -s "$src/pg/5867957.tar.zst"
test -s "$src/pg/base.tar.zst"
test -s "$src/pg/pg_wal.tar"
root=/mnt/wc-restore/$1
scratch=/var/lib/postgresql/wc-$1
if [[ ${2:-} = discovery ]]; then
  root=/mnt/wc-restore/discovery-$1
  scratch=/var/lib/postgresql/wc-discovery-$1
elif [[ $# != 1 ]]; then
  exit 2
fi
test "$(realpath "$root")" = "$root"
test "$(realpath "$scratch")" = "$scratch"
test -f "$root/started"
test ! -e "$root/data/postmaster.pid"
test -z "$(findmnt -rn -o TARGET | grep -E "^($root|$scratch)/" || true)"
LC_ALL=C /usr/lib/postgresql/16/bin/pg_controldata "$root/data" | grep -E '^Database cluster state: +shut down$'
cmp "$src/pg/backup_manifest" "$scratch/manifest"
rm -rf --one-file-system -- "$root" "$scratch"
sync -f /mnt/wc-restore
bash volume.sh close
