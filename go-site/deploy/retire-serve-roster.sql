-- Retire legacy serve_guild_roster_active after 3014 bootstrap completes and
-- production parity is verified.
DO $$
BEGIN
    IF NOT EXISTS (SELECT 1 FROM wc.serve_roster_bootstrap WHERE name = 'initial') THEN
        RAISE EXCEPTION 'cannot retire serve_guild_roster_active: wc.serve_roster_bootstrap initial marker missing';
    END IF;
    IF EXISTS (SELECT 1 FROM wc.serve_roster_bootstrap_cursor) THEN
        RAISE EXCEPTION 'cannot retire serve_guild_roster_active: active bootstrap cursor(s) still present';
    END IF;
    IF EXISTS(SELECT FROM wc.serve_roster_change) OR EXISTS(SELECT FROM wc.serve_roster_profile_change)
       OR EXISTS(SELECT FROM wc.job WHERE name='serve_guild_roster_active' AND lease_until>now())
       OR NOT EXISTS(SELECT FROM wc.job WHERE name='serve_roster_fold' AND enabled AND consecutive_failures=0)
    THEN RAISE EXCEPTION 'drain the queues and wait for a healthy idle handoff'; END IF;
    INSERT INTO wc.serve_roster_bootstrap(name) VALUES('published') ON CONFLICT DO NOTHING;
END $$;

UPDATE wc.job SET enabled = false WHERE name = 'serve_guild_roster_active';
