-- Server health samples: free disk and PostgreSQL's cumulative counters every 5 minutes
-- (wowcensus-health-sample.timer). server_health_daily turns them into per-day figures, the
-- numbers a stability change is judged by.
SET search_path = marketlens_import;

CREATE TABLE IF NOT EXISTS server_health_samples (
  sampled_at timestamptz PRIMARY KEY DEFAULT now(),
  free_mb bigint NOT NULL,
  exec_ms double precision NOT NULL,     -- pg_stat_statements total_exec_time, all statements
  temp_bytes bigint NOT NULL,            -- pg_stat_database temp_bytes (marketlens)
  blks_read bigint NOT NULL,
  blks_hit bigint NOT NULL,
  stats_reset timestamptz                -- counters restart when this changes
);

CREATE OR REPLACE VIEW server_health_daily AS
WITH d AS (
  SELECT sampled_at, free_mb, stats_reset,
    exec_ms - lag(exec_ms) OVER w AS exec_ms,
    temp_bytes - lag(temp_bytes) OVER w AS temp_bytes,
    blks_read - lag(blks_read) OVER w AS blks_read,
    blks_hit - lag(blks_hit) OVER w AS blks_hit,
    stats_reset IS DISTINCT FROM lag(stats_reset) OVER w AS reset
  FROM server_health_samples WINDOW w AS (ORDER BY sampled_at)
)
SELECT (sampled_at AT TIME ZONE 'UTC')::date AS day,
  count(*) AS samples,
  round((sum(exec_ms) FILTER (WHERE NOT reset AND exec_ms >= 0) / 3600000.0)::numeric, 1) AS query_hours,
  round(sum(temp_bytes) FILTER (WHERE NOT reset AND temp_bytes >= 0) / 1e9, 1) AS temp_gb,
  round(sum(blks_read) FILTER (WHERE NOT reset AND blks_read >= 0) * 8192 / 1e9, 1) AS read_gb,
  round(100.0 * sum(blks_hit) FILTER (WHERE NOT reset AND blks_hit >= 0)
    / nullif(sum(blks_hit + blks_read) FILTER (WHERE NOT reset AND blks_read >= 0 AND blks_hit >= 0), 0), 1) AS hit_pct,
  min(free_mb) AS min_free_mb
FROM d GROUP BY 1 ORDER BY 1;

DO $$ BEGIN
  IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'wowcensus') THEN
    ALTER TABLE server_health_samples OWNER TO wowcensus;
    ALTER VIEW server_health_daily OWNER TO wowcensus;
  END IF;
END $$;
