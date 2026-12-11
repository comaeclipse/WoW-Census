CREATE TABLE IF NOT EXISTS marketlens_import.external_verified_sources (
                sha256 text PRIMARY KEY, source text NOT NULL, method text NOT NULL,
                row_count integer NOT NULL, verified_from timestamptz NOT NULL, verified_to timestamptz NOT NULL,
                imported_at timestamptz NOT NULL DEFAULT now());
CREATE TABLE IF NOT EXISTS marketlens_import.external_verified_characters (
                region text NOT NULL CHECK (region IN ('us','eu','kr')),
                name text NOT NULL,
                ruleset text NOT NULL, faction text NOT NULL, race text NOT NULL, class text NOT NULL,
                level integer NOT NULL, guild text, guild_id bigint,
                blizzard_character_id bigint NOT NULL,
                last_login_at timestamptz, realm_id_observed integer NOT NULL, forever_pulse_id uuid NOT NULL,
                verified_at timestamptz NOT NULL,
                source_sha256 text NOT NULL REFERENCES marketlens_import.external_verified_sources(sha256),
                PRIMARY KEY (region, name));
CREATE TABLE IF NOT EXISTS marketlens_import.external_who_sources (
                    sha256 text PRIMARY KEY, addon text NOT NULL, addon_version text NOT NULL,
                    scope_id text NOT NULL, realm_id integer NOT NULL, realm_name text NOT NULL,
                    region text NOT NULL, faction text NOT NULL, row_count integer NOT NULL,
                    batch_count integer NOT NULL, imported_at timestamptz NOT NULL DEFAULT now()
                );
CREATE TABLE IF NOT EXISTS marketlens_import.external_who_batches (
                    scope_id text NOT NULL, batch_id text NOT NULL,
                    first_observed_at timestamptz NOT NULL, last_observed_at timestamptz NOT NULL,
                    close_reason text NOT NULL, source_sha256 text NOT NULL REFERENCES marketlens_import.external_who_sources(sha256),
                    PRIMARY KEY (scope_id,batch_id)
                );
CREATE TABLE IF NOT EXISTS marketlens_import.external_who_sightings (
                    scope_id text NOT NULL, batch_id text NOT NULL, name text NOT NULL,
                    class text NOT NULL, race text NOT NULL, level integer NOT NULL,
                    guild text NOT NULL, player_zone text NOT NULL,
                    source_sha256 text NOT NULL REFERENCES marketlens_import.external_who_sources(sha256),
                    PRIMARY KEY (scope_id,batch_id,name),
                    FOREIGN KEY (scope_id,batch_id) REFERENCES marketlens_import.external_who_batches(scope_id,batch_id)
                );
ALTER TABLE marketlens_import.external_verified_characters ADD COLUMN IF NOT EXISTS identity_id bigint;
ALTER TABLE marketlens_import.external_who_sightings ADD COLUMN IF NOT EXISTS identity_id bigint;
GRANT SELECT,INSERT,UPDATE,DELETE ON marketlens_import.external_verified_sources TO wc_ingest,wc_maint;
GRANT SELECT ON marketlens_import.external_verified_sources TO wc_worker;
GRANT SELECT,INSERT,UPDATE,DELETE ON marketlens_import.external_verified_characters TO wc_ingest,wc_maint;
GRANT SELECT ON marketlens_import.external_verified_characters TO wc_worker;
GRANT SELECT,INSERT,UPDATE,DELETE ON marketlens_import.external_who_sources TO wc_ingest,wc_maint;
GRANT SELECT ON marketlens_import.external_who_sources TO wc_worker;
GRANT SELECT,INSERT,UPDATE,DELETE ON marketlens_import.external_who_batches TO wc_ingest,wc_maint;
GRANT SELECT ON marketlens_import.external_who_batches TO wc_worker;
GRANT SELECT,INSERT,UPDATE,DELETE ON marketlens_import.external_who_sightings TO wc_ingest,wc_maint;
GRANT SELECT ON marketlens_import.external_who_sightings TO wc_worker;
