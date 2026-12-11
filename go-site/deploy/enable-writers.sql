-- Apply only after the PHP freeze, subscriber drain, and operator review.
UPDATE wc.job SET enabled = true WHERE name IN (
  'hourly_armory', 'refresh_ingest_cache', 'blizzard_discovery',
  'raiderio_discovery', 'daily_auctions', 'daily_professions',
  'companion_pull', 'ingest_submissions', 'companion_ack',
  'ingest_prune', 'manual_submissions'
);
