-- Before production application, build this index CONCURRENTLY in the
-- controlled maintenance procedure and verify its exact definition/validity.
-- IF NOT EXISTS makes the subsequently recorded migration inexpensive.
CREATE INDEX IF NOT EXISTS rolling_location_identity_day
 ON marketlens_import.character_location_observations(game,source_game,character_key,observed_at);
