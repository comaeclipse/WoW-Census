#!/usr/bin/env bash
set -euo pipefail
base=/var/lib/wowcensus-maintenance/architecture-recovery
echo '5f3bf04d25555e96094d619e5cd130bbcf96f4e415afbed7ed5a68f13983a16c  /var/lib/wowcensus-maintenance/architecture-recovery/recovery-v4.tar.gz' | sha256sum -c -
test "$(sha256sum /srv/wcstaging/wcingest | cut -d' ' -f1)" = "$(sha256sum "$base/testbins/wcingest-v2" | cut -d' ' -f1)"
stamp=$(date -u +%Y%m%dT%H%M%SZ)
backup=$base/v4-$stamp
mkdir -p "$backup/bin"
tar -xzf "$base/recovery-v4.tar.gz" -C "$backup/bin"
cp -p /srv/wcstaging/wcingest "$backup/wcingest"
pid=$(systemctl show wcingest -p MainPID --value)
owner="$(hostname):$pid"
systemctl stop wcingest
trap 'systemctl start wcingest' EXIT
install -o postgres -g postgres -m 755 "$backup/bin/wcingest-v4" /srv/wcstaging/wcingest
sudo -u postgres psql -v ON_ERROR_STOP=1 -v owner="$owner" -X -p 5433 -d marketlens <<'SQL'
UPDATE wc.job SET lease_owner=NULL,lease_until=NULL,next_run=now() WHERE lease_owner=:'owner';
UPDATE wc.job SET next_run=now() WHERE name IN ('ingest_submissions','companion_pull') AND lease_owner IS NULL;
SQL
systemctl start wcingest
trap - EXIT
printf 'Producer/import collision fix installed; rollback: %s\n' "$backup/wcingest"
