-- Authoritative Armory documents and operational queue (Codex). No typed serving tables or triggers.
CREATE TABLE IF NOT EXISTS marketlens_import.character_armory_snapshots (
      source_game text NOT NULL, region text NOT NULL, character_id bigint NOT NULL,
      snapshot_at timestamptz NOT NULL, profile_json jsonb NOT NULL,
      specializations_json jsonb, equipment_json jsonb, statistics_json jsonb,
      professions_json jsonb, achievements_json jsonb, reputations_json jsonb,
      pvp_summary_json jsonb, appearance_json jsonb, character_media_json jsonb,
      endpoint_status_json jsonb NOT NULL,
      PRIMARY KEY(source_game,region,character_id,snapshot_at));

CREATE TABLE IF NOT EXISTS marketlens_import.character_armory_items (
      source_game text NOT NULL, region text NOT NULL, character_id bigint NOT NULL,
      snapshot_at timestamptz NOT NULL, item_id integer NOT NULL, item_json jsonb NOT NULL,
      PRIMARY KEY(source_game,region,character_id,snapshot_at,item_id));

CREATE TABLE IF NOT EXISTS marketlens_import.character_armory_misses (
      source_game text NOT NULL, region text NOT NULL, realm text NOT NULL, name text NOT NULL,
      status integer NOT NULL, checked_at timestamptz NOT NULL,
      PRIMARY KEY(source_game,region,realm,name));

CREATE TABLE IF NOT EXISTS marketlens_import.forever_armory_candidates (
      region text NOT NULL CHECK (region IN ('us','eu','kr','tw')), name text NOT NULL,
      slug text NOT NULL, discovery_source text NOT NULL, source_identity text,
      first_queued_at timestamptz NOT NULL DEFAULT now(), last_attempt_at timestamptz,
      next_attempt_at timestamptz, status text NOT NULL DEFAULT 'queued',
      attempts integer NOT NULL DEFAULT 0, last_http_status integer, last_error text,
      PRIMARY KEY(region,name));

CREATE TABLE IF NOT EXISTS marketlens_import.forever_armory_runs (
      run_id bigserial PRIMARY KEY, started_at timestamptz NOT NULL DEFAULT now(),
      finished_at timestamptz, requested integer NOT NULL, fetched integer NOT NULL DEFAULT 0,
      not_found integer NOT NULL DEFAULT 0, failed integer NOT NULL DEFAULT 0,
      endpoint_failures integer NOT NULL DEFAULT 0, options jsonb NOT NULL);

CREATE TABLE IF NOT EXISTS marketlens_import.forever_armory_profiles (
      region text NOT NULL, character_id bigint NOT NULL, name text NOT NULL, surname text,
      full_name text NOT NULL, slug text NOT NULL, ruleset_id integer, ruleset_name text,
      level integer, class_id integer, class_name text, race_id integer, race_name text,
      faction text, gender text, guild_id bigint, guild_name text, guild_slug text,
      average_item_level integer, equipped_item_level integer, achievement_points integer,
      last_login_at timestamptz, fetched_at timestamptz NOT NULL, run_id bigint NOT NULL,
      profile_json jsonb NOT NULL,
      PRIMARY KEY(region,character_id));

CREATE TABLE IF NOT EXISTS marketlens_import.forever_armory_snapshots (
      region text NOT NULL, character_id bigint NOT NULL, snapshot_at timestamptz NOT NULL,
      last_login_at timestamptz, run_id bigint NOT NULL,
      profile_json jsonb NOT NULL, specializations_json jsonb, equipment_json jsonb,
      statistics_json jsonb, professions_json jsonb, achievements_json jsonb,
      reputations_json jsonb, pvp_summary_json jsonb, appearance_json jsonb,
      character_media_json jsonb, endpoint_status_json jsonb NOT NULL,
      PRIMARY KEY(region,character_id,snapshot_at));

CREATE TABLE IF NOT EXISTS marketlens_import.forever_armory_talents (
      region text NOT NULL, character_id bigint NOT NULL, snapshot_at timestamptz NOT NULL,
      group_index integer NOT NULL, specialization_index integer NOT NULL,
      is_active boolean NOT NULL, specialization_id integer, specialization_name text,
      spent_points integer, talent_index integer NOT NULL, talent_id integer, talent_name text,
      talent_rank integer, spell_id integer, talent_json jsonb NOT NULL,
      PRIMARY KEY(region,character_id,snapshot_at,group_index,specialization_index,talent_index));

CREATE TABLE IF NOT EXISTS marketlens_import.forever_armory_items (
      item_id integer PRIMARY KEY, seen_at timestamptz NOT NULL, item_json jsonb NOT NULL);

ALTER TABLE marketlens_import.forever_armory_profiles ADD COLUMN IF NOT EXISTS public_id text,
 ADD COLUMN IF NOT EXISTS identity_id bigint, ADD COLUMN IF NOT EXISTS content_sha256 text,
 ADD COLUMN IF NOT EXISTS checked_at timestamptz;
CREATE UNIQUE INDEX IF NOT EXISTS forever_armory_profiles_name ON marketlens_import.forever_armory_profiles(region,lower(full_name));
ALTER TABLE marketlens_import.forever_armory_snapshots ADD COLUMN IF NOT EXISTS titles_json jsonb,
 ADD COLUMN IF NOT EXISTS mounts_json jsonb, ADD COLUMN IF NOT EXISTS hunter_pets_json jsonb;
