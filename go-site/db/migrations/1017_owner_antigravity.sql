-- 1017_owner_antigravity: Antigravity owns migrations 4000-4999 and the
-- dungeon/combat-log consumers (owner: Claude).
ALTER TABLE wc.feed_consumer DROP CONSTRAINT IF EXISTS feed_consumer_owner_check;
ALTER TABLE wc.feed_consumer ADD CONSTRAINT feed_consumer_owner_check CHECK (owner IN ('claude', 'codex', 'grok', 'antigravity'));
ALTER TABLE wc.job DROP CONSTRAINT IF EXISTS job_owner_check;
ALTER TABLE wc.job ADD CONSTRAINT job_owner_check CHECK (owner IN ('claude', 'codex', 'grok', 'antigravity'));
