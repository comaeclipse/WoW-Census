-- 1032 is an unpublished prototype. Never silently discard populated state.
DO $$ BEGIN
 IF EXISTS(SELECT 1 FROM wc.rolling_member LIMIT 1) THEN
  RAISE EXCEPTION 'rolling prototype contains state: explicit validated conversion required before 1035';
 END IF;
END $$;
DROP TABLE wc.rolling_member;
ALTER TABLE wc.rolling_scope DROP CONSTRAINT rolling_scope_kind_check;
ALTER TABLE wc.rolling_scope ADD CHECK(kind IN ('edition','region','realm','collection','coverage'));
-- One indexed row per canonical identity/edition. Identical scope states share
-- one lossless payload record; scope memberships remain independent.
CREATE TABLE wc.rolling_member (
 edition text NOT NULL,
 identity bigint NOT NULL,
 payload bytea NOT NULL CHECK(octet_length(payload) BETWEEN 2 AND 262144),
 next_day integer,
 -- Canonical identity ids are globally unique (wc.character_identity PK).
 PRIMARY KEY(identity)
) WITH(fillfactor=85);
CREATE INDEX rolling_member_due ON wc.rolling_member(next_day,edition,identity) WHERE next_day IS NOT NULL;
-- Chart-bin retention is independent of membership expiration. One bounded
-- deletion per expired bin avoids rewriting every contributing identity.
CREATE INDEX rolling_cohort_day_due ON wc.rolling_cohort(day,scope,shard) WHERE span='day';
GRANT SELECT ON wc.rolling_member TO wc_web,wc_ingest;
GRANT SELECT,INSERT,UPDATE,DELETE ON wc.rolling_member TO wc_worker,wc_maint;
