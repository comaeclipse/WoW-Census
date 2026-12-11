-- 1008_activity: homepage observations as recorded activity (owner: Claude).
--
-- Replaces refresh_homepage_observations() (a daily ~9M-identity baseline plus
-- 6-hourly overlays). Every source records its evidence once, when it arrives:
--
--   wc.record_activity(edition, ids[], stamps[], active)
--     active = true   the player was seen at stamp (census sightings, first and
--                     last seen, inspects, Armory last login, /who, ...)
--     active = false  the character was listed (roster, leaderboard, discovery):
--                     tracked, but not activity
--
-- Census sources are recorded by the census consumer (census_apply_activity,
-- after census_apply_derived). Other sources call record_activity from their
-- importers (Codex). The job home_activity_windows turns the last 15 days into
-- homepage_observation_stats' numbers.
--
-- Rolling windows use exact stamps: (now-168h, now] and (now-336h, now-168h].
-- The earliest and latest stamp of each (character, UTC day) decide them
-- exactly, because a window edge cuts at most one day on each side.

CREATE TABLE wc.activity_identity (
    edition       text NOT NULL,
    identity      bigint NOT NULL,
    last_observed bigint NOT NULL,
    PRIMARY KEY (edition, identity)
) WITH (fillfactor = 80);

CREATE TABLE wc.activity_tracked (
    edition text PRIMARY KEY,
    n       bigint NOT NULL,
    last_observed bigint NOT NULL
);

-- Activity days of the last ActivityKeepDays (pruned by home_activity_windows).
CREATE TABLE wc.activity_day (
    edition   text NOT NULL,
    day       integer NOT NULL,
    identity  bigint NOT NULL,
    min_stamp bigint NOT NULL,
    max_stamp bigint NOT NULL,
    PRIMARY KEY (edition, day, identity)
) WITH (fillfactor = 80);

CREATE TABLE wc.home_activity_stats (
    edition       text PRIMARY KEY,
    tracked       bigint NOT NULL,
    seen_7d       bigint NOT NULL,
    prior_7d      bigint NOT NULL,
    daily         bigint[] NOT NULL,   -- characters active on each of the last 14 UTC days, oldest first
    last_observed bigint NOT NULL,
    calculated_at timestamptz NOT NULL
);

CREATE OR REPLACE FUNCTION wc.record_activity(p_edition text, p_ids bigint[], p_stamps bigint[], p_active boolean)
RETURNS void
LANGUAGE plpgsql SECURITY DEFINER SET search_path = pg_catalog, wc AS $$
DECLARE
    now_s bigint := floor(extract(epoch FROM clock_timestamp()))::bigint;
    added bigint;
    newest bigint;
BEGIN
    -- Future stamps are not evidence (homepage_observation_stats ignored them too).
    WITH r AS (
        SELECT id, max(s) s FROM unnest(p_ids, p_stamps) u(id, s)
         WHERE id IS NOT NULL AND s > 0 AND s <= now_s GROUP BY id
    ), up AS (
        INSERT INTO wc.activity_identity AS t (edition, identity, last_observed)
        SELECT p_edition, id, s FROM r ORDER BY id
        ON CONFLICT (edition, identity) DO UPDATE SET last_observed = excluded.last_observed
         WHERE excluded.last_observed > t.last_observed
        RETURNING (xmax = 0) AS inserted, t.last_observed
    )
    SELECT count(*) FILTER (WHERE inserted), max(last_observed) INTO added, newest FROM up;
    IF added > 0 OR newest IS NOT NULL THEN
        INSERT INTO wc.activity_tracked AS t (edition, n, last_observed) VALUES (p_edition, added, coalesce(newest, 0))
        ON CONFLICT (edition) DO UPDATE SET n = t.n + excluded.n, last_observed = greatest(t.last_observed, excluded.last_observed);
    END IF;

    IF p_active THEN
        INSERT INTO wc.activity_day AS t (edition, day, identity, min_stamp, max_stamp)
        SELECT p_edition, (s / 86400)::int, id, min(s), max(s) FROM unnest(p_ids, p_stamps) u(id, s)
         WHERE id IS NOT NULL AND s <= now_s AND s >= now_s - 16 * 86400
         GROUP BY 2, 3 ORDER BY 2, 3
        ON CONFLICT (edition, day, identity) DO UPDATE
           SET min_stamp = least(t.min_stamp, excluded.min_stamp), max_stamp = greatest(t.max_stamp, excluded.max_stamp)
         WHERE excluded.min_stamp < t.min_stamp OR excluded.max_stamp > t.max_stamp;
    END IF;
END $$;

