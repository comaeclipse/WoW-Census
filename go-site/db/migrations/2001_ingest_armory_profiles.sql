-- Legacy-compatible authoritative Blizzard profile rows. No derived tables.
-- The source collector supplies public_id; identity ids come only from Claude.
CREATE TABLE IF NOT EXISTS marketlens_import.character_armory_profiles (
    source_game text NOT NULL, public_id char(12) NOT NULL, region text NOT NULL,
    character_id bigint NOT NULL, realm_id bigint, realm_name text NOT NULL, realm_slug text NOT NULL,
    name text NOT NULL, name_slug text NOT NULL, level integer, class_id integer, class_name text,
    race_id integer, race_name text, faction text, gender text, guild_name text,
    average_item_level integer, equipped_item_level integer, achievement_points integer,
    last_login_at timestamptz, fetched_at timestamptz NOT NULL, profile_json jsonb NOT NULL,
    PRIMARY KEY(source_game,region,character_id), UNIQUE(source_game,public_id)
);
ALTER TABLE marketlens_import.character_armory_profiles
    ADD COLUMN IF NOT EXISTS identity_id bigint,
    ADD COLUMN IF NOT EXISTS content_sha256 text,
    ADD COLUMN IF NOT EXISTS checked_at timestamptz;
GRANT SELECT, INSERT, UPDATE, DELETE ON marketlens_import.character_armory_profiles TO wc_ingest, wc_maint;
GRANT SELECT ON marketlens_import.character_armory_profiles TO wc_worker, wc_web;
