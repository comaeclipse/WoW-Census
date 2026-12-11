-- 1009_armory_spec: Armory spec and talent totals per edition (owner: Claude).
--
-- Replaces refresh_armory_spec_counts() (an hourly recount of every profile).
-- Consumer 'armory_spec' takes the armory_profile changes Codex's ingest emits
-- (key = identity id) and diffs each character's contribution:
--   wc.armory_spec_member   one row per profile (edition, region, character_id)
--   wc.armory_spec_cnt      characters per active spec (armory_spec_counts)
--   wc.armory_spec_totals   characters, with_spec, with_talents, newest fetch
--                           (armory_spec_meta)
-- Reads marketlens_import.character_armory_profiles (active_spec_id,
-- identity_id) and, where they exist, character_armory_slim and
-- character_armory_builds; the profile table comes from migration 2001.

CREATE TABLE wc.armory_spec_member (
    edition      text NOT NULL,
    region       text NOT NULL,
    character_id bigint NOT NULL,
    identity     bigint,
    spec_id      integer,
    talented     boolean NOT NULL,
    fetched_at   timestamptz NOT NULL,
    PRIMARY KEY (edition, region, character_id)
) WITH (fillfactor = 80);
CREATE INDEX armory_spec_member_identity ON wc.armory_spec_member (edition, identity);

CREATE TABLE wc.armory_spec_cnt (
    edition text NOT NULL,
    spec_id integer NOT NULL,
    n       bigint NOT NULL,
    PRIMARY KEY (edition, spec_id)
);

CREATE TABLE wc.armory_spec_totals (
    edition      text PRIMARY KEY,
    characters   bigint NOT NULL,
    with_spec    bigint NOT NULL,
    with_talents bigint NOT NULL,
    fetched_at   timestamptz,
    updated_at   timestamptz NOT NULL
);

CREATE OR REPLACE FUNCTION wc.armory_spec_apply(p_edition text, p_ids bigint[])
RETURNS void
LANGUAGE plpgsql SECURITY DEFINER SET search_path = pg_catalog, wc AS $$
DECLARE talent text := 'false'; spec_col text := 'NULL::integer';
BEGIN
    IF to_regclass('pg_temp.as_new') IS NULL THEN
        CREATE TEMP TABLE as_new (LIKE wc.armory_spec_member) ON COMMIT DELETE ROWS;
        CREATE TEMP TABLE as_old (LIKE wc.armory_spec_member) ON COMMIT DELETE ROWS;
        CREATE TEMP TABLE as_delta (spec_id integer, chars bigint, specd bigint, tal bigint) ON COMMIT DELETE ROWS;
    END IF;
    DELETE FROM as_new; DELETE FROM as_old; DELETE FROM as_delta;

    -- with_talents as refresh_armory_spec_counts() defined it: any snapshot with
    -- selected class talents, or a stored build of tree 0.
    IF to_regclass('marketlens_import.character_armory_slim') IS NOT NULL THEN
        talent := 'EXISTS (SELECT 1 FROM marketlens_import.character_armory_slim s
            WHERE (s.source_game, s.region, s.character_id) = (p.source_game, p.region, p.character_id)
              AND jsonb_array_length(coalesce(s.specializations #> ''{specializations,0,loadouts,0,selected_class_talents}'', ''[]'')) > 0)';
        IF to_regclass('marketlens_import.character_armory_builds') IS NOT NULL THEN
            talent := talent || ' OR EXISTS (SELECT 1 FROM marketlens_import.character_armory_slim s
                JOIN marketlens_import.character_armory_builds b USING (source_game, region, character_id, snapshot_at)
               WHERE (s.source_game, s.region, s.character_id) = (p.source_game, p.region, p.character_id) AND 0 = ANY (b.trees))';
        END IF;
    END IF;
    -- Native ingest does not store the active spec yet (COORDINATION.md).
    IF EXISTS (SELECT 1 FROM pg_attribute WHERE attrelid = 'marketlens_import.character_armory_profiles'::regclass
                AND attname = 'active_spec_id' AND NOT attisdropped) THEN
        spec_col := 'p.active_spec_id';
    END IF;
    EXECUTE format('INSERT INTO as_new SELECT p.source_game, p.region, p.character_id, p.identity_id, %s, %s, p.fetched_at
        FROM marketlens_import.character_armory_profiles p WHERE p.source_game = $1 AND p.identity_id = ANY ($2)', spec_col, talent)
      USING p_edition, p_ids;

    -- Previous contributions of these identities, and of profiles that moved to them.
    PERFORM 1 FROM wc.armory_spec_member m
      WHERE m.edition = p_edition AND (m.identity = ANY (p_ids)
         OR (m.region, m.character_id) IN (SELECT region, character_id FROM as_new))
      ORDER BY m.region, m.character_id FOR UPDATE;
    INSERT INTO as_old SELECT * FROM wc.armory_spec_member m
      WHERE m.edition = p_edition AND (m.identity = ANY (p_ids)
         OR (m.region, m.character_id) IN (SELECT region, character_id FROM as_new));

    INSERT INTO as_delta
    SELECT spec_id, sum(s), sum(s) FILTER (WHERE spec_id IS NOT NULL), sum(s) FILTER (WHERE talented) FROM (
        SELECT spec_id, talented, -1 s FROM as_old UNION ALL SELECT spec_id, talented, 1 FROM as_new) d
    GROUP BY spec_id;

    INSERT INTO wc.armory_spec_cnt AS t (edition, spec_id, n)
    SELECT p_edition, spec_id, specd FROM as_delta WHERE spec_id IS NOT NULL AND specd <> 0 ORDER BY spec_id
    ON CONFLICT (edition, spec_id) DO UPDATE SET n = t.n + excluded.n;
    DELETE FROM wc.armory_spec_cnt t USING as_delta d WHERE t.edition = p_edition AND t.spec_id = d.spec_id AND t.n = 0;

    INSERT INTO wc.armory_spec_totals AS t (edition, characters, with_spec, with_talents, fetched_at, updated_at)
    SELECT p_edition, coalesce(sum(chars), 0), coalesce(sum(specd), 0), coalesce(sum(tal), 0), (SELECT max(fetched_at) FROM as_new), now()
      FROM as_delta
    ON CONFLICT (edition) DO UPDATE SET characters = t.characters + excluded.characters, with_spec = t.with_spec + excluded.with_spec,
        with_talents = t.with_talents + excluded.with_talents, fetched_at = greatest(t.fetched_at, excluded.fetched_at),
        updated_at = excluded.updated_at
     WHERE (excluded.characters, excluded.with_spec, excluded.with_talents) <> (0, 0, 0)
        OR excluded.fetched_at > coalesce(t.fetched_at, '-infinity');

    DELETE FROM wc.armory_spec_member m USING as_old o
     WHERE (m.edition, m.region, m.character_id) = (o.edition, o.region, o.character_id);
    INSERT INTO wc.armory_spec_member SELECT * FROM as_new ORDER BY region, character_id;
END $$;

REVOKE ALL ON FUNCTION wc.armory_spec_apply(text, bigint[]) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION wc.armory_spec_apply(text, bigint[]) TO wc_worker, wc_maint;
GRANT SELECT ON wc.armory_spec_cnt, wc.armory_spec_totals TO wc_web;

INSERT INTO wc.feed_consumer (name, owner, kinds, enabled) VALUES ('armory_spec', 'claude', '{armory_profile}', true)
ON CONFLICT (name) DO NOTHING;
