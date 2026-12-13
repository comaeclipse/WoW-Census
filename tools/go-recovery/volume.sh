#!/bin/bash
# Private, compressed restore workspace. Only ciphertext is written on Z:.
set -euo pipefail
umask 077
root=/mnt/c/WoWCensusBackups/Go16
mkdir -p /mnt/wc-restore
case "${WC_RECOVERY_VOLUME:-local}" in
 local) share=/var/lib/wc-recovery; name=local-v2; size=32768; reserve=36 ;;
 encrypted-share)
  mkdir -p /mnt/wcz
  mountpoint -q /mnt/wcz || mount -t drvfs 'Z:' /mnt/wcz
  share=/mnt/wcz/WoWCensus-Go16; name=recovery-v1; size=20800; reserve=22 ;;
 *) exit 2 ;;
esac
vault=$share/$name.luks
key=$root/$name.key
dev=wc-recovery
mkdir -p "$share"
case "$1" in
 create)
  test ! -e "$vault" && test ! -e "$key" && test ! -e "/dev/mapper/$dev" || exit 1
  test "$(df -B1 --output=avail "$share" | tail -1)" -ge $((reserve<<30))
  test "$(df -B1 --output=avail "$root" | tail -1)" -ge $((12<<30))
  head -c 64 /dev/urandom >"$key"
  truncate -s "${size}M" "$vault"
  cryptsetup luksFormat --type luks2 -q --cipher aes-xts-plain64 --key-size 512 --pbkdf pbkdf2 --key-file "$key" "$vault"
  cryptsetup open --key-file "$key" "$vault" "$dev"
  mkfs.btrfs -K -d single -m single -L wc-restore "/dev/mapper/$dev"
  ;;
 open)
  cryptsetup isLuks "$vault"
  if ! test -e "/dev/mapper/$dev"; then
    cryptsetup open --key-file "$key" "$vault" "$dev"
  fi
  ;;
 close)
  if mountpoint -q /mnt/wc-restore; then
    umount /mnt/wc-restore
  fi
  cryptsetup close "$dev"
  exit 0
  ;;
 *) exit 2 ;;
esac
test "$(cryptsetup status "$dev" | awk '/loop:|loop backing/{print $NF}')" = "$vault"
if [[ $name = local-v2 ]] && ! mountpoint -q /mnt/wc-restore; then
  loop=$(cryptsetup status "$dev" | awk '/device:/{print $NF}')
  [[ $loop =~ ^/dev/loop[0-9]+$ ]]
  losetup --direct-io=on "$loop"
fi
mountpoint -q /mnt/wc-restore || mount -t btrfs -o noatime,compress-force=zstd:8,space_cache=v2 "/dev/mapper/$dev" /mnt/wc-restore
test "$(findmnt -no FSTYPE /mnt/wc-restore)" = btrfs
test "$(findmnt -no SOURCE /mnt/wc-restore)" = "/dev/mapper/$dev"
chmod 711 /mnt/wc-restore
df -h /mnt/wc-restore "$share" /mnt/c
