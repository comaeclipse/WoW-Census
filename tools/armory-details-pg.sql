-- Armory snapshot extras (statistics, PvP, reputations, media, achievements) in typed tables.
--
-- character_armory_snapshots kept these Blizzard responses as JSON (~1 GB on live, reputations alone
-- ~690 MB). The character page (armory_character_model() in ArmoryCharacters.php) reads a few values of each:
--   statistics_json      health, power, power_type.name, strength/agility/stamina/intellect/armor .effective,
--                        attack_power, spell_power, melee/ranged/spell crit, dodge, parry .value
--   pvp_summary_json     pvp_rank, honorable_kills, pvp_map_statistics[].world_map.name / match_statistics
--   reputations_json     reputations[].faction.{id,name}, .standing.{name,tier,value,max,raw}
--   character_media_json assets[] avatar and main-raw
--   achievements_json    total_quantity (or the length of achievements)
-- endpoint_status_json is read by nothing.
--
-- character_armory_details holds exactly those values, one row per snapshot; reputations are parallel arrays
-- over armory_factions / armory_standings (268 factions and ~230 standing names across every character).
-- armory_details_json(d, kind) rebuilds each response's read keys in the original shape, so the page's
-- parsing is unchanged: readers select COALESCE(s.<x>_json, armory_details_json(d, '<x>')).
--
-- The BEFORE trigger character_armory_details stores the values of every incoming snapshot, then (with
-- argument 'drop') clears those six JSON columns. It fires first of the snapshot triggers (name order).
-- Writers insert snapshots with ON CONFLICT DO NOTHING or plain INSERT, so nothing needs EXCLUDED's JSON.
--
-- Run with psql -v mode=keep (store only) or -v mode=drop (also clear the JSON, existing rows in batches).

\set ON_ERROR_STOP on
SET search_path = marketlens_import, public;
SET lock_timeout = '30s';

CREATE TABLE IF NOT EXISTS marketlens_import.armory_factions (
  faction_ref serial PRIMARY KEY, faction_key text NOT NULL UNIQUE, faction_id integer, name text);
CREATE TABLE IF NOT EXISTS marketlens_import.armory_standings (
  standing_ref serial PRIMARY KEY, name text NOT NULL UNIQUE);

CREATE TABLE IF NOT EXISTS marketlens_import.character_armory_details (
  source_game text NOT NULL, region text NOT NULL, character_id bigint NOT NULL, snapshot_at timestamptz NOT NULL,
  has_stats boolean NOT NULL DEFAULT false,
  health numeric, power numeric, power_type text, strength numeric, agility numeric, stamina numeric,
  intellect numeric, armor numeric, attack_power numeric, spell_power numeric,
  melee_crit numeric, ranged_crit numeric, spell_crit numeric, dodge numeric, parry numeric,
  has_pvp boolean NOT NULL DEFAULT false, pvp_rank numeric, honorable_kills numeric,
  pvp_maps text[], pvp_played numeric[], pvp_won numeric[], pvp_lost numeric[],
  has_reputations boolean NOT NULL DEFAULT false,
  rep_factions integer[], rep_standings integer[], rep_tiers numeric[], rep_values numeric[], rep_max numeric[], rep_raw numeric[],
  has_media boolean NOT NULL DEFAULT false, avatar_url text, main_raw_url text,
  achievements_total numeric,
  PRIMARY KEY (source_game, region, character_id, snapshot_at));
-- Cleared in drop mode below; it was the one NOT NULL of the six.
ALTER TABLE marketlens_import.character_armory_snapshots ALTER COLUMN endpoint_status_json DROP NOT NULL;
ALTER TABLE marketlens_import.armory_factions OWNER TO wowcensus;
ALTER TABLE marketlens_import.armory_standings OWNER TO wowcensus;
ALTER TABLE marketlens_import.character_armory_details OWNER TO wowcensus;

