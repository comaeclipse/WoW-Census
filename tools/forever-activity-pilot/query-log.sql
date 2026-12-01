CREATE TABLE IF NOT EXISTS query_log (
    slot INTEGER NOT NULL,
    slug TEXT NOT NULL,
    checked INTEGER NOT NULL,
    status INTEGER NOT NULL,
    activity INTEGER,
    advanced INTEGER NOT NULL,
    duration INTEGER NOT NULL,
    PRIMARY KEY (slot, slug)
) WITHOUT ROWID;
