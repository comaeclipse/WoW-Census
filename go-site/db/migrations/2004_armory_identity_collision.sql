CREATE TABLE marketlens_import.armory_identity_collision (
 seen_at timestamptz NOT NULL DEFAULT now(),edition text NOT NULL,region text NOT NULL,
 public_id text NOT NULL,old_armory_id bigint NOT NULL,new_armory_id bigint NOT NULL,
 old_identity bigint NOT NULL,new_identity bigint NOT NULL,submission text NOT NULL,
 UNIQUE(edition,region,public_id,old_armory_id,new_armory_id,submission));
CREATE INDEX armory_identity_collision_reconcile ON marketlens_import.armory_identity_collision(edition,seen_at,old_identity,new_identity);
GRANT SELECT,INSERT ON marketlens_import.armory_identity_collision TO wc_ingest;
GRANT SELECT ON marketlens_import.armory_identity_collision TO wc_worker;
GRANT SELECT,INSERT,UPDATE,DELETE ON marketlens_import.armory_identity_collision TO wc_maint;
