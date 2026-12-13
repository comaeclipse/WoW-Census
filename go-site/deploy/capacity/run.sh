#!/bin/sh
set -eu
# Fixed-path directory metadata only. Drop privileges before connecting to PG.
export WC_LOG_BYTES="$(du -sxB1 /var/log 2>/dev/null | cut -f1)"
export WC_RECOVERY_BYTES="$(du -sxB1 /var/lib/wowcensus-maintenance 2>/dev/null | cut -f1)"
exec /usr/bin/setpriv --reuid=postgres --regid=postgres --init-groups /usr/bin/python3 -I /usr/local/lib/wc-capacity/sample.py "$@"
