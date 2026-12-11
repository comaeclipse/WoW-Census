CREATE TABLE IF NOT EXISTS marketlens_import.combatlog_files (
        file_key text PRIMARY KEY, source_game text NOT NULL, first_event timestamptz, last_event timestamptz,
        events integer NOT NULL, npcs integer NOT NULL, imported_at timestamptz NOT NULL DEFAULT now());
CREATE TABLE IF NOT EXISTS marketlens_import.ingest_combatlog_npc_names (
        file_key text NOT NULL REFERENCES marketlens_import.combatlog_files(file_key) ON DELETE CASCADE,
        source_game text NOT NULL, content_sha256 text NOT NULL, npc_id integer NOT NULL, name text NOT NULL, deaths integer NOT NULL,
        first_seen timestamptz NOT NULL, last_seen timestamptz NOT NULL, PRIMARY KEY (file_key, content_sha256, npc_id));
CREATE TABLE IF NOT EXISTS marketlens_import.ingest_combatlog_npc_levels (
        file_key text NOT NULL REFERENCES marketlens_import.combatlog_files(file_key) ON DELETE CASCADE,
        source_game text NOT NULL, content_sha256 text NOT NULL, npc_id integer NOT NULL, level smallint NOT NULL, sightings integer NOT NULL,
        min_hp integer NOT NULL, max_hp integer NOT NULL, armor integer, PRIMARY KEY (file_key, content_sha256, npc_id, level));
CREATE TABLE IF NOT EXISTS marketlens_import.ingest_combatlog_npc_abilities (
        file_key text NOT NULL REFERENCES marketlens_import.combatlog_files(file_key) ON DELETE CASCADE,
        source_game text NOT NULL, content_sha256 text NOT NULL, npc_id integer NOT NULL, spell_id integer NOT NULL, ability text NOT NULL,
        school integer, casts integer NOT NULL, hits integer NOT NULL, crits integer NOT NULL, misses integer NOT NULL,
        min_dmg integer, max_dmg integer, total_dmg bigint NOT NULL, PRIMARY KEY (file_key, content_sha256, npc_id, spell_id));
CREATE TABLE IF NOT EXISTS marketlens_import.ingest_combatlog_npc_places (
        file_key text NOT NULL REFERENCES marketlens_import.combatlog_files(file_key) ON DELETE CASCADE,
        source_game text NOT NULL, content_sha256 text NOT NULL, npc_id integer NOT NULL, ui_map_id integer NOT NULL, map_name text,
        sightings integer NOT NULL, PRIMARY KEY (file_key, content_sha256, npc_id, ui_map_id));
CREATE TABLE IF NOT EXISTS marketlens_import.ingest_combatlog_npc_instances (
        file_key text NOT NULL REFERENCES marketlens_import.combatlog_files(file_key) ON DELETE CASCADE,
        source_game text NOT NULL, content_sha256 text NOT NULL, npc_id integer NOT NULL, instance_id integer NOT NULL,
        sightings integer NOT NULL, PRIMARY KEY (file_key, content_sha256, npc_id, instance_id));
CREATE TABLE IF NOT EXISTS marketlens_import.ingest_combatlog_npc_mechanics (
        file_key text NOT NULL REFERENCES marketlens_import.combatlog_files(file_key) ON DELETE CASCADE,
        source_game text NOT NULL, content_sha256 text NOT NULL, npc_id integer NOT NULL, spell_id integer NOT NULL, ability text NOT NULL,
        starts integer NOT NULL, interrupted integer NOT NULL, summons integer NOT NULL, summon_name text,
        gap_sum_ms bigint NOT NULL, gap_n integer NOT NULL,
        debuffs integer NOT NULL, debuff_max_stack integer NOT NULL, debuff_ms_sum bigint NOT NULL, debuff_n integer NOT NULL,
        debuff_max_ms bigint NOT NULL, volleys integer NOT NULL, volley_hits integer NOT NULL,
        PRIMARY KEY (file_key, content_sha256, npc_id, spell_id));
ALTER TABLE marketlens_import.combatlog_files ADD COLUMN IF NOT EXISTS content_sha256 text NOT NULL DEFAULT '';

GRANT SELECT,INSERT,UPDATE,DELETE ON marketlens_import.ingest_combatlog_npc_names TO wc_ingest,wc_maint;
GRANT SELECT ON marketlens_import.ingest_combatlog_npc_names TO wc_worker;
GRANT SELECT,INSERT,UPDATE,DELETE ON marketlens_import.ingest_combatlog_npc_levels TO wc_ingest,wc_maint;
GRANT SELECT ON marketlens_import.ingest_combatlog_npc_levels TO wc_worker;
GRANT SELECT,INSERT,UPDATE,DELETE ON marketlens_import.ingest_combatlog_npc_abilities TO wc_ingest,wc_maint;
GRANT SELECT ON marketlens_import.ingest_combatlog_npc_abilities TO wc_worker;
GRANT SELECT,INSERT,UPDATE,DELETE ON marketlens_import.ingest_combatlog_npc_places TO wc_ingest,wc_maint;
GRANT SELECT ON marketlens_import.ingest_combatlog_npc_places TO wc_worker;
GRANT SELECT,INSERT,UPDATE,DELETE ON marketlens_import.ingest_combatlog_npc_instances TO wc_ingest,wc_maint;
GRANT SELECT ON marketlens_import.ingest_combatlog_npc_instances TO wc_worker;
GRANT SELECT,INSERT,UPDATE,DELETE ON marketlens_import.ingest_combatlog_npc_mechanics TO wc_ingest,wc_maint;
GRANT SELECT ON marketlens_import.ingest_combatlog_npc_mechanics TO wc_worker;
GRANT SELECT,INSERT,UPDATE,DELETE ON marketlens_import.combatlog_files TO wc_ingest,wc_maint;
GRANT SELECT ON marketlens_import.combatlog_files TO wc_worker;