-- A JSON number, or NULL for anything else.
CREATE OR REPLACE FUNCTION marketlens_import.armory_num(v jsonb) RETURNS numeric
LANGUAGE sql IMMUTABLE AS $$ SELECT CASE WHEN jsonb_typeof(v) = 'number' THEN v::text::numeric END $$;

CREATE OR REPLACE FUNCTION marketlens_import.armory_faction_key(f jsonb) RETURNS text
LANGUAGE sql IMMUTABLE AS $$
  SELECT md5(coalesce('i' || (f->>'id'), '-') || E'\x1f' || coalesce('n' || (f->>'name'), '-'))
$$;

CREATE OR REPLACE FUNCTION marketlens_import.armory_details_store(p_sg text, p_rg text, p_id bigint, p_at timestamptz,
    st jsonb, pvp jsonb, rep jsonb, media jsonb, ach jsonb) RETURNS void
LANGUAGE plpgsql AS $$
DECLARE reps jsonb := CASE WHEN jsonb_typeof(rep->'reputations') = 'array' THEN rep->'reputations' ELSE '[]'::jsonb END;
        maps jsonb := CASE WHEN jsonb_typeof(pvp->'pvp_map_statistics') = 'array' THEN pvp->'pvp_map_statistics' ELSE '[]'::jsonb END;
