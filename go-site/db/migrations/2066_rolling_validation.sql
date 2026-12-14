-- Daily evidence for existing verified routes. A check never admits a new
-- edition, lifts an operator hold, or changes the initial evidence digest.
CREATE TABLE wc.rolling_validation (
 edition text NOT NULL, day int NOT NULL, checked_at timestamptz NOT NULL DEFAULT clock_timestamp(),
 reference_day int, sampled int NOT NULL DEFAULT 0, after_identity bigint NOT NULL DEFAULT 0,
 attempts int NOT NULL DEFAULT 1, status text NOT NULL CHECK(status IN ('waiting','ok','mismatch')),
 PRIMARY KEY(edition,day)
);
GRANT SELECT,INSERT,UPDATE ON wc.rolling_validation TO wc_worker;
GRANT SELECT ON wc.rolling_validation TO wc_maint;
