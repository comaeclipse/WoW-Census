-- Publish keyed talent/gear pages (step 5 of 2.2 rollout).
-- Refuses to publish unless initial bootstrap is complete and no bootstrap
-- cursor is active.
DO $$
BEGIN
    IF NOT EXISTS (SELECT 1 FROM wc.serve_pack_bootstrap WHERE name = 'initial') THEN
        RAISE EXCEPTION 'cannot publish: wc.serve_pack_bootstrap initial marker missing';
    END IF;
    IF EXISTS (SELECT 1 FROM wc.serve_pack_bootstrap_cursor) THEN
        RAISE EXCEPTION 'cannot publish: active bootstrap cursor(s) still present';
    END IF;
    IF NOT EXISTS (SELECT 1 FROM wc.serve_pack_state) THEN
        RAISE EXCEPTION 'cannot publish: wc.serve_pack_state is empty';
    END IF;
END $$;

INSERT INTO wc.serve_pack_bootstrap (name) VALUES ('published') ON CONFLICT DO NOTHING;

WITH pub AS (
    UPDATE wc.serve_pack_state
       SET published = true
     WHERE NOT published
    RETURNING 'skin:' || page || ':' || source_game AS k
)
SELECT wc.invalidate('page', coalesce(array_agg(k), '{}')) FROM pub;