BEGIN
  IF st IS NULL AND pvp IS NULL AND rep IS NULL AND media IS NULL AND ach IS NULL THEN RETURN; END IF;
  INSERT INTO marketlens_import.armory_factions (faction_key, faction_id, name)
  SELECT DISTINCT ON (k) k, (r#>>'{faction,id}')::integer, r#>>'{faction,name}'
  FROM jsonb_array_elements(reps) r, LATERAL (SELECT marketlens_import.armory_faction_key(r->'faction') k) kk
  WHERE NOT EXISTS (SELECT 1 FROM marketlens_import.armory_factions f WHERE f.faction_key = kk.k)
  ON CONFLICT DO NOTHING;
  INSERT INTO marketlens_import.armory_standings (name)
  SELECT DISTINCT r#>>'{standing,name}' FROM jsonb_array_elements(reps) r
  WHERE r#>>'{standing,name}' IS NOT NULL
    AND NOT EXISTS (SELECT 1 FROM marketlens_import.armory_standings s WHERE s.name = r#>>'{standing,name}')
  ON CONFLICT DO NOTHING;

  INSERT INTO marketlens_import.character_armory_details AS d VALUES (p_sg, p_rg, p_id, p_at,
    st IS NOT NULL,
    marketlens_import.armory_num(st->'health'), marketlens_import.armory_num(st->'power'), st#>>'{power_type,name}',
    marketlens_import.armory_num(st#>'{strength,effective}'), marketlens_import.armory_num(st#>'{agility,effective}'),
    marketlens_import.armory_num(st#>'{stamina,effective}'), marketlens_import.armory_num(st#>'{intellect,effective}'),
    marketlens_import.armory_num(st#>'{armor,effective}'), marketlens_import.armory_num(st->'attack_power'),
    marketlens_import.armory_num(st->'spell_power'), marketlens_import.armory_num(st#>'{melee_crit,value}'),
    marketlens_import.armory_num(st#>'{ranged_crit,value}'), marketlens_import.armory_num(st#>'{spell_crit,value}'),
    marketlens_import.armory_num(st#>'{dodge,value}'), marketlens_import.armory_num(st#>'{parry,value}'),
    pvp IS NOT NULL, marketlens_import.armory_num(pvp->'pvp_rank'), marketlens_import.armory_num(pvp->'honorable_kills'),
    (SELECT array_agg(m#>>'{world_map,name}' ORDER BY o) FROM jsonb_array_elements(maps) WITH ORDINALITY e(m, o)),
    (SELECT array_agg(marketlens_import.armory_num(m#>'{match_statistics,played}') ORDER BY o) FROM jsonb_array_elements(maps) WITH ORDINALITY e(m, o)),
    (SELECT array_agg(marketlens_import.armory_num(m#>'{match_statistics,won}') ORDER BY o) FROM jsonb_array_elements(maps) WITH ORDINALITY e(m, o)),
    (SELECT array_agg(marketlens_import.armory_num(m#>'{match_statistics,lost}') ORDER BY o) FROM jsonb_array_elements(maps) WITH ORDINALITY e(m, o)),
    rep IS NOT NULL,
    (SELECT array_agg(f.faction_ref ORDER BY o) FROM jsonb_array_elements(reps) WITH ORDINALITY e(r, o)
       LEFT JOIN marketlens_import.armory_factions f ON f.faction_key = marketlens_import.armory_faction_key(r->'faction')),
    (SELECT array_agg(s.standing_ref ORDER BY o) FROM jsonb_array_elements(reps) WITH ORDINALITY e(r, o)
       LEFT JOIN marketlens_import.armory_standings s ON s.name = r#>>'{standing,name}'),
    (SELECT array_agg(marketlens_import.armory_num(r#>'{standing,tier}') ORDER BY o) FROM jsonb_array_elements(reps) WITH ORDINALITY e(r, o)),
    (SELECT array_agg(marketlens_import.armory_num(r#>'{standing,value}') ORDER BY o) FROM jsonb_array_elements(reps) WITH ORDINALITY e(r, o)),
    (SELECT array_agg(marketlens_import.armory_num(r#>'{standing,max}') ORDER BY o) FROM jsonb_array_elements(reps) WITH ORDINALITY e(r, o)),
    (SELECT array_agg(marketlens_import.armory_num(r#>'{standing,raw}') ORDER BY o) FROM jsonb_array_elements(reps) WITH ORDINALITY e(r, o)),
    media IS NOT NULL,
    (SELECT a->>'value' FROM jsonb_array_elements(CASE WHEN jsonb_typeof(media->'assets') = 'array' THEN media->'assets' ELSE '[]' END) a WHERE a->>'key' = 'avatar' LIMIT 1),
    (SELECT a->>'value' FROM jsonb_array_elements(CASE WHEN jsonb_typeof(media->'assets') = 'array' THEN media->'assets' ELSE '[]' END) a WHERE a->>'key' = 'main-raw' LIMIT 1),
    COALESCE(marketlens_import.armory_num(ach->'total_quantity'),
             CASE WHEN jsonb_typeof(ach->'achievements') = 'array' THEN jsonb_array_length(ach->'achievements') END))
  ON CONFLICT (source_game, region, character_id, snapshot_at) DO UPDATE SET
    has_stats = d.has_stats OR EXCLUDED.has_stats,
    health = CASE WHEN EXCLUDED.has_stats THEN EXCLUDED.health ELSE d.health END,
    power = CASE WHEN EXCLUDED.has_stats THEN EXCLUDED.power ELSE d.power END,
    power_type = CASE WHEN EXCLUDED.has_stats THEN EXCLUDED.power_type ELSE d.power_type END,
    strength = CASE WHEN EXCLUDED.has_stats THEN EXCLUDED.strength ELSE d.strength END,
    agility = CASE WHEN EXCLUDED.has_stats THEN EXCLUDED.agility ELSE d.agility END,
    stamina = CASE WHEN EXCLUDED.has_stats THEN EXCLUDED.stamina ELSE d.stamina END,
    intellect = CASE WHEN EXCLUDED.has_stats THEN EXCLUDED.intellect ELSE d.intellect END,
    armor = CASE WHEN EXCLUDED.has_stats THEN EXCLUDED.armor ELSE d.armor END,
    attack_power = CASE WHEN EXCLUDED.has_stats THEN EXCLUDED.attack_power ELSE d.attack_power END,
    spell_power = CASE WHEN EXCLUDED.has_stats THEN EXCLUDED.spell_power ELSE d.spell_power END,
    melee_crit = CASE WHEN EXCLUDED.has_stats THEN EXCLUDED.melee_crit ELSE d.melee_crit END,
    ranged_crit = CASE WHEN EXCLUDED.has_stats THEN EXCLUDED.ranged_crit ELSE d.ranged_crit END,
    spell_crit = CASE WHEN EXCLUDED.has_stats THEN EXCLUDED.spell_crit ELSE d.spell_crit END,
    dodge = CASE WHEN EXCLUDED.has_stats THEN EXCLUDED.dodge ELSE d.dodge END,
    parry = CASE WHEN EXCLUDED.has_stats THEN EXCLUDED.parry ELSE d.parry END,
    has_pvp = d.has_pvp OR EXCLUDED.has_pvp,
    pvp_rank = CASE WHEN EXCLUDED.has_pvp THEN EXCLUDED.pvp_rank ELSE d.pvp_rank END,
    honorable_kills = CASE WHEN EXCLUDED.has_pvp THEN EXCLUDED.honorable_kills ELSE d.honorable_kills END,
    pvp_maps = CASE WHEN EXCLUDED.has_pvp THEN EXCLUDED.pvp_maps ELSE d.pvp_maps END,
    pvp_played = CASE WHEN EXCLUDED.has_pvp THEN EXCLUDED.pvp_played ELSE d.pvp_played END,
    pvp_won = CASE WHEN EXCLUDED.has_pvp THEN EXCLUDED.pvp_won ELSE d.pvp_won END,
    pvp_lost = CASE WHEN EXCLUDED.has_pvp THEN EXCLUDED.pvp_lost ELSE d.pvp_lost END,
    has_reputations = d.has_reputations OR EXCLUDED.has_reputations,
    rep_factions = CASE WHEN EXCLUDED.has_reputations THEN EXCLUDED.rep_factions ELSE d.rep_factions END,
    rep_standings = CASE WHEN EXCLUDED.has_reputations THEN EXCLUDED.rep_standings ELSE d.rep_standings END,
    rep_tiers = CASE WHEN EXCLUDED.has_reputations THEN EXCLUDED.rep_tiers ELSE d.rep_tiers END,
    rep_values = CASE WHEN EXCLUDED.has_reputations THEN EXCLUDED.rep_values ELSE d.rep_values END,
    rep_max = CASE WHEN EXCLUDED.has_reputations THEN EXCLUDED.rep_max ELSE d.rep_max END,
    rep_raw = CASE WHEN EXCLUDED.has_reputations THEN EXCLUDED.rep_raw ELSE d.rep_raw END,
    has_media = d.has_media OR EXCLUDED.has_media,
    avatar_url = CASE WHEN EXCLUDED.has_media THEN EXCLUDED.avatar_url ELSE d.avatar_url END,
    main_raw_url = CASE WHEN EXCLUDED.has_media THEN EXCLUDED.main_raw_url ELSE d.main_raw_url END,
    achievements_total = COALESCE(EXCLUDED.achievements_total, d.achievements_total);
END $$;

-- The read keys of one response, in its original shape; NULL where the snapshot had no such response.
CREATE OR REPLACE FUNCTION marketlens_import.armory_details_json(d marketlens_import.character_armory_details, kind text)
RETURNS jsonb LANGUAGE sql STABLE AS $$
  SELECT CASE
    WHEN d.source_game IS NULL THEN NULL
    WHEN kind = 'statistics' THEN CASE WHEN d.has_stats THEN jsonb_strip_nulls(jsonb_build_object(
      'health', d.health, 'power', d.power,
      'power_type', CASE WHEN d.power_type IS NOT NULL THEN jsonb_build_object('name', d.power_type) END,
      'strength', jsonb_build_object('effective', d.strength), 'agility', jsonb_build_object('effective', d.agility),
      'stamina', jsonb_build_object('effective', d.stamina), 'intellect', jsonb_build_object('effective', d.intellect),
      'armor', jsonb_build_object('effective', d.armor), 'attack_power', d.attack_power, 'spell_power', d.spell_power,
      'melee_crit', jsonb_build_object('value', d.melee_crit), 'ranged_crit', jsonb_build_object('value', d.ranged_crit),
      'spell_crit', jsonb_build_object('value', d.spell_crit), 'dodge', jsonb_build_object('value', d.dodge),
      'parry', jsonb_build_object('value', d.parry))) END
    WHEN kind = 'pvp_summary' THEN CASE WHEN d.has_pvp THEN jsonb_strip_nulls(jsonb_build_object(
      'pvp_rank', d.pvp_rank, 'honorable_kills', d.honorable_kills,
      'pvp_map_statistics', (SELECT jsonb_agg(jsonb_build_object('world_map', jsonb_build_object('name', d.pvp_maps[i]),
          'match_statistics', jsonb_build_object('played', d.pvp_played[i], 'won', d.pvp_won[i], 'lost', d.pvp_lost[i])) ORDER BY i)
        FROM generate_subscripts(d.pvp_maps, 1) i))) END
    WHEN kind = 'reputations' THEN CASE WHEN d.has_reputations THEN jsonb_build_object('reputations', COALESCE((
      SELECT jsonb_agg(jsonb_strip_nulls(jsonb_build_object(
          'faction', jsonb_build_object('id', f.faction_id, 'name', f.name),
          'standing', jsonb_build_object('name', s.name, 'tier', d.rep_tiers[i], 'value', d.rep_values[i],
                                         'max', d.rep_max[i], 'raw', d.rep_raw[i]))) ORDER BY i)
      FROM generate_subscripts(d.rep_factions, 1) i
      LEFT JOIN marketlens_import.armory_factions f ON f.faction_ref = d.rep_factions[i]
      LEFT JOIN marketlens_import.armory_standings s ON s.standing_ref = d.rep_standings[i]), '[]'::jsonb)) END
    WHEN kind = 'character_media' THEN CASE WHEN d.has_media THEN jsonb_build_object('assets', COALESCE((
      SELECT jsonb_agg(jsonb_build_object('key', k, 'value', v))
      FROM (VALUES ('avatar', d.avatar_url), ('main-raw', d.main_raw_url)) a(k, v) WHERE v IS NOT NULL), '[]'::jsonb)) END
    WHEN kind = 'achievements' THEN CASE WHEN d.achievements_total IS NOT NULL
      THEN jsonb_build_object('total_quantity', d.achievements_total) END
  END
$$;

CREATE OR REPLACE FUNCTION marketlens_import.character_armory_details_trg() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
  IF TG_OP = 'DELETE' THEN
    DELETE FROM marketlens_import.character_armory_details
    WHERE (source_game, region, character_id, snapshot_at) = (OLD.source_game, OLD.region, OLD.character_id, OLD.snapshot_at);
    RETURN OLD;
  END IF;
  PERFORM marketlens_import.armory_details_store(NEW.source_game, NEW.region, NEW.character_id, NEW.snapshot_at,
    NEW.statistics_json, NEW.pvp_summary_json, NEW.reputations_json, NEW.character_media_json, NEW.achievements_json);
  IF TG_ARGV[0] = 'drop' THEN
    NEW.statistics_json := NULL; NEW.pvp_summary_json := NULL; NEW.reputations_json := NULL;
    NEW.character_media_json := NULL; NEW.achievements_json := NULL; NEW.endpoint_status_json := NULL;
  END IF;
  RETURN NEW;
END $$;

BEGIN;
DROP TRIGGER IF EXISTS character_armory_details ON marketlens_import.character_armory_snapshots;
CREATE TRIGGER character_armory_details
  BEFORE INSERT OR UPDATE OF statistics_json, pvp_summary_json, reputations_json, character_media_json, achievements_json, endpoint_status_json
  ON marketlens_import.character_armory_snapshots
  FOR EACH ROW EXECUTE FUNCTION marketlens_import.character_armory_details_trg(:'mode');
DROP TRIGGER IF EXISTS character_armory_details_delete ON marketlens_import.character_armory_snapshots;
CREATE TRIGGER character_armory_details_delete AFTER DELETE ON marketlens_import.character_armory_snapshots
  FOR EACH ROW EXECUTE FUNCTION marketlens_import.character_armory_details_trg(:'mode');
COMMIT;

-- Backfill: store every snapshot that still has JSON (keep), or store and clear it (drop), in key batches.
-- Other snapshot triggers stay off: only these columns change.
SET session_replication_role = replica;
SET wowcensus.details_mode = :'mode';
DO $$
DECLARE k_sg text := ''; k_rg text := ''; k_id bigint := -1; k_at timestamptz := '-infinity';
        n_sg text; n_rg text; n_id bigint; n_at timestamptz; n bigint := 0; done bigint;
        drop_json boolean := current_setting('wowcensus.details_mode') = 'drop';
BEGIN
  LOOP
    n_sg := NULL;
    SELECT source_game, region, character_id, snapshot_at INTO n_sg, n_rg, n_id, n_at
    FROM marketlens_import.character_armory_snapshots
    WHERE (source_game, region, character_id, snapshot_at) > (k_sg, k_rg, k_id, k_at)
    ORDER BY source_game, region, character_id, snapshot_at OFFSET 5000 LIMIT 1;
    PERFORM marketlens_import.armory_details_store(s.source_game, s.region, s.character_id, s.snapshot_at,
      s.statistics_json, s.pvp_summary_json, s.reputations_json, s.character_media_json, s.achievements_json)
    FROM marketlens_import.character_armory_snapshots s
    WHERE (s.statistics_json IS NOT NULL OR s.pvp_summary_json IS NOT NULL OR s.reputations_json IS NOT NULL
           OR s.character_media_json IS NOT NULL OR s.achievements_json IS NOT NULL)
      AND (s.source_game, s.region, s.character_id, s.snapshot_at) > (k_sg, k_rg, k_id, k_at)
      AND (n_sg IS NULL OR (s.source_game, s.region, s.character_id, s.snapshot_at) < (n_sg, n_rg, n_id, n_at))
      AND (drop_json OR NOT EXISTS (SELECT 1 FROM marketlens_import.character_armory_details d
        WHERE (d.source_game, d.region, d.character_id, d.snapshot_at) = (s.source_game, s.region, s.character_id, s.snapshot_at)));
    IF drop_json THEN
      UPDATE marketlens_import.character_armory_snapshots SET statistics_json = NULL, pvp_summary_json = NULL,
        reputations_json = NULL, character_media_json = NULL, achievements_json = NULL, endpoint_status_json = NULL
      WHERE (statistics_json IS NOT NULL OR pvp_summary_json IS NOT NULL OR reputations_json IS NOT NULL
             OR character_media_json IS NOT NULL OR achievements_json IS NOT NULL OR endpoint_status_json IS NOT NULL)
        AND (source_game, region, character_id, snapshot_at) > (k_sg, k_rg, k_id, k_at)
        AND (n_sg IS NULL OR (source_game, region, character_id, snapshot_at) < (n_sg, n_rg, n_id, n_at));
    END IF;
    GET DIAGNOSTICS done = ROW_COUNT;
    n := n + 1;
    COMMIT;
    EXIT WHEN n_sg IS NULL;
    k_sg := n_sg; k_rg := n_rg; k_id := n_id; k_at := n_at - interval '1 microsecond';
    IF n % 50 = 0 THEN RAISE NOTICE 'details batch %', n; END IF;
  END LOOP;
  RAISE NOTICE 'details done, % batches', n;
END $$;
RESET session_replication_role;
ANALYZE marketlens_import.character_armory_details;
