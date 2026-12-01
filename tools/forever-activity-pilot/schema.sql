CREATE TABLE IF NOT EXISTS cohort (
    slug TEXT PRIMARY KEY,
    frequent INTEGER NOT NULL,
    census_seen INTEGER NOT NULL,
    checked INTEGER,
    status INTEGER,
    activity INTEGER,
    activity_observed INTEGER
);

CREATE TABLE IF NOT EXISTS runs (
    slot INTEGER PRIMARY KEY,
    attempted INTEGER,
    succeeded INTEGER,
    missing INTEGER,
    failed INTEGER,
    changed INTEGER,
    mean_detection_delay_seconds INTEGER,
    cohort_size INTEGER,
    timestamp_coverage INTEGER,
    armory_24h INTEGER,
    armory_7d INTEGER,
    census_24h INTEGER,
    census_7d INTEGER,
    error TEXT
);
