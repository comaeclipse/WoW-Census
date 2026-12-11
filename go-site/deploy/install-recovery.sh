#!/usr/bin/env bash
set -euo pipefail
stamp=$(date -u +%Y%m%dT%H%M%SZ)
backup=/var/lib/wowcensus-maintenance/recovery-$stamp
mkdir -p "$backup"
cp -p /srv/wcstaging/wcingest /srv/wcstaging/wcworker "$backup/"
chmod 755 /srv/wcstaging/{wcingest,wcworker}.recovery
systemctl stop wcingest wcstaging-worker
trap 'systemctl start wcstaging-worker wcingest' EXIT
sudo -u postgres env WC_INGEST_TARGET=production WC_INGEST_DATABASE_URL='postgres:///marketlens?host=/var/run/postgresql&port=5433' /srv/wcstaging/wcingest.recovery migrate
install -o postgres -g postgres -m 755 /srv/wcstaging/wcingest.recovery /srv/wcstaging/wcingest
install -o postgres -g postgres -m 755 /srv/wcstaging/wcworker.recovery /srv/wcstaging/wcworker
systemctl start wcstaging-worker wcingest
trap - EXIT
sudo -u postgres psql -X -p 5433 -d marketlens -At -c "SELECT count(*) FROM pg_trigger WHERE tgname LIKE 'census_dirty_%'; SELECT count(*) FROM pg_trigger WHERE tgname LIKE 'wc_feed_%';"
printf 'Recovery installed; previous binaries: %s\n' "$backup"
