-- 3002: a null Armory login is a profile. It stays in the newest-N sample only
-- while the edition has fewer than N profiles, matching the legacy cutoff
-- (ORDER BY last_login_at DESC NULLS LAST OFFSET N-1). At N or more, a null
-- cutoff keeps only the non-null logins.

ALTER TABLE wc_serve.sample_seen ALTER COLUMN seen_at DROP NOT NULL;

DROP INDEX wc_serve.sample_seen_order;
CREATE INDEX sample_seen_order ON wc_serve.sample_seen (sample, edition, seen_at DESC NULLS LAST, key COLLATE "C" DESC);

-- 3001 used to index the legacy guild-count table. That table is retired;
-- wc.census_cnt_guild carries the statistic and Claude indexes it.
DO $$
BEGIN
    IF to_regclass('marketlens_import.census_guild_counts_members') IS NOT NULL THEN
        DROP INDEX marketlens_import.census_guild_counts_members;
    END IF;
    IF to_regclass('marketlens_import.census_guild_counts_realm') IS NOT NULL THEN
        DROP INDEX marketlens_import.census_guild_counts_realm;
    END IF;
END $$;

-- Profile talents and points as typed arrays (JSONB is for raw source
-- documents only). Moved here from an edit to 3001, which is already applied
-- on some databases. serve_class_race is registered disabled, so profile_seen
-- is empty wherever this runs; the defaults only satisfy NOT NULL.
ALTER TABLE wc_serve.profile_seen
    DROP COLUMN talents,
    DROP COLUMN points,
    ADD COLUMN talent_node   text[] NOT NULL DEFAULT '{}',
    ADD COLUMN talent_name   text[] NOT NULL DEFAULT '{}',
    ADD COLUMN talent_icon   text[] NOT NULL DEFAULT '{}',
    ADD COLUMN talent_branch text[] NOT NULL DEFAULT '{}',
    ADD COLUMN talent_rank   int[] NOT NULL DEFAULT '{}',
    ADD COLUMN talent_max    int[] NOT NULL DEFAULT '{}',
    ADD COLUMN point_tree    text[] NOT NULL DEFAULT '{}',
    ADD COLUMN point_spent   int[] NOT NULL DEFAULT '{}';
ALTER TABLE wc_serve.profile_seen
    ALTER COLUMN talent_node DROP DEFAULT, ALTER COLUMN talent_name DROP DEFAULT,
    ALTER COLUMN talent_icon DROP DEFAULT, ALTER COLUMN talent_branch DROP DEFAULT,
    ALTER COLUMN talent_rank DROP DEFAULT, ALTER COLUMN talent_max DROP DEFAULT,
    ALTER COLUMN point_tree DROP DEFAULT, ALTER COLUMN point_spent DROP DEFAULT;
