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
END $$;

UPDATE wc.job SET enabled = false WHERE name = 'serve_guild_roster_active';
