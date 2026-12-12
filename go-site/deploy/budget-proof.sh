#!/bin/bash
# Production proof: budget slots hold across processes (run as postgres via the MCP).
cd "$(dirname "$0")"
# Read KEY=value lines literally: the URL contains '&', which bash would run as a command separator.
while IFS= read -r line; do case "$line" in [A-Z]*=*) export "$line";; esac; done < /srv/wcstaging/env
echo "budget: slots=${WC_HEAVY_SLOTS:-2 (default)} temp=${WC_TEMP_BUDGET_GIB:-4 (default)} GiB"
W=./wchold
log(){ echo "$(date -u +%T) $*"; }
locks(){ psql -XAt -p 5433 -d marketlens -c "select l.objid, a.application_name, a.usename, a.pid, l.granted from pg_locks l join pg_stat_activity a using(pid) where l.locktype='advisory' and l.classid=30563 order by l.objid" | sed 's/^/    /'; }
( while :; do psql -XAt -p 5433 -d marketlens -c "select now()::time(0), coalesce(sum(size),0) from pg_tablespace t, lateral pg_ls_tmpdir(t.oid) where t.spcname<>'pg_global'" ; sleep 2; done > temp-samples.txt 2>&1 ) & sampler=$!
log "start"; locks
$W -wait 3m -- sleep 120 & h1=$!
$W -wait 3m -- sleep 120 & h2=$!
for i in $(seq 1 30); do n=$(psql -XAt -p 5433 -d marketlens -c "select count(*) from pg_locks l join pg_stat_activity a using(pid) where l.locktype='advisory' and l.classid=30563 and l.objid<1000 and a.application_name='wc-budget' and l.granted"); [ "$n" -ge 2 ] && break; sleep 2; done
log "both slots taken"; locks
$W -wait 0 -- true; log "third one-off heavy: exit $?"
log "worker heavy jobs meanwhile:"; sleep 60; psql -XAt -p 5433 -d marketlens -c "select job, started_at::time(0), left(error,90) from wc.job_run where started_at > now() - interval '62 seconds' and error like 'deferred%' order by started_at" | sed 's/^/    /'
$W -bootstrap -wait 0 -- true; log "bootstrap while slots busy: exit $?"
wait $h1; log "hold 1 exit $?"; wait $h2; log "hold 2 exit $?"
locks
$W -bootstrap -wait 3m -- sleep 45 & b1=$!
sleep 6; log "bootstrap held"; locks
$W -bootstrap -wait 0 -- true; log "second bootstrap: exit $?"
$W -wait 0 -- true; log "heavy alongside the bootstrap (1 slot left): exit $?"
wait $b1; log "bootstrap exit $?"
kill $sampler; log "done"; locks