CREATE INDEX IF NOT EXISTS ingest_standard_snapshots_latest ON marketlens_import.character_armory_snapshots(source_game,region,character_id,snapshot_at DESC);
CREATE INDEX IF NOT EXISTS ingest_forever_snapshots_latest ON marketlens_import.forever_armory_snapshots(region,character_id,snapshot_at DESC);
CREATE TABLE marketlens_import.ingest_armory_documents (
 source_game text NOT NULL, region text NOT NULL,character_id bigint NOT NULL,endpoint text NOT NULL,
 content_sha256 text NOT NULL,checked_at timestamptz NOT NULL,document jsonb NOT NULL,
 PRIMARY KEY(source_game,region,character_id,endpoint));
CREATE TABLE IF NOT EXISTS marketlens_import.hourly_armory_queue (
 source text NOT NULL,region text NOT NULL,realm text NOT NULL,name text NOT NULL,
 realm_key text NOT NULL,name_key text NOT NULL,due_at timestamptz NOT NULL DEFAULT '-infinity',
 last_status integer,PRIMARY KEY(source,region,realm_key,name_key));
CREATE INDEX IF NOT EXISTS hourly_armory_queue_due ON marketlens_import.hourly_armory_queue(source,region,due_at,realm_key,name_key);
CREATE TABLE IF NOT EXISTS marketlens_import.forever_profession_checks (
 region text NOT NULL,character_id bigint NOT NULL,checked_at timestamptz NOT NULL,status integer NOT NULL,
 PRIMARY KEY(region,character_id));
CREATE TABLE marketlens_import.ingest_profession_queue (
 region text NOT NULL,character_id bigint NOT NULL,name text NOT NULL,slug text NOT NULL,
 due_at timestamptz NOT NULL DEFAULT '-infinity',last_status integer,
 PRIMARY KEY(region,character_id));
CREATE INDEX ingest_profession_queue_due ON marketlens_import.ingest_profession_queue(due_at,region,character_id);
GRANT SELECT,INSERT,UPDATE,DELETE ON marketlens_import.character_armory_items TO wc_ingest,wc_maint;
GRANT SELECT ON marketlens_import.character_armory_items TO wc_worker;
GRANT SELECT,INSERT,UPDATE,DELETE ON marketlens_import.character_armory_misses TO wc_ingest,wc_maint;
GRANT SELECT ON marketlens_import.character_armory_misses TO wc_worker;
GRANT SELECT,INSERT,UPDATE,DELETE ON marketlens_import.character_armory_snapshots TO wc_ingest,wc_maint;
GRANT SELECT ON marketlens_import.character_armory_snapshots TO wc_worker;
GRANT SELECT,INSERT,UPDATE,DELETE ON marketlens_import.forever_armory_candidates TO wc_ingest,wc_maint;
GRANT SELECT ON marketlens_import.forever_armory_candidates TO wc_worker;
GRANT SELECT,INSERT,UPDATE,DELETE ON marketlens_import.forever_armory_items TO wc_ingest,wc_maint;
GRANT SELECT ON marketlens_import.forever_armory_items TO wc_worker;
GRANT SELECT,INSERT,UPDATE,DELETE ON marketlens_import.forever_armory_profiles TO wc_ingest,wc_maint;
GRANT SELECT ON marketlens_import.forever_armory_profiles TO wc_worker;
GRANT SELECT,INSERT,UPDATE,DELETE ON marketlens_import.forever_armory_runs TO wc_ingest,wc_maint;
GRANT SELECT ON marketlens_import.forever_armory_runs TO wc_worker;
GRANT SELECT,INSERT,UPDATE,DELETE ON marketlens_import.forever_armory_snapshots TO wc_ingest,wc_maint;
GRANT SELECT ON marketlens_import.forever_armory_snapshots TO wc_worker;
GRANT SELECT,INSERT,UPDATE,DELETE ON marketlens_import.forever_armory_talents TO wc_ingest,wc_maint;
GRANT SELECT ON marketlens_import.forever_armory_talents TO wc_worker;
GRANT SELECT,INSERT,UPDATE,DELETE ON marketlens_import.forever_profession_checks TO wc_ingest,wc_maint;
GRANT SELECT ON marketlens_import.forever_profession_checks TO wc_worker;
GRANT SELECT,INSERT,UPDATE,DELETE ON marketlens_import.hourly_armory_queue TO wc_ingest,wc_maint;
GRANT SELECT ON marketlens_import.hourly_armory_queue TO wc_worker;
GRANT SELECT,INSERT,UPDATE,DELETE ON marketlens_import.ingest_armory_documents TO wc_ingest,wc_maint;
GRANT SELECT ON marketlens_import.ingest_armory_documents TO wc_worker;
GRANT SELECT,INSERT,UPDATE,DELETE ON marketlens_import.ingest_profession_queue TO wc_ingest,wc_maint;
GRANT SELECT ON marketlens_import.ingest_profession_queue TO wc_worker;
GRANT USAGE,SELECT ON ALL SEQUENCES IN SCHEMA marketlens_import TO wc_ingest,wc_maint;
