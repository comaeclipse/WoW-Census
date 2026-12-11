-- 1016_legacy_armory: Armory profiles and inspects written by PHP/Python (owner: Claude).
-- The serving consumers (talents, gear, classes, races, item wearers) read
-- character_armory_profiles and character_inspects by identity_id and are fed
-- by 'armory_profile' and 'inspect' items. Go ingest sets both; rows that came
-- from live (all existing rows, and everything the logical subscription copies
-- until cutover) have neither. This adds:
--   * wc.legacy_armory_step(): a bounded walk in primary-key order that gives
--     existing rows their identity and emits them once (cursor in wc.legacy_seed);
--   * triggers (ENABLE ALWAYS, so they fire for subscription apply too) that do
--     the same for each copied row.
-- Profiles resolve like Go ingest (wc.resolve_characters with the Blizzard id);
-- inspects take the identity their matched census row already has
-- (wc.legacy_identity), and stay unresolved until that row is bridged.

CREATE OR REPLACE FUNCTION wc.legacy_armory_step(p_limit int DEFAULT 5000) RETURNS int
LANGUAGE plpgsql SECURITY DEFINER SET search_path = pg_catalog, marketlens_import, wc AS $$
DECLARE p text[]; n int; r record;
BEGIN
    -- The walk emits per batch; the row triggers stay quiet for its updates.
    PERFORM set_config('wc.armory_seed', 'on', true);
    -- Profiles.
    INSERT INTO wc.legacy_seed (tbl) VALUES ('character_armory_profiles') ON CONFLICT (tbl) DO NOTHING;
    SELECT s.pos INTO p FROM wc.legacy_seed s WHERE s.tbl = 'character_armory_profiles' AND NOT s.done;
    IF FOUND THEN
        DROP TABLE IF EXISTS la_batch;
        CREATE TEMP TABLE la_batch ON COMMIT DROP AS
        SELECT row_number() OVER (ORDER BY source_game, region, character_id) AS i,
               source_game, region, character_id, coalesce(realm_name, '') AS realm, name, identity_id
          FROM marketlens_import.character_armory_profiles
         WHERE p IS NULL OR (source_game, region, character_id) > (p[1], p[2], p[3]::bigint)
         ORDER BY source_game, region, character_id LIMIT p_limit;
        SELECT count(*) INTO n FROM la_batch;
        IF n = 0 THEN
            UPDATE wc.legacy_seed SET done = true WHERE tbl = 'character_armory_profiles';
        ELSE
            WITH todo AS (
                SELECT * FROM la_batch WHERE identity_id IS NULL AND coalesce(name, '') <> '' ORDER BY i
            ), ids AS (
                SELECT t.source_game, t.region, t.character_id, x.id
                  FROM (SELECT array_agg(source_game ORDER BY i) e, array_agg(region ORDER BY i) g,
                               array_agg(realm ORDER BY i) rl, array_agg(name ORDER BY i) nm,
                               array_agg(character_id ORDER BY i) a, array_agg(i ORDER BY i) ii FROM todo) v
                  CROSS JOIN LATERAL unnest(wc.resolve_characters(v.e, v.g, v.rl, v.nm, v.a), v.ii) AS x(id, i)
                  JOIN todo t ON t.i = x.i
            )
            UPDATE marketlens_import.character_armory_profiles c SET identity_id = ids.id
              FROM ids WHERE (c.source_game, c.region, c.character_id) = (ids.source_game, ids.region, ids.character_id);

            FOR r IN SELECT c.source_game, array_agg(DISTINCT c.identity_id::text) AS keys
                       FROM la_batch b JOIN marketlens_import.character_armory_profiles c
                         ON (c.source_game, c.region, c.character_id) = (b.source_game, b.region, b.character_id)
                      WHERE c.identity_id IS NOT NULL GROUP BY 1 ORDER BY 1 LOOP
                PERFORM wc.feed_emit('armory_profile', r.source_game, r.keys);
            END LOOP;
            UPDATE wc.legacy_seed s SET walked = s.walked + n,
                   pos = (SELECT ARRAY[source_game, region, character_id::text] FROM la_batch ORDER BY i DESC LIMIT 1)
             WHERE s.tbl = 'character_armory_profiles';
            RETURN n;
        END IF;
    END IF;

    -- Inspects.
    INSERT INTO wc.legacy_seed (tbl) VALUES ('character_inspects') ON CONFLICT (tbl) DO NOTHING;
    SELECT s.pos INTO p FROM wc.legacy_seed s WHERE s.tbl = 'character_inspects' AND NOT s.done;
    IF NOT FOUND THEN
        RETURN 0;
    END IF;
    DROP TABLE IF EXISTS li_batch;
    CREATE TEMP TABLE li_batch ON COMMIT DROP AS
    SELECT source_game, guid, captured_at, game, character_key, identity_id
      FROM marketlens_import.character_inspects
     WHERE p IS NULL OR (source_game, guid, captured_at) > (p[1], p[2], p[3]::bigint)
     ORDER BY source_game, guid, captured_at LIMIT p_limit;
    SELECT count(*) INTO n FROM li_batch;
    IF n = 0 THEN
        UPDATE wc.legacy_seed SET done = true WHERE tbl = 'character_inspects';
        RETURN 0;
    END IF;
    UPDATE marketlens_import.character_inspects c SET identity_id = l.id
      FROM li_batch b JOIN wc.legacy_identity l
        ON (l.source_game, l.game, l.character_key) = (b.source_game, b.game, b.character_key)
     WHERE b.identity_id IS NULL AND (c.source_game, c.guid, c.captured_at) = (b.source_game, b.guid, b.captured_at);
    FOR r IN SELECT c.source_game, array_agg(DISTINCT c.identity_id::text) AS keys
               FROM li_batch b JOIN marketlens_import.character_inspects c
                 ON (c.source_game, c.guid, c.captured_at) = (b.source_game, b.guid, b.captured_at)
              WHERE c.identity_id IS NOT NULL GROUP BY 1 ORDER BY 1 LOOP
        PERFORM wc.feed_emit('inspect', r.source_game, r.keys);
    END LOOP;
    UPDATE wc.legacy_seed s SET walked = s.walked + n,
           pos = (SELECT ARRAY[source_game, guid, captured_at::text] FROM li_batch ORDER BY source_game, guid, captured_at DESC LIMIT 1)
     WHERE s.tbl = 'character_inspects';
    RETURN n;
