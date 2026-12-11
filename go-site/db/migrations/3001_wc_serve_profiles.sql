-- 3001: class and race profile rows, and the guild-directory read index.
-- The profile tables are the applied state of serve_class_race. A character's
-- current inspect or Armory build is one row; the pages read the aggregates.
-- Census population is not stored here.
-- census_guild_counts stays Claude's statistic. The indexes only order it.

CREATE TABLE wc_serve.profile_seen (
    edition    text NOT NULL,
    key        text NOT NULL,
    class_file text NOT NULL,
    race       text NOT NULL,
    tree       text NOT NULL,
    bucket     text NOT NULL,
    provenance text NOT NULL,
    level      int NOT NULL,
    talents    jsonb NOT NULL,
    points     jsonb NOT NULL,
    PRIMARY KEY (edition, key)
) WITH (fillfactor = 70);

CREATE TABLE wc_serve.profile_build (
    edition    text NOT NULL,
    race       text NOT NULL,
    class_file text NOT NULL,
    tree       text NOT NULL,
    provenance text NOT NULL,
    n          int NOT NULL,
    PRIMARY KEY (edition, race, class_file, tree, provenance)
);

CREATE TABLE wc_serve.profile_level (
    edition    text NOT NULL,
    race       text NOT NULL,
    class_file text NOT NULL,
    tree       text NOT NULL,
    level      int NOT NULL,
    n          int NOT NULL,
    PRIMARY KEY (edition, race, class_file, tree, level)
);

CREATE TABLE wc_serve.profile_talent (
    edition    text NOT NULL,
    race       text NOT NULL,
    class_file text NOT NULL,
    tree       text NOT NULL,
    node       text NOT NULL,
    name       text NOT NULL,
    icon       text NOT NULL,
    max_rank   int NOT NULL,
    n          int NOT NULL,
    rank_sum   int NOT NULL,
    spec_only  boolean NOT NULL,
    PRIMARY KEY (edition, race, class_file, tree, node, spec_only)
);

CREATE TABLE wc_serve.profile_points (
    edition    text NOT NULL,
    race       text NOT NULL,
    class_file text NOT NULL,
    tree       text NOT NULL,
    points     int NOT NULL,
    PRIMARY KEY (edition, race, class_file, tree)
);

GRANT USAGE ON SCHEMA wc_serve TO wc_web, wc_worker;
GRANT SELECT ON wc_serve.profile_seen, wc_serve.profile_build, wc_serve.profile_level,
    wc_serve.profile_talent, wc_serve.profile_points TO wc_web, wc_worker;
GRANT INSERT, UPDATE, DELETE ON wc_serve.profile_seen, wc_serve.profile_build, wc_serve.profile_level,
    wc_serve.profile_talent, wc_serve.profile_points TO wc_worker;

DO $$
BEGIN
    IF to_regclass('marketlens_import.census_guild_counts') IS NOT NULL THEN
        CREATE INDEX IF NOT EXISTS census_guild_counts_members
            ON marketlens_import.census_guild_counts (source_game, members DESC, cgame, guild);
        CREATE INDEX IF NOT EXISTS census_guild_counts_realm
            ON marketlens_import.census_guild_counts (source_game, cgame, members DESC, guild);
    END IF;
END $$;
