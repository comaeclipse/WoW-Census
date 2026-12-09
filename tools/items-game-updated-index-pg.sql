-- api_games() (laragon-php/src/Data.php) needs each auction collection's newest scan time. Grouping the whole
-- items table for it (1.8M rows, 1.9 GB on live) took ~2.7 s on every page that lists an edition's realms;
-- with this index each collection's newest updated_at is one index probe. Idempotent; run on local and live
-- (outside a transaction: CONCURRENTLY keeps imports writing while it builds).
CREATE INDEX CONCURRENTLY IF NOT EXISTS items_game_updated ON marketlens_import.items (game, updated_at DESC);