-- The census sources of the identities census_apply_derived just processed
-- (its cd_src scratch rows, same transaction): first and last seen of every
-- row, daily observations and sweep sightings.
CREATE OR REPLACE FUNCTION wc.census_apply_activity(p_edition text)
RETURNS void
LANGUAGE plpgsql SECURITY DEFINER SET search_path = pg_catalog, wc AS $$
DECLARE ids bigint[]; stamps bigint[];
BEGIN
    SELECT array_agg(id ORDER BY id), array_agg(s ORDER BY id) INTO ids, stamps FROM (
        SELECT s.id, c.first_seen s FROM cd_src s JOIN marketlens_import.characters c
            ON c.game = s.game AND c.source_game = s.source_game AND c.character_key = s.character_key
        UNION SELECT s.id, c.last_seen FROM cd_src s JOIN marketlens_import.characters c
            ON c.game = s.game AND c.source_game = s.source_game AND c.character_key = s.character_key
        UNION SELECT s.id, o.last_seen FROM cd_src s JOIN marketlens_import.character_observations o
            ON o.game = s.game AND o.source_game = s.source_game AND o.character_key = s.character_key
         WHERE o.day >= (extract(epoch FROM now()) / 86400)::bigint - 16
        UNION SELECT s.id, o.observed_at FROM cd_src s JOIN marketlens_import.character_location_observations o
            ON o.character_key = s.character_key AND o.game = s.game AND o.source_game = s.source_game
         WHERE o.observed_at >= extract(epoch FROM now())::bigint - 16 * 86400) x
     WHERE s IS NOT NULL;
    IF ids IS NOT NULL THEN
        PERFORM wc.record_activity(p_edition, ids, stamps, true);
    END IF;
END $$;

-- homepage_observation_stats for one edition, from the last 15 days of
-- activity; prunes activity older than 16 days. Returns rows changed.
CREATE OR REPLACE FUNCTION wc.home_activity_windows(p_edition text) RETURNS bigint
LANGUAGE plpgsql SECURITY DEFINER SET search_path = pg_catalog, wc AS $$
DECLARE
    now_s bigint := floor(extract(epoch FROM clock_timestamp()))::bigint;
    anchor int := (now_s / 86400)::int;
    pruned bigint;
    k bigint;
BEGIN
    DELETE FROM wc.activity_day WHERE edition = p_edition AND day < anchor - 16;
    GET DIAGNOSTICS pruned = ROW_COUNT;

    INSERT INTO wc.home_activity_stats AS t (edition, tracked, seen_7d, prior_7d, daily, last_observed, calculated_at)
    SELECT p_edition, coalesce(tr.n, 0),
           (SELECT count(DISTINCT identity) FROM wc.activity_day
             WHERE edition = p_edition AND day BETWEEN (now_s - 604800) / 86400 AND anchor
               AND max_stamp > now_s - 604800 AND min_stamp <= now_s),
           (SELECT count(DISTINCT identity) FROM wc.activity_day
             WHERE edition = p_edition AND day BETWEEN (now_s - 1209600) / 86400 AND (now_s - 604800) / 86400
               AND max_stamp > now_s - 1209600 AND min_stamp <= now_s - 604800),
           (SELECT array_agg(coalesce(n, 0) ORDER BY d) FROM generate_series(anchor - 13, anchor) d
              LEFT JOIN (SELECT day, count(*) n FROM wc.activity_day WHERE edition = p_edition AND day >= anchor - 13 GROUP BY day) c
                ON c.day = d),
           coalesce(tr.last_observed, 0), now()
      FROM (SELECT p_edition e) x LEFT JOIN wc.activity_tracked tr ON tr.edition = x.e
    ON CONFLICT (edition) DO UPDATE SET tracked = excluded.tracked, seen_7d = excluded.seen_7d, prior_7d = excluded.prior_7d,
        daily = excluded.daily, last_observed = excluded.last_observed, calculated_at = excluded.calculated_at
     WHERE (t.tracked, t.seen_7d, t.prior_7d, t.daily, t.last_observed)
           IS DISTINCT FROM (excluded.tracked, excluded.seen_7d, excluded.prior_7d, excluded.daily, excluded.last_observed);
    GET DIAGNOSTICS k = ROW_COUNT;
    RETURN pruned + k;
END $$;

REVOKE ALL ON FUNCTION wc.record_activity(text, bigint[], bigint[], boolean), wc.census_apply_activity(text),
    wc.home_activity_windows(text) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION wc.record_activity(text, bigint[], bigint[], boolean) TO wc_ingest, wc_worker, wc_maint;
GRANT EXECUTE ON FUNCTION wc.census_apply_activity(text), wc.home_activity_windows(text) TO wc_worker, wc_maint;
GRANT SELECT ON wc.home_activity_stats, wc.activity_tracked TO wc_web, wc_ingest;

INSERT INTO wc.job (name, area, owner, every) VALUES ('home_activity_windows', 'census', 'claude', '15 minutes')
ON CONFLICT (name) DO NOTHING;
