-- WoWCensus Go demo schema. Typed tables only; derived numbers are materialized views
-- refreshed after a seed or import (REFRESH MATERIALIZED VIEW CONCURRENTLY in production).
CREATE SCHEMA IF NOT EXISTS wowcensus;
SET search_path = wowcensus;

CREATE TABLE IF NOT EXISTS editions (
  key   text PRIMARY KEY,          -- source_game key used by the importers (classic-progression, forever, ...)
  dir   text NOT NULL UNIQUE,      -- URL segment (/tbc/, /forever/, ...)
  label text NOT NULL,
  nav   text NOT NULL DEFAULT '',  -- short name in the sidebar and edition picker
  sort  int  NOT NULL
);
ALTER TABLE editions ADD COLUMN IF NOT EXISTS nav text NOT NULL DEFAULT '';

INSERT INTO editions (key, dir, label, nav, sort) VALUES
  ('forever', 'forever', 'WoW: Forever', 'Forever', 1),
  ('classic-beta', 'forever-beta', 'WoW: Forever (Beta)', 'Forever (Beta)', 2),
  ('classic-progression', 'tbc', 'TBC Anniversary', 'TBC Anniversary', 3),
  ('classic', 'classic', 'Classic Era', 'Classic Era', 4),
  ('sod', 'sod', 'Season of Discovery', 'SoD', 5),
  ('hardcore', 'hardcore', 'Classic Hardcore', 'Hardcore', 6),
  ('mop-classic', 'mop', 'Mists of Pandaria Classic', 'MoP Classic', 7),
  ('retail', 'retail', 'Retail', 'Retail', 8)
ON CONFLICT (key) DO UPDATE SET dir = excluded.dir, label = excluded.label, nav = excluded.nav, sort = excluded.sort;

-- Front page news (production: src/blog-posts.php) and the community poll (src/poll-question.php).
CREATE TABLE IF NOT EXISTS news_posts (
  id     int  PRIMARY KEY,
  posted date NOT NULL,
  title  text NOT NULL,
  body   text NOT NULL,
  thumb  text                       -- image in /wow2008/, shown 96x64 on the front page
);
CREATE TABLE IF NOT EXISTS polls (
  id       text PRIMARY KEY,
  question text NOT NULL,
  current  bool NOT NULL DEFAULT false
);
CREATE TABLE IF NOT EXISTS poll_options (
  poll_id text NOT NULL REFERENCES polls(id) ON DELETE CASCADE,
  key     text NOT NULL,
  label   text NOT NULL,
  sort    int  NOT NULL,
  PRIMARY KEY (poll_id, key)
);

-- One row per census character (production: marketlens_import.census_characters).
CREATE TABLE IF NOT EXISTS characters (
  id            bigserial PRIMARY KEY,
  source_game   text   NOT NULL REFERENCES editions(key),
  game          text   NOT NULL,     -- collection bucket, e.g. realm:us:forever:CAMWOW US1 Realm 3 PvE-Horde
  character_key text   NOT NULL,
  name          text   NOT NULL,
  realm         text,
  region        text,                -- us / eu / kr / tw, parsed from the bucket
  faction       text,                -- Alliance / Horde, parsed from the bucket
  guild         text,
  level         int,
  race          text,
  class         text,
  class_file    text,
  first_seen    timestamptz,
  last_seen     timestamptz,
  seen_count    int,
  UNIQUE (source_game, game, character_key)
);
CREATE INDEX IF NOT EXISTS characters_name ON characters (source_game, lower(name) text_pattern_ops);
CREATE INDEX IF NOT EXISTS characters_guild ON characters (source_game, region, realm, guild) WHERE guild IS NOT NULL;

-- Auction house: latest market values per item and the hourly history behind the charts.
CREATE TABLE IF NOT EXISTS items (
  game       text   NOT NULL,        -- auction house (realm bucket or region commodity market)
  item_id    bigint NOT NULL,
  name       text,
  unit_price   bigint,               -- copper, average unit price of the listings (production: asp)
  listed_value bigint,               -- copper, everything listed: unit x quantity (production: mv)
  quantity     bigint,
  category   text,
  updated_at timestamptz,
  PRIMARY KEY (game, item_id)
);
CREATE INDEX IF NOT EXISTS items_by_id ON items (item_id);
CREATE INDEX IF NOT EXISTS items_name ON items (lower(name) text_pattern_ops);

