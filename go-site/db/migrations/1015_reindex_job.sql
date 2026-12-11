-- 1015_reindex_job: rebuild churned wc indexes (owner: Claude).
-- Counter indexes that include n (census_cnt_guild_members/_realm,
-- census_cnt_guild_scope_members) take a new entry on every count change, and
-- staging measured them at five times their rebuilt size. The weekly
-- wc_reindex job rebuilds, online, every index of a wc table whose index is
-- more than twice the size a fresh build gives (estimated by the planner's
-- tuple count), so normal weeks touch only the churned ones.
INSERT INTO wc.job (name, area, owner, every, enabled)
VALUES ('wc_reindex', 'maintenance', 'claude', '7 days', true)
ON CONFLICT (name) DO NOTHING;
