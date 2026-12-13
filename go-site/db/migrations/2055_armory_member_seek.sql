-- 2055: prevent the Armory feed from starving identity maintenance.
DO $$ BEGIN
 IF (SELECT md5(replace(prosrc,chr(13),'')) FROM pg_proc
     WHERE oid='wc.armory_spec_apply(text,bigint[])'::regprocedure)
    IS DISTINCT FROM 'f08b326f541ecba32c0dbd5f7adac8c6' THEN
   RAISE EXCEPTION 'review armory_spec_apply drift';
 END IF;
END $$;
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

    -- Find changed owners and moved profiles by their two existing indexes.
    -- UNION deduplicates a profile matching both paths. Fetch and lock the
    -- exact previous contributions in key order, once, before the delta.
    INSERT INTO as_old
    SELECT prior.*
    FROM (
        SELECT m.region, m.character_id
        FROM (SELECT DISTINCT unnest(p_ids) AS id) ids
        CROSS JOIN LATERAL (
            SELECT region, character_id FROM wc.armory_spec_member
            WHERE edition = p_edition AND identity = ids.id OFFSET 0
        ) m
        UNION
        SELECT region, character_id FROM as_new
        ORDER BY 1, 2
    ) k
    CROSS JOIN LATERAL (
        SELECT m.* FROM wc.armory_spec_member m
        WHERE (m.edition, m.region, m.character_id) = (p_edition, k.region, k.character_id)
        FOR UPDATE
    ) prior;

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
