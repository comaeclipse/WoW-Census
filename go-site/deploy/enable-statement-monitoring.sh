#!/usr/bin/env bash
# Run under the shared data-refresh maintenance lock. No statistics reset.
set -euo pipefail
port=5433
cluster=postgresql@16-replica
config=/etc/postgresql/16/replica/conf.d/90-statement-monitoring.conf
test -f /usr/lib/postgresql/16/lib/pg_stat_statements.so
test "$(sudo -u postgres psql -XAt -p "$port" -d marketlens -c 'SELECT count(*) FROM pg_subscription')" = 0
mkdir -p /var/lib/wowcensus-maintenance
stamp=$(date -u +%Y%m%dT%H%M%SZ)
backup=/var/lib/wowcensus-maintenance/statement-monitoring-$stamp
mkdir -p "$backup"
sudo -u postgres psql -X -p "$port" -d marketlens -c "SELECT now(),pg_current_wal_lsn(),temp_bytes,blks_read,blks_hit FROM pg_stat_database WHERE datname=current_database()" > "$backup/before.txt"
if test -e "$config"; then cp -p "$config" "$backup/previous.conf"; fi
preload=$(sudo -u postgres psql -XAt -p "$port" -d marketlens -c 'SHOW shared_preload_libraries')
case ",$preload," in *,pg_stat_statements,*) ;; *) preload="${preload:+$preload,}pg_stat_statements" ;; esac
# Values originate from PostgreSQL configuration, never from request data.
printf "shared_preload_libraries = '%s'\npg_stat_statements.track = 'all'\npg_stat_statements.max = 5000\ntrack_io_timing = on\nlog_lock_waits = on\ndeadlock_timeout = '200ms'\nlog_temp_files = '64MB'\n" "$preload" > "$backup/new.conf"
services=(wcingest wcstaging-worker wowcensus)
active=()
for unit in "${services[@]}"; do
 if systemctl is-active --quiet "$unit"; then active+=("$unit"); fi
done
restore_services() { for unit in "${active[@]}"; do systemctl start "$unit"; done; }
trap restore_services EXIT
systemctl stop "${active[@]}"
install -m 644 "$backup/new.conf" "$config"
if ! systemctl restart "$cluster" || ! pg_isready -p "$port"; then
 if test -e "$backup/previous.conf"; then cp -p "$backup/previous.conf" "$config"; else rm -f "$config"; fi
 systemctl restart "$cluster"
 exit 1
fi
sudo -u postgres psql -v ON_ERROR_STOP=1 -X -p "$port" -d marketlens -c "SELECT count(*) FROM public.pg_stat_statements; SHOW track_io_timing; SHOW log_lock_waits;"
restore_services
trap - EXIT
printf 'Monitoring enabled; rollback evidence: %s\n' "$backup"
