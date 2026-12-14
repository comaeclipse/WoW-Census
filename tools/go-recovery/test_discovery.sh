#!/bin/bash
# Disposable PG16 fixture, separate from both the calculation and recovery copies.
set -euo pipefail
cd "$(dirname "$0")/../.."
set -eu
export PATH=/usr/lib/postgresql/16/bin:$PATH
tmp=$(mktemp -d /var/lib/postgresql/wc-discovery-test.XXXXXX)
chown postgres:postgres "$tmp"
pg(){ sudo -u postgres env PATH="$PATH" "$@"; }
pg initdb -D "$tmp/data" --auth-local=peer --auth-host=reject >/dev/null
pg pg_ctl -D "$tmp/data" -l "$tmp/db.log" -o "-c listen_addresses='' -k $tmp -p 55918" -w start
trap 'pg pg_ctl -D "$tmp/data" -w -m fast stop && [[ "$tmp" =~ ^/var/lib/postgresql/wc-discovery-test\.[a-zA-Z0-9]+$ ]] && test "$(realpath "$tmp")" = "$tmp" && rm -rf --one-file-system -- "$tmp"' EXIT
pg psql -h "$tmp" -p 55918 -X -f tools/go-recovery/test_discovery.sql
{
  sed -n '1,/^SET search_path/p' tools/go-recovery/discovery_fixture.sql
  sed -n '/^CREATE OR REPLACE FUNCTION home_observation_identity(/,/^\$\$;/p; /^CREATE OR REPLACE FUNCTION home_observation_epoch(/,/^\$\$;/p; /^CREATE OR REPLACE FUNCTION home_guild_member_keys(/,/^\$\$;/p' tools/home-observations-pg.sql
  sed '1,/^SET search_path/d' tools/go-recovery/discovery_fixture.sql
  sed '/^SELECT 1 .*current_setting/,/^FROM pg_control_system()/d; /^SELECT pg_read_file/d' tools/go-recovery/discovery.sql
} | pg psql -XqAt -h "$tmp" -p 55918 -v ON_ERROR_STOP=1 -v cutoff=1000 >"$tmp/results"
diff -u <(printf '%s\n' 'discovered|classic|1|1000' 'discovered|classic-progression|1|1000' 'discovered|forever|1|1000' 'discovered|retail|4|1000') "$tmp/results"
echo 'Discovery fixture passed'
