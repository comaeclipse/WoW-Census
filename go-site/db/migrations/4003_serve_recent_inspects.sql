-- 4003: cache recent distinct inspected player counts in wc.serve_source_fresh
-- so combos pages do not scan character_inspects on uncached requests.

ALTER TABLE wc.serve_source_fresh
    ADD COLUMN IF NOT EXISTS recent_inspects bigint;
