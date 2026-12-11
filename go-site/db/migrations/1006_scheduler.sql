-- 1006_scheduler: scheduler support, serving consumers, census totals (owner: Claude).

-- wcingest runs the scheduler for area 'ingest' (internal/worker/sched); it
-- leases and finishes its own jobs.
GRANT UPDATE ON wc.job TO wc_ingest;
GRANT INSERT ON wc.job_run TO wc_ingest;
CREATE INDEX IF NOT EXISTS job_area_due ON wc.job (area, next_run) WHERE enabled;
CREATE INDEX IF NOT EXISTS job_run_started ON wc.job_run (started_at);

-- Grok's serving consumers (COORDINATION.md 2026-12-10). Registered disabled:
-- feed_emit skips disabled consumers, so nothing queues (and ingest
-- backpressure is not tripped) until their source reads exist and the worker
-- runs them. Enable with UPDATE wc.feed_consumer SET enabled = true.
INSERT INTO wc.feed_consumer (name, owner, kinds, enabled) VALUES
    ('serve_armory_sample', 'grok', '{armory_profile}', false),
    ('serve_class_race', 'grok', '{inspect,armory_profile}', false)
ON CONFLICT (name) DO NOTHING;

-- Guild directory: largest guilds of an edition, by index.
CREATE INDEX IF NOT EXISTS census_cnt_guild_members ON wc.census_cnt_guild (edition, n DESC, cgame, guild);
CREATE INDEX IF NOT EXISTS census_cnt_guild_realm ON wc.census_cnt_guild (edition, cgame, n DESC, guild);

-- Per-edition census totals for page headers (guild count, guilded and
-- surveyed characters), kept by row triggers on the counters, so a header is
-- one row read. updated_at moves with any change.
CREATE TABLE wc.census_edition_totals (
    edition    text PRIMARY KEY,
    guilds     bigint NOT NULL DEFAULT 0,
    guilded    bigint NOT NULL DEFAULT 0,
    surveyed   bigint NOT NULL DEFAULT 0,
    updated_at timestamptz NOT NULL DEFAULT now()
);

CREATE OR REPLACE FUNCTION wc.census_totals_guild() RETURNS trigger
LANGUAGE plpgsql SECURITY DEFINER SET search_path = pg_catalog, wc AS $$
DECLARE e text; dg bigint; dn bigint;
BEGIN
    IF TG_OP = 'INSERT' THEN e := NEW.edition; dg := 1; dn := NEW.n;
    ELSIF TG_OP = 'DELETE' THEN e := OLD.edition; dg := -1; dn := -OLD.n;
    ELSE e := NEW.edition; dg := 0; dn := NEW.n - OLD.n;
    END IF;
    INSERT INTO wc.census_edition_totals AS t (edition, guilds, guilded) VALUES (e, dg, dn)
    ON CONFLICT (edition) DO UPDATE SET guilds = t.guilds + dg, guilded = t.guilded + dn, updated_at = now();
    RETURN NULL;
END $$;

CREATE OR REPLACE FUNCTION wc.census_totals_combo() RETURNS trigger
LANGUAGE plpgsql SECURITY DEFINER SET search_path = pg_catalog, wc AS $$
DECLARE e text; dn bigint;
BEGIN
    IF TG_OP = 'INSERT' THEN e := NEW.edition; dn := NEW.n;
    ELSIF TG_OP = 'DELETE' THEN e := OLD.edition; dn := -OLD.n;
    ELSE e := NEW.edition; dn := NEW.n - OLD.n;
    END IF;
    INSERT INTO wc.census_edition_totals AS t (edition, surveyed) VALUES (e, dn)
    ON CONFLICT (edition) DO UPDATE SET surveyed = t.surveyed + dn, updated_at = now();
    RETURN NULL;
END $$;

CREATE TRIGGER census_totals AFTER INSERT OR UPDATE OF n OR DELETE ON wc.census_cnt_guild
    FOR EACH ROW EXECUTE FUNCTION wc.census_totals_guild();
CREATE TRIGGER census_totals AFTER INSERT OR UPDATE OF n OR DELETE ON wc.census_cnt_combo
    FOR EACH ROW EXECUTE FUNCTION wc.census_totals_combo();

INSERT INTO wc.census_edition_totals (edition, guilds, guilded, surveyed)
SELECT edition, sum(g), sum(gn), sum(s) FROM (
    SELECT edition, count(*) g, sum(n) gn, 0 s FROM wc.census_cnt_guild GROUP BY 1
    UNION ALL SELECT edition, 0, 0, sum(n) FROM wc.census_cnt_combo GROUP BY 1) x
GROUP BY 1
ON CONFLICT (edition) DO NOTHING;

GRANT SELECT ON wc.census_edition_totals TO wc_web, wc_ingest;

-- Server health, one row per sample (wcworker job 'health_sample'), typed.
CREATE TABLE wc.server_health_sample (
    sampled_at  timestamptz NOT NULL DEFAULT now() PRIMARY KEY,
    free_mb     bigint NOT NULL,
    exec_ms     double precision,
    temp_bytes  bigint NOT NULL,
    blks_read   bigint NOT NULL,
    blks_hit    bigint NOT NULL,
    wal_bytes   numeric,
    feed_pending bigint NOT NULL,
    feed_oldest_s double precision,
    stats_reset timestamptz
);
GRANT SELECT ON wc.server_health_sample TO wc_web;
GRANT pg_read_all_stats TO wc_maint;

-- Built-in jobs (disabled until a deployment enables them).
INSERT INTO wc.job (name, area, owner, every) VALUES
    ('health_sample', 'maintenance', 'claude', '5 minutes'),
    ('job_run_retention', 'maintenance', 'claude', '1 day')
ON CONFLICT (name) DO NOTHING;
