-- 3009_item_tally: item wearer totals change by each character's difference
-- (owner: Claude, in the serving range). Per-item counts by level, slot and name live here, so the
-- level range, the most common slot and the display name come from a few rows
-- per item instead of every wearer. Filled once from serve_item_applied.
CREATE TABLE IF NOT EXISTS wc.serve_item_tally (
    edition text NOT NULL,
    item_id integer NOT NULL,
    kind    text NOT NULL CHECK (kind IN ('level', 'slot', 'name')),
    label   text NOT NULL,
    quality smallint NOT NULL DEFAULT 0,
    n       integer NOT NULL,
    PRIMARY KEY (edition, item_id, kind, label)
);

INSERT INTO wc.serve_item_tally (edition, item_id, kind, label, quality, n)
SELECT edition, item_id, 'level', level::text, 0, count(*)::int
  FROM wc.serve_item_applied GROUP BY edition, item_id, level
UNION ALL
SELECT edition, item_id, 'slot', slot, 0, count(*)::int
  FROM wc.serve_item_applied WHERE slot <> '' GROUP BY edition, item_id, slot
UNION ALL
SELECT edition, item_id, 'name', name, min(quality), count(*)::int
  FROM wc.serve_item_applied WHERE name <> '' GROUP BY edition, item_id, name
ON CONFLICT DO NOTHING;

GRANT SELECT ON wc.serve_item_tally TO wc_web, wc_worker, wc_maint;
GRANT INSERT, UPDATE, DELETE ON wc.serve_item_tally TO wc_worker, wc_maint;
