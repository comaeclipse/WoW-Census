#!/bin/bash
# db-trim-2: collapse old Retail AH scans to daily, drop daily sightings > 30 days, drop an unused index,
# compact the two trimmed tables, rebuild bloated indexes. Run as a job holding the data-refresh lock.
set -u
P="sudo -u postgres psql -X -v ON_ERROR_STOP=1 marketlens"
sizes() {
  $P -At -c "select relname||' '||pg_size_pretty(pg_total_relation_size(c.oid)) from pg_class c join pg_namespace n on n.oid=c.relnamespace
    where nspname='marketlens_import' and relname in ('local_auction_snapshots','character_observations','items','characters','history',
    'homepage_guild_observations','hourly_armory_queue','character_location_observations') order by 1"
  $P -At -c "select 'database '||pg_size_pretty(pg_database_size('marketlens'))"; df -h / | tail -1
}
echo "== before $(date -u +%T)"; sizes

echo "== 1. Retail auction scans older than 7 days: keep the last scan of each item per day"
$P <<'EOF'
SET search_path = marketlens_import, public;
SET session_replication_role = replica;
DO $$
DECLARE d bigint; cutoff bigint := extract(epoch from date_trunc('day', now() - interval '7 days'))::bigint / 86400; n bigint; total bigint := 0;
BEGIN
  FOR d IN SELECT DISTINCT captured_at / 86400 FROM local_auction_snapshots
           WHERE source_game = 'retail' AND captured_at < cutoff * 86400 ORDER BY 1 LOOP
    DELETE FROM local_auction_snapshots a
    USING (SELECT game, item_id, max(captured_at) m FROM local_auction_snapshots
           WHERE source_game = 'retail' AND captured_at >= d * 86400 AND captured_at < (d + 1) * 86400
           GROUP BY 1, 2) k
    WHERE a.source_game = 'retail' AND a.game = k.game AND a.item_id = k.item_id
      AND a.captured_at >= d * 86400 AND a.captured_at < k.m;
    GET DIAGNOSTICS n = ROW_COUNT; total := total + n;
    COMMIT;
  END LOOP;
  RAISE NOTICE 'retail auction rows deleted: %', total;
END $$;
EOF

echo "== 2. Daily sightings older than 30 days (census does not read them; the homepage uses 14 days)"
$P <<'EOF'
SET search_path = marketlens_import, public;
SET session_replication_role = replica;
DO $$
DECLARE d bigint; cutoff bigint := extract(epoch from now())::bigint / 86400 - 30; n bigint; total bigint := 0;
BEGIN
  FOR d IN SELECT DISTINCT day FROM character_observations WHERE day < cutoff ORDER BY 1 LOOP
    DELETE FROM character_observations WHERE day = d;
    GET DIAGNOSTICS n = ROW_COUNT; total := total + n;
    COMMIT;
  END LOOP;
  RAISE NOTICE 'daily sightings deleted: %', total;
END $$;
EOF

echo "== 3. Unused index"
for i in $(seq 1 20); do $P -c "SET lock_timeout='3s'" -c "DROP INDEX CONCURRENTLY IF EXISTS marketlens_import.idx_items_game_q_seq" && break; sleep 5; done

echo "== 4. Compact the trimmed tables (short exclusive lock each)"
for t in local_auction_snapshots character_observations; do
  for i in $(seq 1 30); do
    s=$(date +%s)
    if $P -c "SET lock_timeout='5s'" -c "VACUUM (FULL, ANALYZE) marketlens_import.$t"; then echo "$t compacted in $(( $(date +%s)-s ))s"; break; fi
    sleep 20
  done
done

echo "== 5. Rebuild bloated indexes without blocking reads or writes"
for ix in characters_pkey characters_guild_activity_lookup idx_characters_game_seen characters_character_key characters_source_name_lookup \
          history_pkey homepage_guild_observations_pkey hourly_armory_queue_due hourly_armory_queue_pkey \
          character_location_observations_pkey idx_character_location_observations_zone character_location_observations_key \
          idx_items_spd items_pkey idx_items_slug; do
  before=$($P -At -c "select pg_relation_size('marketlens_import.$ix')")
  ok=0
  for i in 1 2 3; do
    if $P -q -c "SET lock_timeout='10s'" -c "REINDEX INDEX CONCURRENTLY marketlens_import.$ix" 2>/tmp/reindex.err; then ok=1; break; fi
    cat /tmp/reindex.err | head -2
    $P -At -c "select 'drop leftover '||c.relname from pg_index x join pg_class c on c.oid=x.indexrelid join pg_namespace n on n.oid=c.relnamespace where nspname='marketlens_import' and not x.indisvalid and c.relname like '%ccnew%'"
    for bad in $($P -At -c "select c.relname from pg_index x join pg_class c on c.oid=x.indexrelid join pg_namespace n on n.oid=c.relnamespace where nspname='marketlens_import' and not x.indisvalid and c.relname like '%ccnew%'"); do
      $P -c "DROP INDEX CONCURRENTLY IF EXISTS marketlens_import.$bad"; done
    sleep 30
  done
  after=$($P -At -c "select pg_relation_size('marketlens_import.$ix')")
  echo "$ix ok=$ok $(( before/1048576 )) MB -> $(( after/1048576 )) MB"
done

echo "== after $(date -u +%T)"; sizes
$P -At -c "select 'invalid indexes left: '||count(*) from pg_index x join pg_class c on c.oid=x.indexrelid join pg_namespace n on n.oid=c.relnamespace where nspname='marketlens_import' and not x.indisvalid"
