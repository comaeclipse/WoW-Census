-- 1013_maintenance: Claude's jobs run, and live's nightly retention (owner: Claude).
--
-- wc.job rows start disabled. The census window jobs and the health and
-- job-run housekeeping were inserted that way and never enabled: enable them.
--
-- Retention ports wowcensus-auction-retention (tools/auction-retention-pg.sql,
-- tools/data-retention-pg.sql) with the same rules:
--   local_auction_snapshots, history: every row for keep_days, then one row per
--     item per realm per UTC month (the latest), over the last ~2 months;
--   character_observations: rows older than 30 days;
--   character_pull_receipts: rows older than 30 days.
-- The Go jobs call one step per realm, each in its own transaction. They stay
-- disabled while live runs its own retention: on staging live's deletes arrive
-- through replication. Enable them at cutover.
--
-- Old daily sightings do not change the census (activity reads 16 days), so
-- retention deletes them with wc.retention set, and the legacy trigger skips
-- them instead of emitting every deleted character.

UPDATE wc.job SET enabled = true
 WHERE owner = 'claude'
   AND name IN ('census_seen_windows', 'census_realm_windows', 'home_activity_windows',
                'health_sample', 'job_run_retention');

INSERT INTO wc.job (name, area, owner, every, enabled) VALUES
    ('auction_retention', 'maintenance', 'claude', '1 day', false),
    ('data_retention', 'maintenance', 'claude', '1 day', false)
ON CONFLICT (name) DO NOTHING;

CREATE OR REPLACE FUNCTION wc.legacy_feed_rows() RETURNS trigger
LANGUAGE plpgsql SECURITY DEFINER SET search_path = pg_catalog, marketlens_import, wc AS $$
DECLARE r record;
BEGIN
    IF current_setting('wc.retention', true) = 'on' THEN
        RETURN NULL;
    END IF;
    IF TG_OP = 'INSERT' THEN
        FOR r IN EXECUTE wc.legacy_emit_sql('SELECT source_game, game, character_key FROM new_rows') LOOP
            PERFORM wc.feed_emit('legacy_character', r.edition, r.keys);
        END LOOP;
    ELSIF TG_OP = 'DELETE' THEN
        FOR r IN EXECUTE wc.legacy_emit_sql('SELECT source_game, game, character_key FROM old_rows') LOOP
            PERFORM wc.feed_emit('legacy_character', r.edition, r.keys);
        END LOOP;
    ELSE
        FOR r IN EXECUTE wc.legacy_emit_sql('SELECT source_game, game, character_key FROM (
              (SELECT * FROM new_rows EXCEPT ALL SELECT * FROM old_rows)
              UNION ALL
              (SELECT * FROM old_rows EXCEPT ALL SELECT * FROM new_rows)) changed') LOOP
            PERFORM wc.feed_emit('legacy_character', r.edition, r.keys);
        END LOOP;
    END IF;
    RETURN NULL;
END $$;

-- One realm of auction scans: keep the latest scan per item per UTC month
-- before the cutoff. Returns the rows removed.
CREATE OR REPLACE FUNCTION wc.auction_retention_step(p_source_game text, p_game text, p_keep_days int DEFAULT 7)
RETURNS bigint
LANGUAGE plpgsql SECURITY DEFINER SET search_path = pg_catalog, marketlens_import AS $$
DECLARE
    cutoff bigint := extract(epoch FROM now() - make_interval(days => p_keep_days))::bigint;
    lower_bound bigint := extract(epoch FROM date_trunc('month', (now() - make_interval(days => p_keep_days + 31)) AT TIME ZONE 'UTC') AT TIME ZONE 'UTC')::bigint;
    n bigint;
BEGIN
    DELETE FROM marketlens_import.local_auction_snapshots a
     USING (SELECT item_id, captured_at,
                   row_number() OVER (PARTITION BY item_id, date_trunc('month', to_timestamp(captured_at) AT TIME ZONE 'UTC')
                                      ORDER BY captured_at DESC) AS rn
              FROM marketlens_import.local_auction_snapshots
             WHERE source_game = p_source_game AND game = p_game AND captured_at >= lower_bound AND captured_at < cutoff) x
     WHERE x.rn > 1 AND a.source_game = p_source_game AND a.game = p_game
       AND a.item_id = x.item_id AND a.captured_at = x.captured_at;
    GET DIAGNOSTICS n = ROW_COUNT;
    RETURN n;
END $$;

-- One realm of price history (ts = unix day): the same monthly thinning.
CREATE OR REPLACE FUNCTION wc.history_retention_step(p_game text, p_keep_days int DEFAULT 7)
RETURNS bigint
LANGUAGE plpgsql SECURITY DEFINER SET search_path = pg_catalog, marketlens_import AS $$
DECLARE
    cutoff bigint := extract(epoch FROM now())::bigint / 86400 - p_keep_days;
    lower_day bigint := date_trunc('month', (now() - make_interval(days => p_keep_days + 31)) AT TIME ZONE 'UTC')::date - date '1970-01-01';
    n bigint;
BEGIN
    DELETE FROM marketlens_import.history h
     USING (SELECT id, ts, row_number() OVER (PARTITION BY id, date_trunc('month', date '1970-01-01' + ts::integer) ORDER BY ts DESC) rn
              FROM marketlens_import.history
             WHERE game = p_game AND ts >= lower_day AND ts < cutoff AND ts < 19000101) x
     WHERE x.rn > 1 AND h.game = p_game AND h.id = x.id AND h.ts = x.ts;
    GET DIAGNOSTICS n = ROW_COUNT;
    RETURN n;
END $$;

-- At most p_limit daily sightings older than 30 days, and upload receipts
-- older than 30 days. Returns the rows removed; the job repeats until 0.
CREATE OR REPLACE FUNCTION wc.observation_retention_step(p_limit int DEFAULT 50000)
RETURNS bigint
LANGUAGE plpgsql SECURITY DEFINER SET search_path = pg_catalog, marketlens_import AS $$
DECLARE
    today bigint := extract(epoch FROM now())::bigint / 86400;
    n bigint; m bigint;
BEGIN
    PERFORM set_config('wc.retention', 'on', true);
    DELETE FROM marketlens_import.character_observations o
     WHERE (o.game, o.source_game, o.character_key, o.day) IN (
        SELECT game, source_game, character_key, day FROM marketlens_import.character_observations
         WHERE day < today - 30 LIMIT p_limit);
    GET DIAGNOSTICS n = ROW_COUNT;
    DELETE FROM marketlens_import.character_pull_receipts r
     WHERE r.ctid = ANY (ARRAY(SELECT ctid FROM marketlens_import.character_pull_receipts
                                WHERE received_at < now() - interval '30 days' LIMIT p_limit));
    GET DIAGNOSTICS m = ROW_COUNT;
    PERFORM set_config('wc.retention', 'off', true);
    RETURN n + m;
END $$;

REVOKE ALL ON FUNCTION wc.auction_retention_step(text, text, int), wc.history_retention_step(text, int),
    wc.observation_retention_step(int) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION wc.auction_retention_step(text, text, int), wc.history_retention_step(text, int),
    wc.observation_retention_step(int) TO wc_maint, wc_worker;
