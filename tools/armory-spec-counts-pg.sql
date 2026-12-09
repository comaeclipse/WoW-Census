-- Armory spec and talent totals per edition, for the census pages' Role Split and Talent Builds.
-- Counting 2M+ Retail profiles takes over a minute on live, so pages read these tables instead.
-- refresh_armory_spec_counts() rebuilds them in one transaction (readers keep the old rows until it commits);
-- /usr/local/bin/wowcensus-armory-spec-counts runs it hourly. Idempotent; run on local and live.
SET search_path TO marketlens_import, public;

CREATE TABLE IF NOT EXISTS armory_spec_counts (
  source_game text NOT NULL,
  spec_id integer NOT NULL,
  characters bigint NOT NULL,
  PRIMARY KEY (source_game, spec_id)
);

CREATE TABLE IF NOT EXISTS armory_spec_meta (
  source_game text PRIMARY KEY,
  characters bigint NOT NULL,
  with_spec bigint NOT NULL,
  with_talents bigint NOT NULL,
  fetched_at timestamptz,
  calculated_at timestamptz NOT NULL
);

CREATE OR REPLACE FUNCTION marketlens_import.refresh_armory_spec_counts() RETURNS void
LANGUAGE plpgsql SET search_path = marketlens_import, public AS $$
BEGIN
  CREATE TEMP TABLE armory_spec_counts_next ON COMMIT DROP AS
  SELECT source_game, active_spec_id spec_id, count(*) characters
  FROM character_armory_profiles
  WHERE active_spec_id IS NOT NULL
  GROUP BY 1, 2;

  CREATE TEMP TABLE armory_spec_meta_next ON COMMIT DROP AS
  SELECT p.source_game, p.characters, COALESCE(s.with_spec, 0) with_spec, COALESCE(t.with_talents, 0) with_talents, p.fetched_at, now() calculated_at
  FROM (SELECT source_game, count(*) characters, max(fetched_at) fetched_at FROM character_armory_profiles GROUP BY 1) p
  LEFT JOIN (SELECT source_game, sum(characters) with_spec FROM armory_spec_counts_next GROUP BY 1) s USING (source_game)
  LEFT JOIN (SELECT s.source_game, count(DISTINCT (s.region, s.character_id)) with_talents
             FROM character_armory_slim s LEFT JOIN character_armory_builds b USING (source_game, region, character_id, snapshot_at)
             WHERE jsonb_array_length(COALESCE(s.specializations#>'{specializations,0,loadouts,0,selected_class_talents}', '[]')) > 0
                OR 0 = ANY (b.trees)
             GROUP BY 1) t USING (source_game);

  DELETE FROM armory_spec_counts;
  INSERT INTO armory_spec_counts SELECT * FROM armory_spec_counts_next;
  DELETE FROM armory_spec_meta;
  INSERT INTO armory_spec_meta SELECT * FROM armory_spec_meta_next;
END $$;

DROP TABLE IF EXISTS armory_composition;
GRANT SELECT ON armory_spec_counts, armory_spec_meta TO PUBLIC;
SELECT marketlens_import.refresh_armory_spec_counts();
