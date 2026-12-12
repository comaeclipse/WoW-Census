#!/usr/bin/env bash
set -euo pipefail
base=/var/lib/wowcensus-maintenance/architecture-recovery
echo 'd75a2f0197f6a310be6dca1b314eaea8bc6f5c0fa84f1c5a59cde67f2d25e506  /var/lib/wowcensus-maintenance/architecture-recovery/recovery-v3.tar.gz' | sha256sum -c -
test "$(sha256sum /srv/wowcensus/current/wowcensus | cut -d' ' -f1)" = "$(sha256sum "$base/testbins/wowcensus-v2" | cut -d' ' -f1)"
stamp=$(date -u +%Y%m%dT%H%M%SZ)
backup=$base/v3-$stamp
mkdir -p "$backup/bin"
tar -xzf "$base/recovery-v3.tar.gz" -C "$backup/bin"
previous=$(readlink -f /srv/wowcensus/current)
release=/srv/wowcensus/releases/$stamp-reliability-queue
mkdir "$release"
for entry in icons item-icons item-names public resources; do cp -al "$previous/$entry" "$release/$entry"; done
install -m 755 "$backup/bin/wowcensus-v3" "$release/wowcensus"
cp -p /srv/wcstaging/wcworker "$backup/wcworker"
printf '%s\n' "$previous" > "$backup/previous-release"
success=0
finish() {
 if test "$success" = 0; then
  install -o postgres -g postgres -m 755 "$backup/wcworker" /srv/wcstaging/wcworker
  ln -sfn "$previous" /srv/wowcensus/current
 fi
 systemctl start wcstaging-worker wowcensus
}
systemctl stop wcstaging-worker wowcensus
trap finish EXIT
install -o postgres -g postgres -m 755 "$backup/bin/wcworker-v3" /srv/wcstaging/wcworker
ln -s "$release" /srv/wowcensus/current.recovery
mv -Tf /srv/wowcensus/current.recovery /srv/wowcensus/current
systemctl start wcstaging-worker wowcensus
for attempt in {1..40}; do
 if curl -fsS -o /dev/null http://127.0.0.1:8090/ && curl -fsS -o /dev/null http://127.0.0.1:8094/metrics; then success=1;break;fi
 sleep 0.25
done
test "$success" = 1
trap - EXIT
printf 'Recovery v3 installed; rollback: %s; release: %s\n' "$backup" "$release"
