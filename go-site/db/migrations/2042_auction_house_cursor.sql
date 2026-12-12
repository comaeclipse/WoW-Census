-- daily_auctions keeps a durable cursor per auction house instead of walking
-- every market from the top on each run. A run imports only houses that are
-- due, stops at its time budget, and the next run continues where it stopped.
CREATE TABLE marketlens_import.ingest_auction_catalog (
 source_game text NOT NULL,
 region text NOT NULL,
 refreshed_at timestamptz,
 last_error text,
 PRIMARY KEY(source_game,region));

CREATE TABLE marketlens_import.ingest_auction_cursor (
 source_game text NOT NULL,
 region text NOT NULL,
 house_id bigint NOT NULL,
 path text NOT NULL,
 members text[],
 members_checked_at timestamptz,
 retired boolean NOT NULL DEFAULT false,
 next_due timestamptz NOT NULL DEFAULT '-infinity',
 pending_key text,
 pending_captured bigint,
 last_modified text,
 last_digest text,
 last_captured bigint,
 last_ok_at timestamptz,
 last_attempt_at timestamptz,
 failures integer NOT NULL DEFAULT 0,
 last_error text,
 PRIMARY KEY(source_game,region,house_id));
CREATE INDEX ingest_auction_cursor_due ON marketlens_import.ingest_auction_cursor(next_due) WHERE NOT retired;

GRANT SELECT,INSERT,UPDATE ON marketlens_import.ingest_auction_catalog,marketlens_import.ingest_auction_cursor TO wc_ingest,wc_maint;
GRANT SELECT ON marketlens_import.ingest_auction_catalog,marketlens_import.ingest_auction_cursor TO wc_worker;

-- Each house is due about once a day; the job wakes hourly so a run that hit
-- its time budget or a resource guard continues within the hour.
UPDATE wc.job SET every='1 hour' WHERE name='daily_auctions' AND every IS DISTINCT FROM '1 hour'::interval;