CREATE TABLE IF NOT EXISTS price_history (
  game    text   NOT NULL,
  item_id bigint NOT NULL,
  day     date   NOT NULL,           -- one point per day (production: history.ts = YYYYMMDD or days since 1970)
  unit_price bigint,
  listed_value bigint,
  quantity bigint,
  PRIMARY KEY (game, item_id, day)
);

-- Completed sales reported by players' add-ons (Journalator, TSM, WoWCensus's own auction log).
CREATE TABLE IF NOT EXISTS auction_sales (
  event_key   text PRIMARY KEY,
  source_game text NOT NULL,
  region      text NOT NULL,
  realm       text,
  faction     text,
  item_id     int,
  item_name   text,
  quantity    int NOT NULL,
  total       bigint NOT NULL,
  unit_price  bigint NOT NULL,
  sold_at     timestamptz NOT NULL,
  posted_at   timestamptz,
  seconds_to_sell int,
  origin      text NOT NULL
);
CREATE INDEX IF NOT EXISTS auction_sales_item ON auction_sales (item_id, sold_at DESC);
CREATE INDEX IF NOT EXISTS auction_sales_edition ON auction_sales (source_game, sold_at DESC);

-- Derived census numbers.
CREATE MATERIALIZED VIEW IF NOT EXISTS edition_totals AS
  SELECT source_game, count(*)::bigint AS characters,
         count(*) FILTER (WHERE faction = 'Alliance')::bigint AS alliance,
         count(*) FILTER (WHERE faction = 'Horde')::bigint AS horde,
         count(DISTINCT (region, realm))::bigint AS realms,
         max(last_seen) AS newest
  FROM characters GROUP BY source_game;
CREATE UNIQUE INDEX IF NOT EXISTS edition_totals_pk ON edition_totals (source_game);

CREATE MATERIALIZED VIEW IF NOT EXISTS edition_race_class AS
  SELECT source_game, coalesce(faction, '') AS faction, coalesce(race, '?') AS race,
         coalesce(class, '?') AS class, coalesce(class_file, '') AS class_file, count(*)::bigint AS n
  FROM characters GROUP BY 1, 2, 3, 4, 5;
CREATE UNIQUE INDEX IF NOT EXISTS edition_race_class_pk ON edition_race_class (source_game, faction, race, class, class_file);

CREATE MATERIALIZED VIEW IF NOT EXISTS realm_totals AS
  SELECT source_game, coalesce(region, '') AS region, coalesce(realm, '') AS realm,
         count(*)::bigint AS characters,
         count(*) FILTER (WHERE faction = 'Alliance')::bigint AS alliance,
         count(*) FILTER (WHERE faction = 'Horde')::bigint AS horde,
         count(DISTINCT guild)::bigint AS guilds,
         round(avg(level), 1) AS avg_level
  FROM characters GROUP BY 1, 2, 3;
CREATE UNIQUE INDEX IF NOT EXISTS realm_totals_pk ON realm_totals (source_game, region, realm);

CREATE MATERIALIZED VIEW IF NOT EXISTS guild_totals AS
  SELECT source_game, coalesce(region, '') AS region, coalesce(realm, '') AS realm, guild,
         mode() WITHIN GROUP (ORDER BY faction) AS faction,
         count(*)::bigint AS members, max(level) AS max_level, round(avg(level), 1) AS avg_level,
         max(last_seen) AS last_seen
  FROM characters WHERE guild IS NOT NULL AND guild <> '' GROUP BY 1, 2, 3, 4;
CREATE UNIQUE INDEX IF NOT EXISTS guild_totals_pk ON guild_totals (source_game, region, realm, guild);
CREATE INDEX IF NOT EXISTS guild_totals_size ON guild_totals (source_game, members DESC);

-- Community poll votes: one per visitor (HMAC of the address, never the raw IP); the first vote stands.
CREATE TABLE IF NOT EXISTS poll_votes (
  poll_id    text        NOT NULL REFERENCES polls (id),
  option     text        NOT NULL,
  voter_hash text        NOT NULL,
  created_at timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (poll_id, voter_hash)
);
