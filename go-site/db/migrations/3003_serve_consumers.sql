-- 3003: the serving consumers can run. Migration 1006 registered them
-- disabled so emits would not queue before their source reads existed.
-- wcworker run is given serve.Consumers.

UPDATE wc.feed_consumer SET enabled = true
WHERE name IN ('serve_armory_sample', 'serve_class_race');
