-- Publish keyed talent/gear pages (step 5 of 2.2 rollout).
-- Refuses to publish unless initial bootstrap is complete, no bootstrap cursor
-- is active, and every edition with current pack input has both talents and
-- gear rows in wc.serve_pack_state.
DO $$
DECLARE missing text;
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
    SELECT string_agg(e.edition, ', ' ORDER BY e.edition) INTO missing
      FROM (
          SELECT edition FROM wc_serve.profile_seen
          UNION SELECT edition FROM wc.serve_item_applied
          UNION SELECT source_game FROM marketlens_import.character_armory_builds
          UNION SELECT source_game FROM marketlens_import.character_inspects
          UNION SELECT 'forever' WHERE EXISTS (SELECT 1 FROM marketlens_import.forever_armory_profiles)
      ) e
     WHERE (SELECT count(*) FROM wc.serve_pack_state s WHERE s.source_game = e.edition) < 2;
    IF missing IS NOT NULL THEN
        RAISE EXCEPTION 'cannot publish: missing wc.serve_pack_state for edition(s): %', missing;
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
