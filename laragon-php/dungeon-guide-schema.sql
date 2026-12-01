CREATE TABLE IF NOT EXISTS forever_dungeon_healing_guides (
    dungeon_slug TEXT PRIMARY KEY NOT NULL,
    published_on TEXT NOT NULL,
    title TEXT NOT NULL,
    excerpt TEXT NOT NULL,
    body_html TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS forever_dungeon_tank_guides (
    dungeon_slug TEXT PRIMARY KEY NOT NULL,
    published_on TEXT NOT NULL,
    title TEXT NOT NULL,
    excerpt TEXT NOT NULL,
    body_html TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS forever_dungeon_dps_guides (
    dungeon_slug TEXT PRIMARY KEY NOT NULL,
    published_on TEXT NOT NULL,
    title TEXT NOT NULL,
    excerpt TEXT NOT NULL,
    body_html TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS forever_dungeon_route_guides (
    dungeon_slug TEXT PRIMARY KEY NOT NULL,
    published_on TEXT NOT NULL,
    title TEXT NOT NULL,
    excerpt TEXT NOT NULL,
    body_html TEXT NOT NULL
);
