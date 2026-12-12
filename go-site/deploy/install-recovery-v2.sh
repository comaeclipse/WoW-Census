#!/usr/bin/env bash
# Run under the shared data-refresh lock after fixture/concurrency tests pass.
set -euo pipefail
base=/var/lib/wowcensus-maintenance/architecture-recovery
echo '97163a027d64f77b88f70922c5df6d7106e3b24baaaab3eeb9af48574fde4a3b  /var/lib/wowcensus-maintenance/architecture-recovery/recovery-v2.tar.gz' | sha256sum -c -
echo 'a0155f19de05e785d82f64bec73d53befd421d95de50163bbf69ef2deb037bd0  /srv/wowcensus/current/wowcensus' | sha256sum -c -
echo '28c51049727424b0b2445081a702019899f96bd75526cb4694aba0f1da9f57ba  /srv/wcstaging/wcingest' | sha256sum -c -
echo '02b9f41afc57479c7cc9fac235b63b18ff70597f18612121154f7f0f7c4c6db6  /srv/wcstaging/wcworker' | sha256sum -c -
available=$(df --output=avail -B1 / | tail -n 1)
test "$available" -ge $((12*1024*1024*1024))
stamp=$(date -u +%Y%m%dT%H%M%SZ)
backup=$base/v2-$stamp
mkdir -p "$backup/bin"
tar -xzf "$base/recovery-v2.tar.gz" -C "$backup/bin"
chmod 755 "$backup/bin/"*
previous=$(readlink -f /srv/wowcensus/current)
release=/srv/wowcensus/releases/$stamp-reliability
mkdir "$release"
for entry in icons item-icons item-names public resources; do
 cp -al "$previous/$entry" "$release/$entry"
done
install -m 755 "$backup/bin/wowcensus-v2" "$release/wowcensus"
cp -p /srv/wcstaging/wcingest /srv/wcstaging/wcworker "$backup/"
printf '%s\n' "$previous" > "$backup/previous-release"
success=0
finish() {
 if test "$success" = 0; then
  install -m 755 "$backup/wcingest" /srv/wcstaging/wcingest
  install -m 755 "$backup/wcworker" /srv/wcstaging/wcworker
  ln -sfn "$previous" /srv/wowcensus/current
  sudo -u postgres psql -X -p 5433 -d marketlens -c "UPDATE wc.job SET area='ingest' WHERE area IN ('fetch','transport');"
 fi
 systemctl start wcstaging-worker wcingest wowcensus
}
systemctl stop wcingest wcstaging-worker wowcensus
trap finish EXIT
sudo -u postgres env WC_INGEST_TARGET=production WC_INGEST_DATABASE_URL='postgres:///marketlens?host=/var/run/postgresql&port=5433' "$backup/bin/wcingest-v2" migrate
install -o postgres -g postgres -m 755 "$backup/bin/wcingest-v2" /srv/wcstaging/wcingest
install -o postgres -g postgres -m 755 "$backup/bin/wcworker-v2" /srv/wcstaging/wcworker
for unit in wcingest wcstaging-worker wowcensus; do
 mkdir -p "/etc/systemd/system/$unit.service.d"
 target=/etc/systemd/system/$unit.service.d/architecture-recovery.conf
 if test -e "$target"; then cp -p "$target" "$backup/$unit-dropin.conf"; fi
 case "$unit" in
  wcingest) soft=384MiB; high=768M; hard=1024M; port=8093 ;;
  wcstaging-worker) soft=192MiB; high=256M; hard=512M; port=8094 ;;
  wowcensus) soft=384MiB; high=512M; hard=768M; port=8092 ;;
 esac
 printf '[Service]\nEnvironment=GOMEMLIMIT=%s\nEnvironment=WC_METRICS_ADDR=127.0.0.1:%s\nMemoryHigh=%s\nMemoryMax=%s\n' "$soft" "$port" "$high" "$hard" > "$target"
done
ln -s "$release" /srv/wowcensus/current.recovery
mv -Tf /srv/wowcensus/current.recovery /srv/wowcensus/current
systemctl daemon-reload
success=1
finish
trap - EXIT
for port in 8092 8093 8094; do
 for attempt in {1..20}; do
  if curl -fsS "http://127.0.0.1:$port/metrics"; then break; fi
  sleep 0.25
 done
done
printf '\nRecovery v2 installed. Previous binaries/config: %s; release: %s\n' "$backup" "$release"
