-- 4001_dungeon_owner: the dungeon consumers belong to Antigravity (1017 allows it).
UPDATE wc.feed_consumer SET owner = 'antigravity' WHERE name IN ('dungeon_combatlog', 'dungeon_run', 'dungeon_catalog');
