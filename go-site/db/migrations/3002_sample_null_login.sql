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