END $$;

CREATE OR REPLACE FUNCTION wc.legacy_armory_row() RETURNS trigger
LANGUAGE plpgsql SECURITY DEFINER SET search_path = pg_catalog, marketlens_import, wc AS $$
BEGIN
    IF NEW.identity_id IS NULL AND coalesce(NEW.name, '') <> '' THEN
        NEW.identity_id := (wc.resolve_characters(ARRAY[NEW.source_game], ARRAY[NEW.region],
            ARRAY[coalesce(NEW.realm_name, '')], ARRAY[NEW.name], ARRAY[NEW.character_id]))[1];
    END IF;
    IF NEW.identity_id IS NOT NULL AND current_setting('wc.armory_seed', true) IS DISTINCT FROM 'on' THEN
        PERFORM wc.feed_emit('armory_profile', NEW.source_game, ARRAY[NEW.identity_id::text]);
    END IF;
    RETURN NEW;
END $$;

CREATE OR REPLACE FUNCTION wc.legacy_inspect_row() RETURNS trigger
LANGUAGE plpgsql SECURITY DEFINER SET search_path = pg_catalog, marketlens_import, wc AS $$
BEGIN
    IF NEW.identity_id IS NULL AND NEW.character_key IS NOT NULL THEN
        SELECT l.id INTO NEW.identity_id FROM wc.legacy_identity l
         WHERE (l.source_game, l.game, l.character_key) = (NEW.source_game, NEW.game, NEW.character_key);
    END IF;
    IF NEW.identity_id IS NOT NULL AND current_setting('wc.armory_seed', true) IS DISTINCT FROM 'on' THEN
        PERFORM wc.feed_emit('inspect', NEW.source_game, ARRAY[NEW.identity_id::text]);
    END IF;
    RETURN NEW;
END $$;

-- Installs the triggers on whichever of the two tables exist (both do on a
-- copy of live; a fresh database creates them later in 2001/2009).
CREATE OR REPLACE FUNCTION wc.install_legacy_armory() RETURNS void
LANGUAGE plpgsql SET search_path = pg_catalog AS $$ BEGIN
    IF to_regclass('marketlens_import.character_armory_profiles') IS NOT NULL THEN
        DROP TRIGGER IF EXISTS legacy_armory_row ON marketlens_import.character_armory_profiles;
        CREATE TRIGGER legacy_armory_row BEFORE INSERT OR UPDATE ON marketlens_import.character_armory_profiles
            FOR EACH ROW EXECUTE FUNCTION wc.legacy_armory_row();
        ALTER TABLE marketlens_import.character_armory_profiles ENABLE ALWAYS TRIGGER legacy_armory_row;
    END IF;
    IF to_regclass('marketlens_import.character_inspects') IS NOT NULL THEN
        DROP TRIGGER IF EXISTS legacy_inspect_row ON marketlens_import.character_inspects;
        CREATE TRIGGER legacy_inspect_row BEFORE INSERT OR UPDATE ON marketlens_import.character_inspects
            FOR EACH ROW EXECUTE FUNCTION wc.legacy_inspect_row();
        ALTER TABLE marketlens_import.character_inspects ENABLE ALWAYS TRIGGER legacy_inspect_row;
    END IF;
END $$;
SELECT wc.install_legacy_armory();

REVOKE ALL ON FUNCTION wc.legacy_armory_step(int) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION wc.legacy_armory_step(int) TO wc_maint;
