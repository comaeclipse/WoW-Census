-- 3000_wc_serve: page-ready serving tables (owner: Grok).
-- Applied state for newest-N sample membership. The consumer reads one
-- character's current timestamp, then moves only the boundary. It does not
-- recount the census and it does not scan the profile table.

CREATE SCHEMA IF NOT EXISTS wc_serve;

-- One row per character this consumer has folded in. in_sample is true when
-- seen_at is at or after the Nth newest seen_at. Ties on that timestamp stay
-- in, matching the live Armory sample, so a full sample can be larger than N.
-- A null last_login is not stored: it is not in the sample.
CREATE TABLE wc_serve.sample_seen (
    sample    text NOT NULL,
    edition   text NOT NULL,
    key       text NOT NULL,
    seen_at   timestamptz NOT NULL,
    in_sample boolean NOT NULL,
    PRIMARY KEY (sample, edition, key)
) WITH (fillfactor = 70);

-- Cutoff lookup walks N index entries (N is 20000, not the table size).
CREATE INDEX sample_seen_order ON wc_serve.sample_seen (sample, edition, seen_at DESC, key COLLATE "C" DESC);

-- Boundary updates touch only rows that cross the cutoff.
CREATE INDEX sample_seen_in ON wc_serve.sample_seen (sample, edition, seen_at, key) WHERE in_sample;
CREATE INDEX sample_seen_out ON wc_serve.sample_seen (sample, edition, seen_at DESC, key COLLATE "C" DESC) WHERE NOT in_sample;

-- One lock per sample edition, taken before any sample_seen row, so overlapping
-- workers after a lease expiry rebalance in key order and the second applies
-- a zero difference.
CREATE TABLE wc_serve.sample_edge (
    sample   text NOT NULL,
    edition  text NOT NULL,
    lim      int NOT NULL CHECK (lim > 0),
    members  int NOT NULL,
    nth_at   timestamptz,
    nth_key  text,
    PRIMARY KEY (sample, edition)
);
